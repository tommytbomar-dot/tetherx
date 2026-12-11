package dev.tetherx.app.ui.client

import android.content.ActivityNotFoundException
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.platform.LocalContext
import dev.tetherx.app.client.ClientController
import dev.tetherx.app.client.ClientPrefs
import dev.tetherx.app.client.ClientVpnService
import dev.tetherx.app.client.HostEndpoint
import dev.tetherx.app.client.HostParseResult
import dev.tetherx.app.ui.theme.TetherXTheme

/**
 * Shared plumbing for the client screens: VPN consent, start/stop, and attaching to
 * [ClientController] while visible. Never touches the host-side TetherXService.
 */
abstract class ClientHostActivity : ComponentActivity() {

    private var pendingHost: String? = null

    private val consentLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val host = pendingHost
        pendingHost = null
        val endpoint = (host?.let { HostEndpoint.parse(it) } as? HostParseResult.Valid)?.endpoint
            ?: return@registerForActivityResult
        val granted = result.resultCode == RESULT_OK ||
            runCatching { VpnService.prepare(this) == null }.getOrDefault(false)
        if (granted) {
            ClientController.start(this, endpoint)
        } else {
            ClientController.reportError("VPN permission wasn't granted, so client mode can't start.", endpoint.display())
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        pendingHost = savedInstanceState?.getString(KEY_PENDING_HOST)
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putString(KEY_PENDING_HOST, pendingHost)
    }

    override fun onStart() {
        super.onStart()
        ClientController.attach(this)
    }

    override fun onStop() {
        ClientController.detach()
        super.onStop()
    }

    protected fun connect(endpoint: HostEndpoint) {
        ClientPrefs.saveHost(this, endpoint.display())
        val consent = try {
            VpnService.prepare(this)
        } catch (e: Exception) {
            ClientController.reportError("Couldn't ask for VPN permission (${e.javaClass.simpleName}).", endpoint.display())
            return
        }
        if (consent == null) {
            ClientController.start(this, endpoint)
            return
        }
        pendingHost = endpoint.display()
        try {
            consentLauncher.launch(consent)
        } catch (_: ActivityNotFoundException) {
            pendingHost = null
            ClientController.reportError("This device has no VPN permission screen.", endpoint.display())
        }
    }

    protected fun disconnect() {
        ClientController.stop(this)
    }

    private companion object {
        const val KEY_PENDING_HOST = "pending_host"
    }
}

/** Phone/tablet client screen, opened from Settings. Not exported. */
class ClientActivity : ClientHostActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (!ClientVpnService.isSupported) {
            finish()
            return
        }
        enableEdgeToEdge()
        setContent {
            TetherXTheme {
                val context = LocalContext.current
                var savedHost by remember { mutableStateOf<String?>(null) }
                LaunchedEffect(Unit) { savedHost = ClientPrefs.loadHost(context) }
                ClientScreen(
                    savedHost = savedHost,
                    onBack = ::finish,
                    onConnect = ::connect,
                    onDisconnect = ::disconnect,
                )
            }
        }
    }
}

/**
 * Android TV / Google TV / Fire TV launcher entry (LEANBACK_LAUNCHER): one big status card and
 * one focused Connect/Disconnect button. Back leaves the activity; the tunnel keeps running.
 */
class TvClientActivity : ClientHostActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            TetherXTheme(darkTheme = true) {
                val context = LocalContext.current
                var savedHost by remember { mutableStateOf<String?>(null) }
                LaunchedEffect(Unit) { savedHost = ClientPrefs.loadHost(context) }
                TvClientScreen(
                    supported = ClientVpnService.isSupported,
                    androidRelease = Build.VERSION.RELEASE ?: "",
                    savedHost = savedHost,
                    onConnect = ::connect,
                    onDisconnect = ::disconnect,
                    onClose = ::finish,
                )
            }
        }
    }
}
