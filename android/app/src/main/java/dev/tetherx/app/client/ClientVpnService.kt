package dev.tetherx.app.client

import android.app.Application
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.content.res.Configuration
import android.net.ConnectivityManager
import android.net.IpPrefix
import android.net.Network
import android.net.NetworkCapabilities
import android.net.VpnService
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Message
import android.os.Messenger
import android.os.ParcelFileDescriptor
import android.os.RemoteException
import android.util.Log
import androidx.annotation.RequiresApi
import androidx.core.app.NotificationCompat
import dev.tetherx.app.R
import dev.tetherx.app.client.ClientStateMachine.Effect
import dev.tetherx.app.client.ClientStateMachine.Event
import dev.tetherx.app.ui.client.ClientActivity
import dev.tetherx.app.ui.client.TvClientActivity
import java.io.File
import java.net.Inet4Address
import java.net.InetAddress
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.ThreadFactory
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

/**
 * Client mode: a full-device VPN that hands every app's traffic to hev-socks5-tunnel, which
 * forwards it to a TetherX host phone's SOCKS5 server (default 192.168.49.1:1081) over the
 * host's Wi-Fi Direct group. Research: client_mode.md.
 *
 * Runs in its own process (`:client`) so hev's native state and any native crash stay out of
 * the UI/host process. After a clean stop that ran hev, the process exits (as SocksTun does),
 * because restarting hev in the same process was not verified as safe.
 *
 * Threads: main (lifecycle, Messenger IPC; nothing blocking), one supervisor thread (state
 * machine, TUN, hev start/stop), one probe thread (blocking socket probe), plus hev's own
 * pthread. Both pools are single-thread; the probe queue is bounded.
 *
 * No intent filter on purpose: the system binds VpnServices by explicit component, and a second
 * `android.net.VpnService` filter in this package would change which service always-on VPN
 * starts (it starts the package's VpnService by action, today TetherXService).
 */
class ClientVpnService : VpnService() {

    private val supervisor = ScheduledThreadPoolExecutor(1, named("tx-client-supervisor")).apply {
        removeOnCancelPolicy = true
        executeExistingDelayedTasksAfterShutdownPolicy = false
    }
    private val prober = ThreadPoolExecutor(
        1, 1, 0L, TimeUnit.MILLISECONDS,
        ArrayBlockingQueue<Runnable>(2), named("tx-client-probe"), ThreadPoolExecutor.DiscardOldestPolicy(),
    )

    // Supervisor-thread state.
    private val machine = ClientStateMachine()
    private var tun: ParcelFileDescriptor? = null
    private var probeFuture: ScheduledFuture<*>? = null
    private var watchFuture: ScheduledFuture<*>? = null
    private var lastNotification: Pair<String, String>? = null

    // Read from other threads.
    @Volatile private var generation = 0
    @Volatile private var snapshot = ClientSnapshot()
    @Volatile private var hevStarted = false
    @Volatile private var exitArmed = false
    @Volatile private var boundNetwork: Network? = null
    @Volatile private var inForeground = false
    @Volatile private var latestStartId = 0

    /** START commands handed to the supervisor but not yet processed. */
    private val pendingStarts = AtomicInteger(0)

    private val clients = CopyOnWriteArrayList<Messenger>()
    private val ipcHandler = Handler(Looper.getMainLooper()) { msg -> handleIpc(msg); true }
    private val messenger = Messenger(ipcHandler)

