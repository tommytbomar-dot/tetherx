package dev.tetherx.app.transport

import android.annotation.SuppressLint
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.net.wifi.p2p.WifiP2pConfig
import android.net.wifi.p2p.WifiP2pGroup
import android.net.wifi.p2p.WifiP2pManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import androidx.core.content.ContextCompat
import java.net.Inet4Address
import java.net.NetworkInterface
import java.security.SecureRandom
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
    val clientCount: Int = 0,
    val clients: List<String> = emptyList(),
    val frequencyMhz: Int = 0,
    val error: String? = null,
    /** Client IPv4 to device name. Only filled on Android 15+ (WifiP2pDevice.getIpAddress). */
    val clientIpNames: Map<String, String> = emptyMap(),
)

/**
 * Unrooted Wi-Fi Direct Group Owner lifecycle controller using Android [WifiP2pManager].
 *
 * When started, configures a persistent `DIRECT-TX-...` WPA2 group (on API 29+, falling
 * back cleanly to legacy `createGroup` on older OEM builds) on `192.168.49.1` so any
 * device can connect directly without requiring a laptop or Android's Mobile Hotspot toggle.
 */
class WifiDirectController(
    private val context: Context,
    private val onInfoChanged: (WifiDirectInfo) -> Unit,
) {
    private val appContext = context.applicationContext
    private val manager: WifiP2pManager? =
        runCatching { appContext.getSystemService(Context.WIFI_P2P_SERVICE) as? WifiP2pManager }.getOrNull()
    private val mainHandler = Handler(Looper.getMainLooper())
    private var channel: WifiP2pManager.Channel? = null
    private val started = AtomicBoolean(false)
    private val receiverRegistered = AtomicBoolean(false)

    private val p2pReceiver = object : BroadcastReceiver() {
        override fun onReceive(ctx: Context?, intent: Intent?) {
            if (!started.get()) return
            when (intent?.action) {
                WifiP2pManager.WIFI_P2P_CONNECTION_CHANGED_ACTION,
                WifiP2pManager.WIFI_P2P_THIS_DEVICE_CHANGED_ACTION -> requestGroupSnapshot()
                WifiP2pManager.WIFI_P2P_STATE_CHANGED_ACTION -> {
                    val state = intent.getIntExtra(WifiP2pManager.EXTRA_WIFI_STATE, -1)
                    if (state == WifiP2pManager.WIFI_P2P_STATE_DISABLED) {
                        onInfoChanged(
                            WifiDirectInfo(
                                active = false,
                                ownerIp = firstNonLoopbackIpv4(),
                                error = "Turn on Wi-Fi on this phone to enable Wi-Fi Direct",
                            ),
                        )
                    } else if (state == WifiP2pManager.WIFI_P2P_STATE_ENABLED) {
                        requestGroupSnapshot()
                    }
                }
            }
        }
    }

    @SuppressLint("MissingPermission")
    fun startGroup() {
        val mgr = manager
        if (mgr == null) {
            onInfoChanged(WifiDirectInfo(active = false, ownerIp = firstNonLoopbackIpv4(), error = "Wi-Fi Direct unsupported"))
            return
        }
        val ch = channel ?: mgr.initialize(appContext, Looper.getMainLooper(), null)?.also {
            channel = it
        }
        if (ch == null) {
            onInfoChanged(WifiDirectInfo(active = false, ownerIp = firstNonLoopbackIpv4(), error = "Wi-Fi P2P init failed"))
            return
        }
        started.set(true)
        registerP2pReceiver()

        val (savedSsid, savedPass) = loadOrCreateCredentials()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val config = runCatching {
                WifiP2pConfig.Builder()
                    .setNetworkName(savedSsid)
                    .setPassphrase(savedPass)
                    .enablePersistentMode(true)
                    // 2.4 GHz so older TVs, consoles and 2.4-only laptops can see the
                    // network. If the radio refuses, createGroup fails and we fall back to
                    // the legacy auto-band group below.
                    .setGroupOperatingBand(WifiP2pConfig.GROUP_OWNER_BAND_2GHZ)
                    .build()
            }.getOrNull()

            if (config != null) {
                mgr.createGroup(
                    ch,
                    config,
                    object : WifiP2pManager.ActionListener {
                        override fun onSuccess() {
                            scheduleSnapshotBurst()
                        }

                        override fun onFailure(reason: Int) {
                            handleCreateFailureOrLegacyFallback(mgr, ch, reason, allowLegacyFallback = true)
                        }
                    },
                )
                return
            }
        }
        startLegacyGroup(mgr, ch)
    }

    @SuppressLint("MissingPermission")
    private fun startLegacyGroup(mgr: WifiP2pManager, ch: WifiP2pManager.Channel) {
        mgr.createGroup(
            ch,
            object : WifiP2pManager.ActionListener {
                override fun onSuccess() {
                    scheduleSnapshotBurst()
                }

                override fun onFailure(reason: Int) {
                    handleCreateFailureOrLegacyFallback(mgr, ch, reason, allowLegacyFallback = false)
                }
            },
        )
    }

    @SuppressLint("MissingPermission")
    private fun handleCreateFailureOrLegacyFallback(
        mgr: WifiP2pManager,
        ch: WifiP2pManager.Channel,
        reason: Int,
        allowLegacyFallback: Boolean,
    ) {
        mgr.requestGroupInfo(ch) { group ->
            if (group != null && !group.networkName.isNullOrBlank()) {
                emitGroup(group)
            } else if (allowLegacyFallback) {
                startLegacyGroup(mgr, ch)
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

    private fun scheduleSnapshotBurst() {
        requestGroupSnapshot()
        mainHandler.postDelayed({ if (started.get()) requestGroupSnapshot() }, 600L)
        mainHandler.postDelayed({ if (started.get()) requestGroupSnapshot() }, 1_800L)
    }

    @SuppressLint("MissingPermission")
    fun requestGroupSnapshot() {
        val mgr = manager ?: return
        val ch = channel ?: return
        mgr.requestGroupInfo(ch) { group ->
            if (group != null && !group.networkName.isNullOrBlank()) {
                emitGroup(group)
            }
        }
    }

    /**
     * Watchdog check: unlike [requestGroupSnapshot], reports `active = false` when the group is
     * gone (e.g. torn down by the system) so the owner can re-request it. Never throws.
     */
    @SuppressLint("MissingPermission")
    fun verifyGroup() {
        if (!started.get()) return
        val mgr = manager ?: return
        val ch = channel ?: return
        runCatching {
            mgr.requestGroupInfo(ch) { group ->
                if (!started.get()) return@requestGroupInfo
                if (group != null && !group.networkName.isNullOrBlank()) {
                    emitGroup(group)
                } else {
                    onInfoChanged(WifiDirectInfo(active = false, ownerIp = firstNonLoopbackIpv4()))
                }
            }
        }
    }

    @SuppressLint("MissingPermission")
    fun stopGroup() {
        started.set(false)
        mainHandler.removeCallbacksAndMessages(null)
        unregisterP2pReceiver()
        val mgr = manager
        val ch = channel
        if (mgr != null && ch != null) {
            runCatching { mgr.removeGroup(ch, null) }
        }
        onInfoChanged(WifiDirectInfo())
    }

    private fun registerP2pReceiver() {
        if (!receiverRegistered.compareAndSet(false, true)) return
        val filter = IntentFilter().apply {
            addAction(WifiP2pManager.WIFI_P2P_STATE_CHANGED_ACTION)
            addAction(WifiP2pManager.WIFI_P2P_CONNECTION_CHANGED_ACTION)
            addAction(WifiP2pManager.WIFI_P2P_THIS_DEVICE_CHANGED_ACTION)
        }
        runCatching {
            ContextCompat.registerReceiver(appContext, p2pReceiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
        }.onFailure {
            receiverRegistered.set(false)
        }
    }

    private fun unregisterP2pReceiver() {
        if (!receiverRegistered.compareAndSet(true, false)) return
        runCatching { appContext.unregisterReceiver(p2pReceiver) }
    }

    private fun loadOrCreateCredentials(): Pair<String, String> {
        val prefs = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val existingSsid = prefs.getString(KEY_SSID, "").orEmpty()
        val existingPass = prefs.getString(KEY_PASSPHRASE, "").orEmpty()
        if (existingSsid.startsWith("DIRECT-") && existingPass.length >= 8) {
            return existingSsid to existingPass
        }
        val ssid = normalizeDirectSsid("DIRECT-TX-TetherX")
        val pass = generateReadablePassphrase()
        prefs.edit().putString(KEY_SSID, ssid).putString(KEY_PASSPHRASE, pass).apply()
        return ssid to pass
    }

    private fun emitGroup(group: WifiP2pGroup) {
        val p2pIp = firstP2pIpv4().ifBlank { DEFAULT_OWNER_IP }
        val connectedClients = group.clientList.orEmpty().map { dev ->
            dev.deviceName?.takeIf { it.isNotBlank() } ?: dev.deviceAddress.orEmpty()
        }.filter { it.isNotBlank() }
        val ipNames = clientIpNames(group)
        val freq = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            runCatching { group.frequency }.getOrDefault(0)
        } else {
            0
        }
        onInfoChanged(
            WifiDirectInfo(
                active = true,
                ssid = group.networkName.orEmpty(),
                passphrase = group.passphrase.orEmpty(),
                ownerIp = p2pIp,
                clientCount = connectedClients.size,
                clients = connectedClients,
                frequencyMhz = freq,
                error = null,
                clientIpNames = ipNames,
            ),
        )
    }

    /**
     * Maps each client's IPv4 to its device name using WifiP2pDevice.getIpAddress() (API 35).
     * Older releases return an empty map. Any failure (OEM quirks, missing method) is swallowed.
     */
    private fun clientIpNames(group: WifiP2pGroup): Map<String, String> {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.VANILLA_ICE_CREAM) return emptyMap()
        return runCatching {
            val out = LinkedHashMap<String, String>()
            for (dev in group.clientList.orEmpty()) {
                val name = dev.deviceName?.trim().orEmpty()
                if (name.isEmpty()) continue
                val ip = runCatching { dev.ipAddress }.getOrNull() as? Inet4Address ?: continue
                val host = ip.hostAddress?.takeIf { it.isNotBlank() } ?: continue
                out[host] = name
            }
            out as Map<String, String>
        }.getOrDefault(emptyMap())
    }

    companion object {
        const val DEFAULT_OWNER_IP = "192.168.49.1"
        private const val PREFS_NAME = "tetherx_wifi_direct"
        private const val KEY_SSID = "direct_ssid"
        private const val KEY_PASSPHRASE = "direct_passphrase"
        private const val PASSPHRASE_ALPHABET = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789"
        private val HOTSPOT_IFACE_PREFIXES = listOf("ap_br_", "swlan", "softap", "ap0", "ap1")
        private val EXCLUDED_IFACE_PREFIXES = listOf(
            "rmnet", "v4-rmnet", "ccmni", "tun", "dummy", "wondertap",
            "lo", "sit", "gre", "ip6", "ip_vti", "ncm", "rndis", "usb",
        )

        fun normalizeDirectSsid(raw: String): String {
            val cleaned = raw.trim().replace(Regex("[^A-Za-z0-9_-]"), "")
            val body = if (Regex("^DIRECT-[A-Za-z0-9]{2}-.+").matches(cleaned)) {
                cleaned
            } else {
                val suffix = cleaned.removePrefix("DIRECT-").trim('-').ifBlank { "TetherX" }
                "DIRECT-TX-$suffix"
            }
            return body.take(32)
        }

        fun generateReadablePassphrase(length: Int = 12): String {
            val targetLen = length.coerceIn(8, 63)
            val rng = SecureRandom()
            return buildString(targetLen) {
                repeat(targetLen) {
                    append(PASSPHRASE_ALPHABET[rng.nextInt(PASSPHRASE_ALPHABET.length)])
                }
            }
        }

        fun buildWifiQrPayload(ssid: String, passphrase: String): String {
            fun esc(v: String): String = v
                .replace("\\", "\\\\")
                .replace(";", "\\;")
                .replace(",", "\\,")
                .replace(":", "\\:")
            return "WIFI:T:WPA;S:${esc(ssid)};P:${esc(passphrase)};;"
        }

        fun firstP2pIpv4(): String = collectUpIpv4Interfaces()
            .firstOrNull { (name, ip) -> name.startsWith("p2p") && isPrivateIpv4(ip) }
            ?.second
            .orEmpty()

        fun firstNonLoopbackIpv4(): String = detectBestWirelessEndpoint().ip

        /**
         * [stationIp]: IPv4 of the Wi-Fi network this phone is joined to as a client (from
         * ConnectivityManager), or blank. When set it wins over a Wi-Fi Direct group, so a
         * bridge switched on before Wi-Fi joined the laptop's hotspot shows the reachable host.
         */
        fun detectBestWirelessEndpoint(stationIp: String = ""): LocalWirelessEndpoint =
            selectBestWirelessEndpoint(collectUpIpv4Interfaces(), stationIp)

        internal fun selectBestWirelessEndpoint(
            interfaces: List<Pair<String, String>>,
            stationIp: String = "",
        ): LocalWirelessEndpoint {
            val station = stationIp.trim()
            if (isUsableStationIpv4(station)) {
                return LocalWirelessEndpoint(ip = station, kind = "wifi")
            }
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

        /** A unicast IPv4 a peer on the same Wi-Fi could reach (not loopback/link-local/CLAT). */
        internal fun isUsableStationIpv4(ip: String): Boolean {
            val parts = ip.trim().split('.')
            if (parts.size != 4) return false
            val octets = parts.map { it.toIntOrNull() ?: return false }
            if (octets.any { it < 0 || it > 255 }) return false
            return when {
                octets[0] == 0 || octets[0] == 127 || octets[0] >= 224 -> false
                octets[0] == 169 && octets[1] == 254 -> false
                octets[0] == 192 && octets[1] == 0 && octets[2] == 0 -> false // 464xlat CLAT
                else -> true
            }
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
            WifiP2pManager.BUSY -> "Wi-Fi Direct busy — toggle Wi-Fi off/on and retry"
            WifiP2pManager.P2P_UNSUPPORTED -> "Wi-Fi Direct unsupported on device"
            else -> "Wi-Fi Direct permission or Wi-Fi radio unavailable"
        }
    }
}
