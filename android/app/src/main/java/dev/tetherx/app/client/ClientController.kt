package dev.tetherx.app.client

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Message
import android.os.Messenger
import android.os.RemoteException
import androidx.annotation.MainThread
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext

/**
 * Main-process side of client mode: starts/stops [ClientVpnService] (`:client` process) and
 * mirrors its status through a bound Messenger. Screens call [attach] in onStart and [detach]
 * in onStop; while attached, traffic is polled every [POLL_INTERVAL_MS]. Main thread only.
 *
 * Status and traffic are separate flows so the 2 s traffic tick only recomposes the counters.
 */
object ClientController {
    const val POLL_INTERVAL_MS = 2_000L

    private val _status = MutableStateFlow(ClientSnapshot())
    val status: StateFlow<ClientSnapshot> = _status.asStateFlow()

    private val _traffic = MutableStateFlow(ClientTraffic())
    val traffic: StateFlow<ClientTraffic> = _traffic.asStateFlow()

    private val mainHandler = Handler(Looper.getMainLooper())
    private var appContext: Context? = null
    private var attachCount = 0
    private var bindRequested = false
    private var service: Messenger? = null

    /** Last snapshot the live service sent; decides STOPPED vs FAILED once it is gone. */
    private var lastFromService: ClientSnapshot? = null

    private val incoming = Messenger(
        Handler(Looper.getMainLooper()) { msg ->
            if (msg.what == ClientIpc.MSG_STATUS) {
                val data = msg.data
                val snap = ClientIpc.snapshotFrom(data)
                lastFromService = snap
                _status.value = presentLive(snap)
                _traffic.value = ClientIpc.trafficFrom(data)
            }
            true
        },
    )

    /**
     * A stopped session's service is about to be destroyed and (after hev ran) its process
     * exits. Until that happens, show "Stopping" so Connect is not offered into a dying process.
     */
    private fun presentLive(s: ClientSnapshot): ClientSnapshot =
        if (s.phase == ClientPhase.STOPPED || s.phase == ClientPhase.FAILED) s.copy(phase = ClientPhase.STOPPING) else s

    private val connection = object : ServiceConnection {
        override fun onServiceConnected(name: ComponentName?, binder: IBinder?) {
            service = binder?.let { Messenger(it) } ?: return
            send(ClientIpc.MSG_REGISTER)
        }

        override fun onServiceDisconnected(name: ComponentName?) {
            service = null
            markServiceGone()
        }

        override fun onBindingDied(name: ComponentName?) {
            // The service was destroyed (normal after Stop: its process exits). Rebind so the
            // next session is picked up.
            service = null
            markServiceGone()
            if (attachCount > 0) {
                unbind()
                bind()
            }
        }
    }

    private val poll = object : Runnable {
        override fun run() {
            send(ClientIpc.MSG_GET_STATUS)
            mainHandler.postDelayed(this, POLL_INTERVAL_MS)
        }
    }

    @MainThread
    fun attach(context: Context) {
        if (!ClientVpnService.isSupported) return
        attachCount++
        if (attachCount == 1) {
            appContext = context.applicationContext
            bind()
            mainHandler.removeCallbacks(poll)
            mainHandler.postDelayed(poll, POLL_INTERVAL_MS)
        }
    }

    @MainThread
    fun detach() {
        if (attachCount == 0) return
        attachCount--
        if (attachCount == 0) {
            mainHandler.removeCallbacks(poll)
            send(ClientIpc.MSG_UNREGISTER)
            unbind()
        }
    }

    /** Caller has already obtained VPN consent (VpnService.prepare returned null or RESULT_OK). */
    @MainThread
    fun start(context: Context, endpoint: HostEndpoint) {
        if (!ClientVpnService.isSupported) {
            reportError("Client mode needs Android 10 or newer.")
            return
        }
        // Both VPN services share this app's UID: establishing the client tunnel would silently
        // replace TetherXService's VPN (no onRevoke), and the reverse. A phone that is sharing is
        // a host, not a client, so refuse instead of breaking the shared connection.
        if (dev.tetherx.app.service.TetherXService.stateFlow.value.running) {
            reportError("This phone is sharing its internet. Stop sharing first to use it as a client.", endpoint.display())
            return
        }
        lastFromService = null
        _status.value = ClientSnapshot(phase = ClientPhase.CONNECTING, host = endpoint.display())
        _traffic.value = ClientTraffic()
        val intent = Intent(context, ClientVpnService::class.java)
            .setAction(ClientVpnService.ACTION_START)
            .putExtra(ClientVpnService.EXTRA_HOST, endpoint.display())
        val started = try {
            context.startForegroundService(intent) != null
        } catch (e: Exception) {
            reportError("Couldn't start client mode (${e.javaClass.simpleName}).", endpoint.display())
            return
        }
        if (!started) {
            reportError("Client mode isn't available on this device.", endpoint.display())
            return
        }
        if (attachCount > 0) bind()
    }

    @MainThread
    fun stop(context: Context) {
        val s = _status.value
        if (service == null && !s.phase.active) return
        _status.value = s.copy(phase = ClientPhase.STOPPING, detail = null)
        runCatching {
            context.startService(Intent(context, ClientVpnService::class.java).setAction(ClientVpnService.ACTION_STOP))
        }
        if (service == null) _status.value = ClientSnapshot(phase = ClientPhase.STOPPED, host = s.host)
    }

    @MainThread
    fun reportError(message: String, host: String = _status.value.host) {
        _status.value = ClientSnapshot(phase = ClientPhase.FAILED, host = host, detail = message)
    }

    private fun bind() {
        val ctx = appContext ?: return
        if (bindRequested) return
        // Flags 0: never creates the service, only connects while it runs.
        bindRequested = runCatching {
            ctx.bindService(
                Intent(ctx, ClientVpnService::class.java).setAction(ClientVpnService.ACTION_BIND_STATUS),
                connection,
                0,
            )
        }.getOrDefault(false)
        if (!bindRequested) runCatching { ctx.unbindService(connection) }
    }

    private fun unbind() {
        val ctx = appContext
        if (bindRequested && ctx != null) runCatching { ctx.unbindService(connection) }
        bindRequested = false
        service = null
    }

    private fun send(what: Int) {
        val target = service ?: return
        val msg = Message.obtain(null, what).apply { replyTo = incoming }
        try {
            target.send(msg) // Oneway binder call.
        } catch (_: RemoteException) {
            service = null
        }
    }

    private fun markServiceGone() {
        val last = lastFromService
        lastFromService = null
        val shown = _status.value
        _status.value = when {
            last?.phase == ClientPhase.FAILED -> last.copy(tunnelUp = false)
            // An error reported locally (consent denied, start refused) stays visible.
            last == null && shown.phase == ClientPhase.FAILED -> shown
            else -> ClientSnapshot(phase = ClientPhase.STOPPED, host = last?.host ?: shown.host)
        }
        _traffic.value = ClientTraffic()
    }
}

/** Last host typed by the user, in SharedPreferences "tetherx_client" (main process only). */
object ClientPrefs {
    private const val NAME = "tetherx_client"
    private const val KEY_HOST = "host"

    suspend fun loadHost(context: Context): String = withContext(Dispatchers.IO) {
        context.applicationContext.getSharedPreferences(NAME, Context.MODE_PRIVATE)
            .getString(KEY_HOST, null) ?: HostEndpoint.DEFAULT.display()
    }

    /** apply() writes asynchronously. */
    fun saveHost(context: Context, host: String) {
        context.applicationContext.getSharedPreferences(NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_HOST, host)
            .apply()
    }
}