    override fun onCreate() {
        super.onCreate()
        runCatching {
            getSystemService(NotificationManager::class.java)?.createNotificationChannel(
                NotificationChannel(CHANNEL_ID, "Client mode", NotificationManager.IMPORTANCE_LOW).apply {
                    description = "Shows while this device uses another phone's TetherX connection"
                },
            )
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        latestStartId = startId
        when (intent?.action) {
            ACTION_START -> {
                // startForegroundService() contract: call startForeground() promptly, every time.
                if (!enterForeground()) {
                    submit {
                        if (!machine.snapshot.phase.active) {
                            dispatch(Event.Fail("Android didn't let client mode run in the foreground."))
                        }
                    }
                    return START_NOT_STICKY
                }
                val raw = intent.getStringExtra(EXTRA_HOST).orEmpty()
                pendingStarts.incrementAndGet()
                submit {
                    pendingStarts.decrementAndGet()
                    onStartRequested(raw)
                }
            }
            else -> submit { dispatch(Event.StopRequested) } // ACTION_STOP, or anything unexpected.
        }
        // Never restarted by the system: a dead :client process must not bring the VPN back
        // without the user (and the host-unreachable path already retries in-process).
        return START_NOT_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? =
        if (intent?.action == ACTION_BIND_STATUS) messenger.binder else super.onBind(intent)

    override fun onRevoke() {
        // Not calling super (it only calls stopSelf); teardown stops the service itself.
        submit { dispatch(Event.Fail("The VPN was turned off by Android or another VPN app.")) }
    }

    override fun onDestroy() {
        // hevStarted here means teardown never ran; only process death can free hev and the TUN
        // without blocking the main thread in TProxyStopService().
        val mustExit = exitArmed || hevStarted
        supervisor.shutdownNow()
        prober.shutdownNow()
        clients.clear()
        ipcHandler.removeCallbacksAndMessages(null)
        super.onDestroy()
        if (mustExit) Thread({ exitProcess() }, "tx-client-exit").start()
    }

    // ---- Supervisor thread ----

    private fun onStartRequested(raw: String) {
        if (Build.VERSION.SDK_INT < 29) {
            dispatch(Event.Fail("Client mode needs Android 10 or newer."))
            return
        }
        if (machine.snapshot.phase.active) return // Duplicate start; the session keeps running.
        if (HevNative.usedInThisProcess) {
            // Rare: Connect tapped while the previous session's process is still exiting.
            dispatch(Event.Fail("The last session is still closing. Try again in a moment."))
            return
        }
        when (val parsed = HostEndpoint.parse(raw)) {
            is HostParseResult.Invalid -> dispatch(Event.Fail(parsed.message))
            is HostParseResult.Valid -> {
                val needsConsent = runCatching { VpnService.prepare(this) != null }.getOrDefault(true)
                if (needsConsent) {
                    dispatch(Event.Fail("Allow the VPN request first: open TetherX and tap Connect."))
                } else {
                    dispatch(Event.Start(parsed.endpoint))
                }
            }
        }
    }

    private fun dispatch(event: Event) {
        val effects = machine.handle(event)
        publish(machine.snapshot)
        for (effect in effects) {
            when (effect) {
                is Effect.Probe -> scheduleProbe(effect.delayMs)
                Effect.StartTunnel -> startTunnel()
                Effect.Teardown -> teardown()
            }
        }
    }

    private fun scheduleProbe(delayMs: Long) {
        val endpoint = machine.endpoint ?: return
        val gen = generation
        probeFuture?.cancel(false)
        probeFuture = supervisor.schedule(Runnable {
            if (gen != generation) return@Runnable
            try {
                prober.execute {
                    val result = try {
                        bindToHostNetwork(endpoint, gen)
                        SocksProbe.probe(endpoint)
                    } catch (t: Throwable) {
                        SocksProbe.Result.Failed("probe error: ${t.javaClass.simpleName}")
                    }
                    submit {
                        if (gen != generation) return@submit
                        when (result) {
                            SocksProbe.Result.Ok -> dispatch(Event.ProbeSucceeded)
                            is SocksProbe.Result.Failed -> dispatch(Event.ProbeFailed(result.reason))
                        }
                    }
                }
            } catch (_: RejectedExecutionException) {
                // Shutting down.
            }
        }, delayMs, TimeUnit.MILLISECONDS)
    }

    private fun startTunnel() {
        val endpoint = machine.endpoint ?: return dispatch(Event.Fail("No host address."))
        val gen = generation
        try {
            if (!HevNative.load()) return dispatch(Event.Fail("The tunnel engine can't run on this device."))
            val pfd = establishTun(endpoint)
                ?: return dispatch(Event.Fail("Android didn't allow the VPN. Open TetherX and tap Connect again."))
            tun = pfd
            val config = File(noBackupFilesDir, CONFIG_FILE)
            config.writeText(HevConfig.build(endpoint))
            if (!HevNative.start(config.absolutePath, pfd.fd)) {
                return dispatch(Event.Fail("The tunnel engine didn't start."))
            }
            hevStarted = true
            // TProxyStartService returns at once; a bad config makes hev's thread exit quickly.
            supervisor.schedule(Runnable {
                if (gen != generation) return@Runnable
                if (HevNative.isRunning()) {
                    startWatch(gen)
                    dispatch(Event.TunnelStarted)
                } else {
                    dispatch(Event.Fail("The tunnel engine stopped right after starting."))
                }
            }, START_CHECK_DELAY_MS, TimeUnit.MILLISECONDS)
        } catch (t: Throwable) {
            Log.w(TAG, "tunnel start failed", t)
            dispatch(Event.Fail("Couldn't start the tunnel (${t.javaClass.simpleName})."))
        }
    }

    private fun establishTun(endpoint: HostEndpoint): ParcelFileDescriptor? {
        val b = Builder()
            .setSession("TetherX client")
            .setMtu(ClientTunnel.VPN_MTU)
            .addAddress(ClientTunnel.TUN_IPV4, ClientTunnel.TUN_IPV4_PREFIX)
            .addAddress(ClientTunnel.TUN_IPV6, ClientTunnel.TUN_IPV6_PREFIX)
            .addDnsServer(ClientTunnel.MAPPED_DNS)
            .addRoute("::", 0) // All IPv6 into the TUN: it fails fast instead of leaking.
            .setBlocking(false)
        // Mandatory: hev's own sockets to the host must bypass the TUN (hev never calls protect()).
        b.addDisallowedApplication(packageName)
        if (Build.VERSION.SDK_INT >= 29) b.setMetered(false)
        val bypass = ClientRoutes.hostBypassPrefix(endpoint)
        when {
            bypass == null -> b.addRoute("0.0.0.0", 0)
            Build.VERSION.SDK_INT >= 33 -> excludeHostLan(b, bypass)
            else -> ClientRoutes.complement(bypass).forEach { b.addRoute(it.addressString(), it.prefixLength) }
        }
        configureIntent()?.let { b.setConfigureIntent(it) }
        return b.establish()
    }

    @RequiresApi(33)
    private fun excludeHostLan(b: Builder, bypass: Ipv4Prefix) {
        b.addRoute("0.0.0.0", 0)
        b.excludeRoute(IpPrefix(InetAddress.getByName(bypass.addressString()), bypass.prefixLength))
    }

    private fun startWatch(gen: Int) {
        watchFuture?.cancel(false)
        watchFuture = supervisor.scheduleWithFixedDelay(Runnable {
            if (gen == generation && !HevNative.isRunning()) {
                dispatch(Event.Fail("The tunnel engine stopped unexpectedly."))
            }
        }, WATCH_INTERVAL_MS, WATCH_INTERVAL_MS, TimeUnit.MILLISECONDS)
    }

    private fun teardown() {
        generation++
        probeFuture?.cancel(false)
        probeFuture = null
        watchFuture?.cancel(false)
        watchFuture = null
        if (hevStarted) {
            HevNative.stop() // Blocks until hev's thread exits.
            hevStarted = false
        }
        tun?.let { runCatching { it.close() } } // Ours to close, and only after hev stopped.
        tun = null
        unbindNetwork()
        // A START queued behind this teardown (Disconnect then Connect) keeps the service and
        // its foreground state; it either starts a fresh session or, if hev already ran in this
        // process, fails fast and tears down again.
        val startQueued = pendingStarts.get() > 0
        if (!startQueued) leaveForeground()
        dispatch(Event.TeardownComplete) // Publishes STOPPED or FAILED to the UI.
        if (startQueued) return
        if (HevNative.usedInThisProcess) armExit()
        // Refused by the system if a newer start command was already issued.
        stopSelfResult(latestStartId)
    }

    private fun leaveForeground() {
        inForeground = false
        lastNotification = null
        runCatching { stopForeground(Service.STOP_FOREGROUND_REMOVE) }
        runCatching { getSystemService(NotificationManager::class.java)?.cancel(NOTIFICATION_ID) }
    }

    private fun armExit() {
        exitArmed = true
        // onDestroy exits first in the normal case; this covers a lingering system VPN binding.
        try {
            supervisor.schedule(Runnable { exitProcess() }, EXIT_FALLBACK_MS, TimeUnit.MILLISECONDS)
        } catch (_: RejectedExecutionException) {
        }
    }

    private fun publish(s: ClientSnapshot) {
        snapshot = s
        for (c in clients) sendStatus(c, s)
        updateNotification(s)
    }

    private fun updateNotification(s: ClientSnapshot) {
        // Only while foreground: a notify() outside it would leave an orphan ongoing notification.
        if (!inForeground || s.phase == ClientPhase.STOPPED || s.phase == ClientPhase.FAILED) return
        val key = ClientStatusText.notificationTitle(s) to ClientStatusText.notificationText(s)
        if (key == lastNotification) return
        lastNotification = key
        runCatching { getSystemService(NotificationManager::class.java)?.notify(NOTIFICATION_ID, buildNotification(s)) }
    }

    // ---- Probe thread ----

    /** Binds this process to the network that has the host on-link (see [ClientRoutes.pickNetwork]). */
    private fun bindToHostNetwork(endpoint: HostEndpoint, gen: Int) {
        val cm = getSystemService(ConnectivityManager::class.java) ?: return
        val hostIp = endpoint.ipv4
        val target: Network? = if (hostIp == null) {
            null
        } else {
            @Suppress("DEPRECATION")
            val networks = cm.allNetworks
            val candidates = networks.map { n ->
                val caps = cm.getNetworkCapabilities(n)
                val addresses = cm.getLinkProperties(n)?.linkAddresses.orEmpty()
                NetworkCandidate(
                    isVpn = caps == null || caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN),
                    ipv4Prefixes = addresses.mapNotNull { la ->
                        val a = la.address as? Inet4Address ?: return@mapNotNull null
                        Ipv4.fromBytes(a.address)?.let { ip -> runCatching { Ipv4Prefix(ip, la.prefixLength) }.getOrNull() }
                    },
                )
            }
            ClientRoutes.pickNetwork(hostIp, candidates)?.let { networks[it] }
        }
        if (gen != generation || target == boundNetwork) return
        if (cm.bindProcessToNetwork(target)) boundNetwork = target
    }

    private fun unbindNetwork() {
        if (boundNetwork == null) return
        runCatching { getSystemService(ConnectivityManager::class.java)?.bindProcessToNetwork(null) }
        boundNetwork = null
    }

    // ---- Main thread (IPC) and helpers ----

    private fun handleIpc(msg: Message) {
        val replyTo = msg.replyTo ?: return
        when (msg.what) {
            ClientIpc.MSG_REGISTER -> {
                clients.addIfAbsent(replyTo)
                sendStatus(replyTo, snapshot)
            }
            ClientIpc.MSG_UNREGISTER -> clients.remove(replyTo)
            ClientIpc.MSG_GET_STATUS -> sendStatus(replyTo, snapshot)
        }
    }

    /** Oneway binder call: never blocks. hev stats are a plain read of native counters. */
    private fun sendStatus(to: Messenger, s: ClientSnapshot) {
        val stats = if (hevStarted) HevNative.stats() else null
        val traffic = stats?.let { ClientTraffic(upBytes = it[1], downBytes = it[3]) } ?: ClientTraffic()
        val msg = Message.obtain(null, ClientIpc.MSG_STATUS).apply { data = ClientIpc.toBundle(s, traffic) }
        try {
            to.send(msg)
        } catch (_: RemoteException) {
            clients.remove(to)
        }
    }

    private fun enterForeground(): Boolean = try {
        val shown = snapshot.takeIf { it.phase.active } ?: ClientSnapshot(phase = ClientPhase.CONNECTING)
        val notification = buildNotification(shown)
        if (Build.VERSION.SDK_INT >= 29) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
        inForeground = true
        true
    } catch (t: Throwable) {
        Log.w(TAG, "startForeground failed", t)
        false
    }

    private fun buildNotification(s: ClientSnapshot): Notification {
        val stop = PendingIntent.getService(
            this, REQUEST_STOP,
            Intent(this, ClientVpnService::class.java).setAction(ACTION_STOP),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val builder = NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_tetherx)
            .setContentTitle(ClientStatusText.notificationTitle(s))
            .setContentText(ClientStatusText.notificationText(s))
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setShowWhen(false)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .addAction(android.R.drawable.ic_menu_close_clear_cancel, "Disconnect", stop)
        configureIntent()?.let { builder.setContentIntent(it) }
        return builder.build()
    }

    /** Opens the client screen (TV or phone). Never MainActivity: that one auto-starts host sharing. */
    private fun configureIntent(): PendingIntent? = runCatching {
        val target = if (isTelevision(this)) TvClientActivity::class.java else ClientActivity::class.java
        PendingIntent.getActivity(
            this, REQUEST_OPEN,
            Intent(this, target).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }.getOrNull()

    private fun submit(block: () -> Unit) {
        try {
            supervisor.execute { block() }
        } catch (_: RejectedExecutionException) {
            // Service destroyed; nothing left to do.
        }
    }

    private fun exitProcess() {
        // Only ever kill the :client process, never the UI/host process.
        if (Build.VERSION.SDK_INT < 28 || !Application.getProcessName().endsWith(CLIENT_PROCESS_SUFFIX)) return
        Log.i(TAG, "exiting the :client process after stop")
        System.exit(0)
    }

    companion object {
        const val ACTION_START = "dev.tetherx.app.client.action.START"
        const val ACTION_STOP = "dev.tetherx.app.client.action.STOP"
        const val ACTION_BIND_STATUS = "dev.tetherx.app.client.action.BIND_STATUS"
        const val EXTRA_HOST = "dev.tetherx.app.client.extra.HOST"

        private const val TAG = "TetherX.Client"
        private const val CHANNEL_ID = "tetherx_client"
        private const val NOTIFICATION_ID = 7201
        private const val REQUEST_STOP = 7202
        private const val REQUEST_OPEN = 7203
        private const val CONFIG_FILE = "hev-client.yml"
        private const val CLIENT_PROCESS_SUFFIX = ":client"
        private const val START_CHECK_DELAY_MS = 500L
        private const val WATCH_INTERVAL_MS = 2_000L
        private const val EXIT_FALLBACK_MS = 3_000L

        /** Client mode needs API 29+: the prebuilt hev .so files use native ELF TLS. */
        val isSupported: Boolean get() = Build.VERSION.SDK_INT >= 29

        fun isTelevision(context: Context): Boolean =
            (context.resources.configuration.uiMode and Configuration.UI_MODE_TYPE_MASK) ==
                Configuration.UI_MODE_TYPE_TELEVISION

        private fun named(name: String) = ThreadFactory { r -> Thread(r, name).apply { isDaemon = true } }
    }
}
