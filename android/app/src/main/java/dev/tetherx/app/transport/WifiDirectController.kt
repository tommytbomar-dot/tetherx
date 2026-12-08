package dev.tetherx.app.transport

import android.annotation.SuppressLint
import android.content.Context
import android.net.wifi.p2p.WifiP2pGroup
import android.net.wifi.p2p.WifiP2pManager
import java.net.Inet4Address
import java.net.NetworkInterface
import java.util.concurrent.atomic.AtomicBoolean

data class LocalWirelessEndpoint(
    val ip: String = "",
    val kind: String = "",
)

data class WifiDirectInfo(
    val active: Boolean = false,
    val ssid: String = "",
    val passphrase: String = "",
    val ownerIp: String = "",
    val error: String? = null,
)

/**
 * Unrooted Wi-Fi Direct Group Owner lifecycle controller using Android [WifiP2pManager].
 * When active, creates a local P2P group (`DIRECT-...`) on `192.168.49.1` so a laptop can
 * associate wirelessly without Android's metered Mobile Hotspot toggle.
 */
class WifiDirectController(
    private val context: Context,
    private val onInfoChanged: (WifiDirectInfo) -> Unit,
) {
    private val manager: WifiP2pManager? =
        runCatching { context.getSystemService(Context.WIFI_P2P_SERVICE) as? WifiP2pManager }.getOrNull()
    private var channel: WifiP2pManager.Channel? = null
    private val started = AtomicBoolean(false)

    @SuppressLint("MissingPermission")
    fun startGroup() {
        val mgr = manager
        if (mgr == null) {
            onInfoChanged(WifiDirectInfo(active = false, ownerIp = firstNonLoopbackIpv4(), error = "Wi-Fi Direct unsupported"))
            return
        }
        val ch = channel ?: mgr.initialize(context.applicationContext, context.mainLooper, null)?.also {
            channel = it
        }
        if (ch == null) {
            onInfoChanged(WifiDirectInfo(active = false, ownerIp = firstNonLoopbackIpv4(), error = "Wi-Fi P2P init failed"))
            return
        }
        started.set(true)
        mgr.createGroup(
            ch,
            object : WifiP2pManager.ActionListener {
                override fun onSuccess() {
                    requestGroupSnapshot()
                }

                override fun onFailure(reason: Int) {
                    // Group may already exist from a prior request; check requestGroupInfo first.
                    mgr.requestGroupInfo(ch) { group ->
                        if (group != null && !group.networkName.isNullOrBlank()) {
                            emitGroup(group)
                        } else {
                            onInfoChanged(
                                WifiDirectInfo(
                                    active = false,
                                    ownerIp = firstNonLoopbackIpv4(),
                                    error = p2pErrorMessage(reason),
                                ),
                            )
                        }
                    }
                }
            },
        )
    }

    @SuppressLint("MissingPermission")
    fun requestGroupSnapshot() {
        val mgr = manager ?: return
        val ch = channel ?: return
        mgr.requestGroupInfo(ch) { group ->
            if (group != null) {
                emitGroup(group)
            }
        }
    }

    @SuppressLint("MissingPermission")
    fun stopGroup() {
        started.set(false)
        val mgr = manager
        val ch = channel
        if (mgr != null && ch != null) {
            runCatching { mgr.removeGroup(ch, null) }
        }
        onInfoChanged(WifiDirectInfo())
    }

    private fun emitGroup(group: WifiP2pGroup) {
        val p2pIp = firstP2pIpv4().ifBlank { "192.168.49.1" }
        onInfoChanged(
            WifiDirectInfo(
                active = true,
                ssid = group.networkName.orEmpty(),
                passphrase = group.passphrase.orEmpty(),
                ownerIp = p2pIp,
                error = null,
            ),
        )
    }

    companion object {
        private val HOTSPOT_IFACE_PREFIXES = listOf("ap_br_", "swlan", "softap", "ap0", "ap1")
        private val EXCLUDED_IFACE_PREFIXES = listOf(
            "rmnet", "v4-rmnet", "ccmni", "tun", "dummy", "wondertap",
            "lo", "sit", "gre", "ip6", "ip_vti", "ncm", "rndis", "usb",
        )

        fun firstP2pIpv4(): String = collectUpIpv4Interfaces()
            .firstOrNull { (name, ip) -> name.startsWith("p2p") && isPrivateIpv4(ip) }
            ?.second
            .orEmpty()

        fun firstNonLoopbackIpv4(): String = detectBestWirelessEndpoint().ip

        fun detectBestWirelessEndpoint(): LocalWirelessEndpoint =
            selectBestWirelessEndpoint(collectUpIpv4Interfaces())

        internal fun selectBestWirelessEndpoint(interfaces: List<Pair<String, String>>): LocalWirelessEndpoint {
            val candidates = interfaces.filter { (rawName, rawIp) ->
                val name = rawName.trim().lowercase()
                val ip = rawIp.trim()
                name.isNotEmpty() &&
                    EXCLUDED_IFACE_PREFIXES.none { prefix -> name.startsWith(prefix) } &&
                    isPrivateIpv4(ip)
            }
            candidates.firstOrNull { (name, _) ->
                val lower = name.trim().lowercase()
                HOTSPOT_IFACE_PREFIXES.any { prefix -> lower.startsWith(prefix) }
            }?.let { (_, ip) ->
                return LocalWirelessEndpoint(ip = ip, kind = "hotspot")
            }
            candidates.firstOrNull { (name, _) ->
                name.trim().lowercase().startsWith("p2p")
            }?.let { (_, ip) ->
                return LocalWirelessEndpoint(ip = ip, kind = "wifi_direct")
            }
            candidates.firstOrNull { (name, _) ->
                name.trim().lowercase().startsWith("wlan")
            }?.let { (_, ip) ->
                return LocalWirelessEndpoint(ip = ip, kind = "wifi")
            }
            candidates.firstOrNull()?.let { (_, ip) ->
                return LocalWirelessEndpoint(ip = ip, kind = "wifi")
            }
            return LocalWirelessEndpoint()
        }

        private fun isPrivateIpv4(ip: String): Boolean {
            val parts = ip.trim().split('.')
            if (parts.size != 4) return false
            val octets = parts.map { it.toIntOrNull() ?: return false }
            if (octets.any { it < 0 || it > 255 }) return false
            return when {
                octets[0] == 10 -> true
                octets[0] == 172 && octets[1] in 16..31 -> true
                octets[0] == 192 && octets[1] == 168 -> true
                else -> false
            }
        }

        private fun collectUpIpv4Interfaces(): List<Pair<String, String>> {
            val ifaces = runCatching { NetworkInterface.getNetworkInterfaces() }.getOrNull() ?: return emptyList()
            val out = mutableListOf<Pair<String, String>>()
            while (ifaces.hasMoreElements()) {
                val iface = ifaces.nextElement()
                val name = iface.name ?: continue
                if (!runCatching { iface.isUp && !iface.isLoopback }.getOrDefault(false)) continue
                val addrs = iface.inetAddresses
                while (addrs.hasMoreElements()) {
                    val addr = addrs.nextElement()
                    if (addr is Inet4Address && !addr.isLoopbackAddress) {
                        val ip = addr.hostAddress.orEmpty()
                        if (ip.isNotBlank()) out.add(name to ip)
                    }
                }
            }
            return out
        }

        private fun p2pErrorMessage(reason: Int): String = when (reason) {
            WifiP2pManager.BUSY -> "Wi-Fi Direct busy (using LAN IP if available)"
            WifiP2pManager.P2P_UNSUPPORTED -> "Wi-Fi Direct unsupported on device"
            else -> "Wi-Fi Direct group creation denied (using LAN IP if on Wi-Fi)"
        }
    }
}
