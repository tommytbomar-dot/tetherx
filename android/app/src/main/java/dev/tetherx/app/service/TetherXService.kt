package dev.tetherx.app.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.SharedPreferences
import android.content.pm.ServiceInfo
import android.hardware.usb.UsbAccessory
import android.hardware.usb.UsbManager
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.VpnService
import android.os.BatteryManager
import android.os.Binder
import android.Manifest
import android.content.pm.PackageManager
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.ParcelFileDescriptor
import android.os.PowerManager
import android.system.OsConstants
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import androidx.core.content.IntentCompat
import dev.tetherx.app.allowance.AllowanceHub
import dev.tetherx.app.allowance.AllowanceMonitor
import dev.tetherx.app.allowance.AllowanceNotifier
import dev.tetherx.app.allowance.NetworkStatsUsageSource
import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.data.DeviceProfileStore
import dev.tetherx.app.data.FileUsageHistoryStore
import dev.tetherx.app.data.JsonDeviceProfileStore
import dev.tetherx.app.diag.DiagLog
import dev.tetherx.app.diag.DiagnosticsHub
import dev.tetherx.app.diag.SelfHealSupervisor
import dev.tetherx.app.net.AndroidOutboundNetwork
import dev.tetherx.app.net.ClientPolicy
import dev.tetherx.app.net.DestinationGuard
import dev.tetherx.app.net.ForwardProxyEngine
import dev.tetherx.app.net.SessionEngineFrameSink
import dev.tetherx.app.net.SplitTunnelMode
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.net.SplitTunnelStore
import dev.tetherx.app.net.HostBlocklist
import dev.tetherx.app.net.ProxyPolicyEngine
import dev.tetherx.app.net.StandaloneProxyServer
import dev.tetherx.app.net.StandaloneProxyStats
import dev.tetherx.app.net.WifiCredentials
import dev.tetherx.app.proto.ResumeProto
import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import dev.tetherx.app.transport.AdbTransportListener
import dev.tetherx.app.transport.AoaTransportHandler
import dev.tetherx.app.transport.HotspotJoinStatus
import dev.tetherx.app.transport.HotspotJoiner
import dev.tetherx.app.transport.LaptopHotspotConfig
import dev.tetherx.app.transport.WifiDirectController
import dev.tetherx.app.transport.WifiDirectInfo
import dev.tetherx.app.transport.WirelessTransportListener
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.json.Json
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.max

/**
 * Foreground [VpnService] managing TX v1 transport sessions, physical non-VPN network binding
 * for Forward Tether, split-tunneled TUN routing for Reverse Tether & Virtual LAN, and WakeLock.
 */
class TetherXService : VpnService() {

    interface VpnBuilderAdapter {
        fun setSession(session: String)
        fun setMtu(mtu: Int)
        fun addAddress(address: String, prefixLength: Int)
        fun addRoute(address: String, prefixLength: Int)
        fun addDnsServer(address: String)
        fun addAllowedApplication(packageName: String)
        fun addDisallowedApplication(packageName: String)
        fun setBlocking(blocking: Boolean)
        fun allowFamily(family: Int) {}
    }

    private class AndroidVpnBuilder(
        private val rawBuilder: VpnService.Builder,
    ) : VpnBuilderAdapter {
        private val disallowed = LinkedHashSet<String>()
        private val allowed = LinkedHashSet<String>()

        override fun setSession(session: String) {
            rawBuilder.setSession(session)
        }

        override fun setMtu(mtu: Int) {
            rawBuilder.setMtu(mtu)
        }

        override fun addAddress(address: String, prefixLength: Int) {
            rawBuilder.addAddress(address, prefixLength)
        }

        override fun addRoute(address: String, prefixLength: Int) {
            rawBuilder.addRoute(address, prefixLength)
        }

        override fun addDnsServer(address: String) {
            rawBuilder.addDnsServer(address)
        }

        override fun addAllowedApplication(packageName: String) {
            if (packageName != SELF_PACKAGE) {
                allowed.add(packageName)
            }
        }

        override fun addDisallowedApplication(packageName: String) {
            disallowed.add(packageName)
        }

        override fun setBlocking(blocking: Boolean) {
            rawBuilder.setBlocking(blocking)
        }

        override fun allowFamily(family: Int) {
            rawBuilder.allowFamily(family)
        }

        fun establish(): ParcelFileDescriptor? {
            // Android's VpnService.Builder throws UnsupportedOperationException if both
            // addAllowedApplication and addDisallowedApplication are invoked on the same builder.
            // In allowlist mode, omitting SELF_PACKAGE excludes TetherX automatically.
            if (allowed.isNotEmpty()) {
                var addedAny = false
                for (pkg in allowed) {
                    if (pkg != SELF_PACKAGE) {
                        runCatching {
                            rawBuilder.addAllowedApplication(pkg)
                            addedAny = true
                        }
                    }
                }
                if (!addedAny) {
                    runCatching { rawBuilder.addDisallowedApplication(SELF_PACKAGE) }
                }
            } else {
                for (pkg in disallowed) {
                    runCatching { rawBuilder.addDisallowedApplication(pkg) }
                }
                if (SELF_PACKAGE !in disallowed) {
                    runCatching { rawBuilder.addDisallowedApplication(SELF_PACKAGE) }
                }
            }
            return rawBuilder.establish()
        }
    }

    internal data class PhysicalNetworkCandidate<K>(
        val key: K,
        val hasInternet: Boolean,
        val notVpn: Boolean,
        val isDun: Boolean = false,
        val isValidated: Boolean = false,
        val transportType: String = "other",
    )

    companion object {
        private const val SESSION_PREFS = "tetherx_session"
        const val PREF_SESSION_RESUME = "session_resume"
        const val DEFAULT_RESUME_WINDOW_MS = 60_000L
        private val RESUME_TOKEN_RE = Regex("^[0-9a-f]{32}$")
        const val SELF_PACKAGE = "dev.tetherx.app"
        const val DEFAULT_MTU = 1500
        const val DEFAULT_LAN_IPV4 = "10.214.0.10"
        const val DEFAULT_LAN_IPV6 = "fd7e:7e40::10"
        const val DEFAULT_DNS_IPV4 = "10.214.0.1"
        private const val MAIN_ACTIVITY_CLASS = "dev.tetherx.app.ui.MainActivity"

        const val ACTION_START = "dev.tetherx.app.action.START"
        private const val HOTSPOT_PREFS = "tetherx_hotspot"
        private const val PREF_WIFI_DIRECT_ON = "wifi_direct_on"
        /** PC wireless bridge (TLS listener) left on by the user; restored on restart/boot. */
        private const val PREF_WIRELESS_BRIDGE_ON = "wireless_bridge_on"
        /** Set by ACTION_STOP ("Stop sharing"); cleared by any explicit start action. */
        private const val PREF_USER_STOPPED = "user_stopped"
        private const val PREF_AD_BLOCK = "ad_block"
        private const val TAG = "TetherX.Service"
        private const val HOTSPOT_WATCHDOG_TICKS = 10L
        private const val AUTO_PAUSE_POLL_TICKS = 5L
        private const val NOTIFICATION_MIN_INTERVAL_MS = 1_000L
        /** 32 so a 31-day billing cycle is fully covered (per-device cycle usage in the UI). */
        private const val USAGE_HISTORY_DAYS = 32

        /**
         * True after the user pressed "Stop sharing" (notification, tile or app) until something
         * explicitly starts sharing again. MainActivity can use it to skip auto-start on launch.
         */
        fun wasStoppedByUser(context: Context): Boolean = runCatching {
            context.getSharedPreferences(HOTSPOT_PREFS, Context.MODE_PRIVATE).getBoolean(PREF_USER_STOPPED, false)
        }.getOrDefault(false)

        /** Whether the hotspot should come back on its own (boot, update, process restart). */
        fun shouldRestoreHotspot(context: Context): Boolean = runCatching {
            val prefs = context.getSharedPreferences(HOTSPOT_PREFS, Context.MODE_PRIVATE)
            prefs.getBoolean(PREF_WIFI_DIRECT_ON, false) &&
                !prefs.getBoolean(PREF_USER_STOPPED, false) &&
                hasWifiDirectPermission(context)
        }.getOrDefault(false)

        /** Whether the PC wireless bridge should come back on its own (boot, update, process restart). */
        fun shouldRestoreWirelessBridge(context: Context): Boolean = runCatching {
            val prefs = context.getSharedPreferences(HOTSPOT_PREFS, Context.MODE_PRIVATE)
            shouldRestoreWirelessBridge(
                bridgeOn = prefs.getBoolean(PREF_WIRELESS_BRIDGE_ON, false),
                userStopped = prefs.getBoolean(PREF_USER_STOPPED, false),
            )
        }.getOrDefault(false)

        internal fun shouldRestoreWirelessBridge(bridgeOn: Boolean, userStopped: Boolean): Boolean =
            bridgeOn && !userStopped

        /** The user turned the bridge off: don't bring it back on restart or boot. */
        fun forgetWirelessBridge(context: Context) {
            runCatching {
                context.getSharedPreferences(HOTSPOT_PREFS, Context.MODE_PRIVATE)
                    .edit().putBoolean(PREF_WIRELESS_BRIDGE_ON, false).apply()
            }
        }

        /**
         * Wi-Fi lock modes held while the PC bridge is on. LOW_LATENCY (API 29+) is only in
         * effect while the app is in front with the screen on; HIGH_PERF covers the rest on
         * releases where it still works (API 34+ maps it to LOW_LATENCY). Holding both is the
         * combination WifiManager documents.
         */
        @Suppress("DEPRECATION")
        internal fun bridgeWifiLockModes(sdkInt: Int): List<Int> =
            if (sdkInt >= Build.VERSION_CODES.Q) {
                listOf(WifiManager.WIFI_MODE_FULL_LOW_LATENCY, WifiManager.WIFI_MODE_FULL_HIGH_PERF)
            } else {
                listOf(WifiManager.WIFI_MODE_FULL_HIGH_PERF)
            }

        /**
         * A Wi-Fi Direct group started only because the bridge came up before Wi-Fi joined an
         * access point is dropped once the phone is a Wi-Fi client (station IP known), unless the
         * hotspot feature uses it or someone is connected to it. A second group on another
         * channel makes the radio time-share, which hurts an already weak link.
         */
        internal fun shouldDropBridgeOnlyP2pGroup(
            bridgeOn: Boolean,
            hotspotOn: Boolean,
            stationIp: String,
            groupActive: Boolean,
            groupClientCount: Int,
        ): Boolean = bridgeOn && !hotspotOn && groupActive && groupClientCount == 0 &&
            WifiDirectController.isUsableStationIpv4(stationIp)

        internal fun hasWifiDirectPermission(context: Context): Boolean {
            val perm = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                Manifest.permission.NEARBY_WIFI_DEVICES
            } else {
                Manifest.permission.ACCESS_FINE_LOCATION
            }
            return ContextCompat.checkSelfPermission(context, perm) == PackageManager.PERMISSION_GRANTED
        }

        /**
         * Profiles shown in state: stored (user) profiles, with blank names filled from
         * Wi-Fi Direct device names ([autoNames], IP to name). User-set names always win.
         */
        internal fun mergeProfileNames(
            stored: Map<String, DeviceProfile>,
            autoNames: Map<String, String>,
        ): Map<String, DeviceProfile> {
            if (autoNames.isEmpty()) return stored
            val out = LinkedHashMap(stored)
            for ((ip, name) in autoNames) {
                if (ip.isBlank() || name.isBlank()) continue
                val existing = out[ip]
                if (existing == null) {
                    out[ip] = DeviceProfile(address = ip, name = name)
                } else if (existing.name.isBlank()) {
                    out[ip] = existing.copy(name = name)
                }
            }
            return out
        }

        /** Appends [sample], keeping the newest [ServiceState.SPEED_HISTORY_SIZE]. Idle repeats are skipped. */
        internal fun appendSpeedSample(history: List<SpeedSample>, sample: SpeedSample): List<SpeedSample> {
            val last = history.lastOrNull()
            if (last != null && last.rxMbps == 0.0 && last.txMbps == 0.0 && sample.rxMbps == 0.0 && sample.txMbps == 0.0) {
                return history
            }
            val next = if (history.size >= ServiceState.SPEED_HISTORY_SIZE) {
                history.subList(history.size - ServiceState.SPEED_HISTORY_SIZE + 1, history.size) + sample
            } else {
                history + sample
            }
            return next
        }
        const val ACTION_STOP = "dev.tetherx.app.action.STOP"
        const val ACTION_ATTACH_AOA = "dev.tetherx.app.action.ATTACH_AOA"
        const val ACTION_START_WIRELESS = "dev.tetherx.app.action.START_WIRELESS"
        const val ACTION_STOP_WIRELESS = "dev.tetherx.app.action.STOP_WIRELESS"
        const val ACTION_START_WIFI_DIRECT = "dev.tetherx.app.action.START_WIFI_DIRECT"
        /** Saves the laptop hotspot (EXTRA_LAPTOP_SSID / EXTRA_LAPTOP_PSK; blank SSID = off). Never starts foreground. */
        const val ACTION_SET_LAPTOP_HOTSPOT = "dev.tetherx.app.action.SET_LAPTOP_HOTSPOT"
        const val EXTRA_LAPTOP_SSID = "laptop_ssid"
        const val EXTRA_LAPTOP_PSK = "laptop_psk"
        const val EXTRA_LAPTOP_BSSID = "laptop_bssid"
        const val ACTION_STOP_WIFI_DIRECT = "dev.tetherx.app.action.STOP_WIFI_DIRECT"
        const val ACTION_SET_MODE = "dev.tetherx.app.action.SET_MODE"
        const val ACTION_RELOAD_POLICY = "dev.tetherx.app.action.RELOAD_POLICY"
        const val ACTION_VPN_CONSENT_GRANTED = "dev.tetherx.app.action.VPN_CONSENT_GRANTED"

        // Extension-point actions (Step 0). Like ACTION_STOP_WIFI_DIRECT they never start foreground.
        const val ACTION_SET_DEVICE_PROFILE = "dev.tetherx.app.action.SET_DEVICE_PROFILE"
        const val ACTION_FORGET_DEVICE = "dev.tetherx.app.action.FORGET_DEVICE"
        /** Revoke a newly paired wireless computer ([EXTRA_CLIENT_ID]); from the "paired" notice. */
        const val ACTION_REVOKE_WIRELESS_CLIENT = "dev.tetherx.app.action.REVOKE_WIRELESS_CLIENT"
        const val EXTRA_CLIENT_ID = "client_id"
        const val ACTION_SET_AD_BLOCK = "dev.tetherx.app.action.SET_AD_BLOCK"
        const val ACTION_PAUSE_HOTSPOT = "dev.tetherx.app.action.PAUSE_HOTSPOT"
        /** Allowance plan edited in the app: re-evaluate now. Never starts foreground. */
        const val ACTION_ALLOWANCE_CHANGED = "dev.tetherx.app.action.ALLOWANCE_CHANGED"
        /** Lift the allowance auto-pause of guests; [EXTRA_FOR_CYCLE] true = until reset, else 1 hour. */
        const val ACTION_ALLOWANCE_RESUME = "dev.tetherx.app.action.ALLOWANCE_RESUME"
        const val EXTRA_FOR_CYCLE = "for_cycle"
        const val REASON_ALLOWANCE = "Hotspot allowance reached"

        const val EXTRA_MODE = "mode"
        const val EXTRA_REQUEST_VPN_CONSENT = "request_vpn_consent"
        /** JSON-encoded [DeviceProfile] (kotlinx.serialization). */
        const val EXTRA_DEVICE_PROFILE_JSON = "device_profile_json"
        const val EXTRA_ADDRESS = "address"
        const val EXTRA_ENABLED = "enabled"

        private val profileJson = Json { ignoreUnknownKeys = true }

        fun encodeDeviceProfile(profile: DeviceProfile): String =
            profileJson.encodeToString(DeviceProfile.serializer(), profile)

        /** Returns null for null/blank/malformed input. */
        fun decodeDeviceProfile(json: String?): DeviceProfile? {
            if (json.isNullOrBlank()) return null
            return runCatching { profileJson.decodeFromString(DeviceProfile.serializer(), json) }.getOrNull()
        }

        private const val CHANNEL_ID = "tetherx_bridge"
        private const val CONSENT_CHANNEL_ID = "tetherx_consent"
        private const val NOTIFICATION_ID = 1001
        private const val CONSENT_NOTIFICATION_ID = 1002
        private const val PAIRED_NOTIFICATION_ID = 1003
        private const val TUN_OUT_QUEUE_CAP = 512

        private val _stateFlow = MutableStateFlow(ServiceState())
        val stateFlow: StateFlow<ServiceState> = _stateFlow.asStateFlow()

        private val activeInstance = AtomicReference<TetherXService?>(null)

        fun attachActiveTransport(transportName: String, input: InputStream, output: OutputStream): Boolean {
            val service = activeInstance.get() ?: return false
            service.attachTransport(transportName, input, output)
            return true
        }

        fun normalizeMode(mode: String?): String? {
            val normalized = mode?.trim()?.lowercase().orEmpty()
            return if (normalized in setOf("both", "forward", "reverse", "lan")) normalized else null
        }

        fun requiresVpn(mode: String): Boolean = when (mode.lowercase()) {
            "forward", "" -> false
            "both", "reverse", "lan" -> true
            else -> true
        }

        internal fun isEligiblePhysicalNetwork(candidate: PhysicalNetworkCandidate<*>): Boolean =
            candidate.hasInternet && candidate.notVpn && !candidate.isDun

        internal fun isEligiblePhysicalNetwork(caps: NetworkCapabilities?): Boolean {
            if (caps == null) return false
            return caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) &&
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) &&
                !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_DUN)
        }

        internal fun <K> selectBestPhysicalNetwork(
            candidates: Iterable<PhysicalNetworkCandidate<K>>,
            activeNetworkKey: K? = null,
            cellularOnly: Boolean = false,
        ): PhysicalNetworkCandidate<K>? {
            return candidates
                .asSequence()
                .filter {
                    isEligiblePhysicalNetwork(it) &&
                        (!cellularOnly || it.transportType.equals("cellular", ignoreCase = true))
                }
                .maxWithOrNull(
                    compareBy<PhysicalNetworkCandidate<K>>(
                        { it.isValidated },
                        { !cellularOnly && activeNetworkKey != null && it.key == activeNetworkKey },
                        { transportPriority(it.transportType) },
                    ),
                )
        }

        internal fun <K> selectBestPhysicalNetworkKey(
            candidates: Iterable<PhysicalNetworkCandidate<K>>,
            activeNetworkKey: K? = null,
            cellularOnly: Boolean = false,
        ): K? = selectBestPhysicalNetwork(candidates, activeNetworkKey, cellularOnly)?.key

        private fun transportPriority(transportType: String): Int = when (transportType.lowercase()) {
            "ethernet" -> 3
            "wifi" -> 2
            "cellular" -> 1
            else -> 0
        }

        private fun <K> toPhysicalNetworkCandidate(
            key: K,
            caps: NetworkCapabilities,
        ): PhysicalNetworkCandidate<K> {
            val transportType = when {
                caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "ethernet"
                caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "wifi"
                caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) -> "cellular"
                else -> "other"
            }
            return PhysicalNetworkCandidate(
                key = key,
                hasInternet = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET),
                notVpn = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN),
                isDun = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_DUN),
                isValidated = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED),
                transportType = transportType,
            )
        }

        fun allowsForward(mode: String): Boolean = when (mode.lowercase()) {
            "both", "forward", "lan", "" -> true
            "reverse" -> false
            else -> true
        }

        fun resolveHandshakeStatus(requestedMode: String, vpnPrepared: Boolean): String =
            if (requiresVpn(requestedMode) && !vpnPrepared) "pending_vpn_consent" else "ok"

        /**
         * Configures [builder] for Reverse Tether or Virtual LAN routing while ALWAYS
         * excluding [SELF_PACKAGE] (`dev.tetherx.app`) to prevent VPN routing loops.
         */
        fun configureVpnBuilder(
            builder: VpnBuilderAdapter,
            config: TxProto.HelloPayload,
            policy: SplitTunnelPolicy,
        ): VpnBuilderAdapter {
            configureVpnCore(builder, config)

            // ALWAYS disallow dev.tetherx.app regardless of ALL / EXCLUDE_SELECTED / INCLUDE_SELECTED mode.
            builder.addDisallowedApplication(SELF_PACKAGE)

            when (policy.mode) {
                SplitTunnelMode.ALL -> Unit
                SplitTunnelMode.EXCLUDE_SELECTED -> {
                    for (pkg in policy.packages) {
                        val trimmed = pkg.trim()
                        if (trimmed.isNotEmpty() && trimmed != SELF_PACKAGE) {
                            builder.addDisallowedApplication(trimmed)
                        }
                    }
                }
                SplitTunnelMode.INCLUDE_SELECTED -> {
                    for (pkg in policy.packages) {
                        val trimmed = pkg.trim()
                        if (trimmed.isNotEmpty() && trimmed != SELF_PACKAGE) {
                            builder.addAllowedApplication(trimmed)
                        }
                    }
                }
            }
            return builder
        }

        fun configureVpnBuilder(
            builder: VpnService.Builder,
            config: TxProto.HelloPayload,
            policy: SplitTunnelPolicy,
        ): VpnService.Builder {
            configureVpnCore(DirectVpnBuilder(builder), config)

            val filtered = policy.packages.asSequence()
                .map { it.trim() }
                .filter { it.isNotEmpty() && it != SELF_PACKAGE }
                .toList()
            if (policy.mode == SplitTunnelMode.INCLUDE_SELECTED && filtered.isNotEmpty()) {
                var addedAny = false
                for (pkg in filtered) {
                    runCatching {
                        builder.addAllowedApplication(pkg)
                        addedAny = true
                    }
                }
                if (!addedAny) {
                    runCatching { builder.addDisallowedApplication(SELF_PACKAGE) }
                }
            } else {
                runCatching { builder.addDisallowedApplication(SELF_PACKAGE) }
                if (policy.mode == SplitTunnelMode.EXCLUDE_SELECTED) {
                    for (pkg in filtered) {
                        runCatching { builder.addDisallowedApplication(pkg) }
                    }
                }
            }
            return builder
        }

        private fun configureVpnCore(builder: VpnBuilderAdapter, config: TxProto.HelloPayload) {
            val mode = config.mode.ifBlank { "forward" }.lowercase()
            val mtu = if (config.mtu in 576..65535) config.mtu else DEFAULT_MTU
            val ipv4 = config.ipv4.ifBlank { DEFAULT_LAN_IPV4 }
            val ipv6 = config.ipv6.trim()

            builder.setSession("TetherX")
            builder.setMtu(mtu)
            builder.setBlocking(true)

            builder.addAddress(ipv4, 24)
            builder.allowFamily(OsConstants.AF_INET)
            if (mode == "lan") {
                builder.addRoute(deriveIpv4SubnetPrefix(ipv4), 24)
            } else {
                builder.addRoute("0.0.0.0", 0)
            }

            if (ipv6.isNotBlank()) {
                builder.addAddress(ipv6, 64)
                builder.allowFamily(OsConstants.AF_INET6)
                if (mode == "lan") {
                    builder.addRoute(deriveIpv6SubnetPrefix(ipv6), 64)
                } else {
                    builder.addRoute("::", 0)
                }
            }

            if (mode != "lan") {
                val dnsList = if (config.dns.isNotEmpty()) config.dns else listOf(DEFAULT_DNS_IPV4)
                for (dns in dnsList) {
                    val trimmed = dns.trim()
                    if (trimmed.isNotEmpty()) {
                        builder.addDnsServer(trimmed)
                    }
                }
            }
        }

        private class DirectVpnBuilder(
            private val rawBuilder: VpnService.Builder,
        ) : VpnBuilderAdapter {
            override fun setSession(session: String) { rawBuilder.setSession(session) }
            override fun setMtu(mtu: Int) { rawBuilder.setMtu(mtu) }
            override fun addAddress(address: String, prefixLength: Int) { rawBuilder.addAddress(address, prefixLength) }
            override fun addRoute(address: String, prefixLength: Int) { rawBuilder.addRoute(address, prefixLength) }
            override fun addDnsServer(address: String) { rawBuilder.addDnsServer(address) }
            override fun addAllowedApplication(packageName: String) { rawBuilder.addAllowedApplication(packageName) }
            override fun addDisallowedApplication(packageName: String) { rawBuilder.addDisallowedApplication(packageName) }
            override fun setBlocking(blocking: Boolean) { rawBuilder.setBlocking(blocking) }
            override fun allowFamily(family: Int) { rawBuilder.allowFamily(family) }
        }

        private fun deriveIpv4SubnetPrefix(ipv4: String): String {
            return runCatching {
                val bytes = InetAddress.getByName(ipv4).address
                if (bytes.size == 4) {
                    bytes[3] = 0
                    InetAddress.getByAddress(bytes).hostAddress ?: "10.214.0.0"
                } else {
                    "10.214.0.0"
                }
            }.getOrDefault("10.214.0.0")
        }

        private fun deriveIpv6SubnetPrefix(ipv6: String): String {
            return runCatching {
                val bytes = InetAddress.getByName(ipv6).address
                if (bytes.size != 16) return@runCatching "fd7e:7e40::"
                for (i in 8 until 16) {
                    bytes[i] = 0
                }
                formatCanonicalIpv6(bytes)
            }.getOrDefault("fd7e:7e40::")
        }

        private fun formatCanonicalIpv6(bytes: ByteArray): String {
            val words = IntArray(8) { i ->
                ((bytes[i * 2].toInt() and 0xFF) shl 8) or (bytes[i * 2 + 1].toInt() and 0xFF)
            }
            var bestStart = -1
            var bestLen = 0
            var curStart = -1
            var curLen = 0
            for (i in words.indices) {
                if (words[i] == 0) {
                    if (curStart < 0) {
                        curStart = i
                        curLen = 1
                    } else {
                        curLen++
                    }
                    if (curLen > bestLen) {
                        bestStart = curStart
                        bestLen = curLen
                    }
                } else {
                    curStart = -1
                    curLen = 0
                }
            }
            if (bestLen < 2) bestStart = -1

            val sb = StringBuilder()
            var i = 0
            while (i < 8) {
                if (i == bestStart) {
                    sb.append("::")
                    i += bestLen
                    continue
                }
                if (i > 0 && (bestStart < 0 || i != bestStart + bestLen)) {
                    sb.append(':')
                }
                sb.append(Integer.toHexString(words[i]))
                i++
            }
            return sb.toString()
        }
    }

    inner class LocalBinder : Binder() {
        fun getService(): TetherXService = this@TetherXService
    }

    private val localBinder = LocalBinder()
    val stateFlow: StateFlow<ServiceState> get() = Companion.stateFlow

    private lateinit var splitTunnelStore: SplitTunnelStore
    private lateinit var connectivityManager: ConnectivityManager
    private lateinit var notificationManager: NotificationManager
    private var wakeLock: PowerManager.WakeLock? = null
    private var wifiDirectWifiLock: WifiManager.WifiLock? = null
    /** Held exactly while the PC wireless bridge is on (see [bridgeWifiLockModes]). */
    private var bridgeWifiLocks: List<WifiManager.WifiLock> = emptyList()
    /** IPv4 of each Wi-Fi network the phone is joined to as a client; tracked while the bridge is on. */
    private val wifiStationIps = ConcurrentHashMap<Network, String>()
    private val wifiStationCallbackRegistered = AtomicBoolean(false)

    private val physicalNetworks = ConcurrentHashMap<Network, NetworkCapabilities>()
    private val physicalNetwork = AtomicReference<Network?>(null)
    private val physicalNetworkType = AtomicReference("")
    private val radioStats by lazy { RadioStatsCollector(this) }
    private val networkCallbackRegistered = AtomicBoolean(false)
    private val cachedUserAgent = AtomicReference<String?>(null)

    /**
     * Built-in mobile User-Agent from Build fields; never touches WebView. Pure and non-blocking,
     * so it is safe under sessionLock. WebSettings.getDefaultUserAgent() initializes WebView on
     * the main thread (and blocks callers off it): called under sessionLock it deadlocked the
     * service, and Google now calls UA-fetch workarounds unsupported. A proxy needs a plausible
     * mobile UA, not WebView's exact one. Any UA a previous version saved in prefs is ignored.
     */
    private fun resolveDefaultUserAgent(): String {
        cachedUserAgent.get()?.let { return it }
        cachedUserAgent.compareAndSet(null, builtInUserAgent())
        return cachedUserAgent.get() ?: builtInUserAgent()
    }

    private fun builtInUserAgent(): String {
        val ver = Build.VERSION.RELEASE?.takeIf { it.isNotBlank() } ?: "16"
        val model = Build.MODEL?.takeIf { it.isNotBlank() } ?: "Android"
        return "Mozilla/5.0 (Linux; Android $ver; $model) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Mobile Safari/537.36"
    }

    private val sessionLock = Any()
    @Volatile private var currentSession: SessionEngine? = null
    private var currentForwardEngine: ForwardProxyEngine? = null

    // Session resume (docs/session-resume.md), guarded by sessionLock. An engine whose link
    // died with resume negotiated parks here (sockets open) until a new session adopts it.
    private var parkedForward: ForwardProxyEngine? = null
    private var resumeToken: String = ""
    private var resumeWindowMs: Long = DEFAULT_RESUME_WINDOW_MS

    /** App flag (default on); inert unless the daemon also advertises "resume". */
    private fun sessionResumeEnabled(): Boolean =
        getSharedPreferences(SESSION_PREFS, Context.MODE_PRIVATE).getBoolean(PREF_SESSION_RESUME, true)

    /** Parks [engine] if resume allows it; else closes it. Caller holds sessionLock. */
    private fun parkOrCloseLocked(engine: ForwardProxyEngine) {
        if (parkedForward === engine && engine.isParked) {
            engine.park(resumeWindowMs)
            return
        }
        val parked = resumeToken.isNotEmpty() && engine.resumeActive &&
            engine.park(resumeWindowMs) { onParkedExpired(engine) }
        if (parked) {
            parkedForward = engine
        } else {
            if (parkedForward === engine) parkedForward = null
            engine.closeAll()
        }
    }

    private fun onParkedExpired(engine: ForwardProxyEngine) {
        synchronized(sessionLock) {
            if (parkedForward === engine) {
                parkedForward = null
                resumeToken = ""
            }
            if (currentForwardEngine !== engine) engine.closeAll()
        }
    }
    // Guarded by helloLock (writes) and @Volatile (reads) — never by sessionLock, so the main
    // thread never waits for sessionLock, which transport threads hold during slow setup.
    private val helloLock = Any()
    @Volatile private var activeHelloConfig: TxProto.HelloPayload = TxProto.HelloPayload(
        mode = "forward",
        ipv4 = DEFAULT_LAN_IPV4,
        ipv6 = DEFAULT_LAN_IPV6,
        mtu = DEFAULT_MTU,
        dns = listOf(DEFAULT_DNS_IPV4),
    )

    private val vpnLock = Any()
    private var tunPfd: ParcelFileDescriptor? = null
    private var tunReaderThread: Thread? = null
    private var tunWriterThread: Thread? = null
    private val tunOutboundQueue = ArrayBlockingQueue<ByteArray>(TUN_OUT_QUEUE_CAP)
    private val tunRunning = AtomicBoolean(false)

    private var adbListener: AdbTransportListener? = null
    private var wirelessListener: WirelessTransportListener? = null
    private var wifiDirectController: WifiDirectController? = null
    /** Keeps the phone on the laptop's hotspot while the bridge is on (null when not configured). */
    private var hotspotJoiner: HotspotJoiner? = null
    /** Phone IPv4 on the laptop's hotspot from [hotspotJoiner]; wins over other Wi-Fi as bridge host. */
    @Volatile private var hotspotJoinIp = ""
    private var standaloneProxyServer: StandaloneProxyServer? = null
    private val wirelessEnabled = AtomicBoolean(false)
    private val wifiDirectHotspotEnabled = AtomicBoolean(false)
    private val cellularHoldRegistered = AtomicBoolean(false)
    // Read by proxy pool threads (PAC host, setup page credentials).
    @Volatile private var latestWifiDirectInfo = WifiDirectInfo()
    private var lastStandaloneRxBytes: Long = 0L
    private var lastStandaloneTxBytes: Long = 0L
    private var statsTickCount: Long = 0L
    private var aoaHandler: AoaTransportHandler<UsbAccessory>? = null
    private var aoaReceiver: BroadcastReceiver? = null
    private val aoaReceiverRegistered = AtomicBoolean(false)
    private var statsScheduler: ScheduledExecutorService? = null
    private var lastStatsTimeMs: Long = 0L
    private val mainHandler = Handler(Looper.getMainLooper())
    private var lastRxBytes: Long = 0L
    private var lastTxBytes: Long = 0L

    // --- Persistence, pause, watchdog (all fail-safe: errors are logged, never thrown). ---
    private var profileStore: DeviceProfileStore? = null
    private var usageStore: FileUsageHistoryStore? = null
    private val usageLock = Any()
    private val usageTracker = UsageDeltaTracker()
    private var lastPublishedUsage: List<DailyUsage>? = null
    @Volatile private var storedProfiles: Map<String, DeviceProfile> = emptyMap()
    @Volatile private var autoDeviceNames: Map<String, String> = emptyMap()

    // Proxy policy: the proxy reads [hotspotPolicy], which puts the pause override on top of
    // [currentPolicy] (per-device rules + ad blocking).
    /** Loaded lazily from assets on first ad-block lookup (background thread inside HostBlocklist). */
    private val hostBlocklist = HostBlocklist {
        runCatching { applicationContext.assets.open(HostBlocklist.ASSET_PATH) }.getOrNull()
    }
    @Volatile private var adBlockOn: Boolean = false

    /** Per-device block / daily cap / speed limit and ad blocking, read live by the hotspot proxy. */
    @Volatile var currentPolicy: ClientPolicy = ProxyPolicyEngine(
        profiles = { storedProfiles },
        todayBytes = { todayBytes(it) },
        adBlockEnabled = { adBlockOn },
        blocklist = hostBlocklist,
        cycleBytes = { cycleBytes(it) },
    )
    private val hotspotPolicy: ClientPolicy = PausablePolicy(inner = { currentPolicy }, paused = { isHotspotPaused() })

    @Volatile private var manualPaused = false
    @Volatile private var autoPauseReason: String? = null
    /** User resumed while an auto-pause condition held; ignore it until the condition clears. */
    @Volatile private var autoPauseSuppressed = false
    private var autoPauseMonitor: AutoPauseMonitor? = null

    // --- Hotspot allowance. Only GUEST traffic is ever paused (through hotspotPolicy and the
    // accept filter); the USB/ADB session and the service itself are never stopped by it. ---
    /** Set by [AllowanceMonitor] (stats thread) when auto-pause is on and the allowance is used up. */
    @Volatile private var allowanceGuestsPaused = false
    /** Current billing-cycle start (`yyyy-MM-dd`) for per-device cycle caps; blank until known. */
    @Volatile private var allowanceCycleStart = ""
    /** Cellular bytes since the last stats tick, drained by [runAllowanceTick]. */
    private val pendingAllowanceUsbBytes = AtomicLong(0L)
    private val pendingAllowanceGuestBytes = AtomicLong(0L)
    private var allowanceMonitor: AllowanceMonitor? = null
    private var timeChangeReceiver: BroadcastReceiver? = null

    private val proxyLock = Any()
    private var proxyRestartCount = 0

    /** Sole owner of automatic repairs; it can only reach the hotspot proxy and Wi-Fi Direct group. */
    private val selfHeal = SelfHealSupervisor(object : SelfHealSupervisor.Target {
        override fun hotspotEnabled() = wifiDirectHotspotEnabled.get()
        override fun proxyHealthy() = standaloneProxyServer.let { p ->
            p != null && p.isRunning && probeLocalPort(p.boundHttpPort) && probeLocalPort(p.boundSocksPort)
        }
        override fun restartProxy() = restartStandaloneProxy(standaloneProxyServer)
        override fun groupActive() = latestWifiDirectInfo.active
        override fun recreateGroup() {
            mainHandler.post {
                if (wifiDirectHotspotEnabled.get()) {
                    runCatching { ensureWifiDirectGroupStarted() }.onFailure { logW("group re-request failed", it) }
                }
            }
        }
        override fun verifyGroup() {
            mainHandler.post { runCatching { wifiDirectController?.verifyGroup() } }
        }
    })

    private val notificationLock = Any()
    private var lastNotificationContent: NotificationContent? = null
    private var lastNotificationPostMs = 0L

    /** rx+tx bytes [address] moved through the hotspot proxy today (local day). For proxy policy caps. */
    fun todayBytes(address: String): Long = runCatching { usageStore?.dayBytes(address) ?: 0L }.getOrDefault(0L)

    /** rx+tx bytes [address] moved through the hotspot proxy since the billing cycle started. */
    fun cycleBytes(address: String): Long {
        val from = allowanceCycleStart
        if (from.isEmpty()) return 0L
        return runCatching { usageStore?.bytesSince(address, from) ?: 0L }.getOrDefault(0L)
    }

    private fun isHotspotPaused(): Boolean = manualPaused || autoPauseReason != null || allowanceGuestsPaused

    private val prefListener = SharedPreferences.OnSharedPreferenceChangeListener { _, _ ->
        val config = activeHelloConfig
        val connected = currentSession != null
        if (connected && requiresVpn(config.mode) && VpnService.prepare(this) == null) {
            establishOrUpdateVpn(config)
        }
    }

    private val physicalNetworkCallback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            val caps = runCatching { connectivityManager.getNetworkCapabilities(network) }.getOrNull()
            if (caps != null) {
                if (isEligiblePhysicalNetwork(caps)) {
                    physicalNetworks[network] = caps
                } else {
                    physicalNetworks.remove(network)
                }
                reselectPhysicalNetwork()
            }
        }

        override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
            if (isEligiblePhysicalNetwork(networkCapabilities)) {
                physicalNetworks[network] = networkCapabilities
            } else {
                physicalNetworks.remove(network)
            }
            reselectPhysicalNetwork()
        }

        override fun onLost(network: Network) {
            physicalNetworks.remove(network)
            reselectPhysicalNetwork()
        }
    }

    override fun onCreate() {
        super.onCreate()
        activeInstance.set(this)
        splitTunnelStore = SplitTunnelStore(this)
        splitTunnelStore.registerChangeListener(prefListener)
        connectivityManager = getSystemService(ConnectivityManager::class.java)
        notificationManager = getSystemService(NotificationManager::class.java)

        val powerManager = getSystemService(PowerManager::class.java)
        wakeLock = powerManager.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "TetherX::SessionWakeLock").apply {
            setReferenceCounted(false)
        }

        createNotificationChannels()
        initPersistence()
        autoPauseMonitor = AutoPauseMonitor(this) { reason -> onAutoPauseChanged(reason) }
        initAllowance()
        initAoaTransport()
        registerPhysicalNetworkRequest()
        DiagnosticsHub.attachService(this, selfHeal)
        startStatsTicker()
    }

    override fun onBind(intent: Intent?): IBinder? {
        if (intent?.action == SERVICE_INTERFACE) {
            return super.onBind(intent)
        }
        return localBinder
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                // Explicit "Stop sharing": don't resurrect the hotspot on the next app open,
                // process restart or reboot (audit: reopening the app re-broadcast the hotspot).
                markUserStopped(true)
                rememberWifiDirectHotspot(false)
                forgetWirelessBridge(this)
                stopServiceAndSession()
                return START_NOT_STICKY
            }

            ACTION_START_WIRELESS -> {
                markUserStopped(false)
                rememberWirelessBridgeOn()
                ensureRunningForeground()
                startWirelessTransport()
                return START_STICKY
            }

            ACTION_STOP_WIRELESS -> {
                forgetWirelessBridge(this)
                stopWirelessTransport()
                return START_STICKY
            }

            ACTION_START_WIFI_DIRECT -> {
                markUserStopped(false)
                rememberWifiDirectHotspot(true)
                ensureRunningForeground()
                startWifiDirectHotspot()
                return START_STICKY
            }

            ACTION_SET_LAPTOP_HOTSPOT -> {
                LaptopHotspotConfig.save(
                    this,
                    LaptopHotspotConfig(
                        intent.getStringExtra(EXTRA_LAPTOP_SSID).orEmpty(),
                        intent.getStringExtra(EXTRA_LAPTOP_PSK).orEmpty(),
                        intent.getStringExtra(EXTRA_LAPTOP_BSSID).orEmpty(),
                    ),
                )
                if (wirelessEnabled.get()) startHotspotJoiner()
                return START_STICKY
            }

            ACTION_STOP_WIFI_DIRECT -> {
                rememberWifiDirectHotspot(false)
                stopWifiDirectHotspot()
                return START_STICKY
            }

            ACTION_SET_DEVICE_PROFILE -> {
                decodeDeviceProfile(intent.getStringExtra(EXTRA_DEVICE_PROFILE_JSON))?.let { onSetDeviceProfile(it) }
                return START_STICKY
            }

            ACTION_REVOKE_WIRELESS_CLIENT -> {
                intent.getStringExtra(EXTRA_CLIENT_ID)?.takeIf { it.isNotBlank() }?.let { onRevokeWirelessClient(it) }
                return START_STICKY
            }

            ACTION_FORGET_DEVICE -> {
                intent.getStringExtra(EXTRA_ADDRESS)?.takeIf { it.isNotBlank() }?.let { onForgetDevice(it) }
                return START_STICKY
            }

            ACTION_SET_AD_BLOCK -> {
                onSetAdBlock(intent.getBooleanExtra(EXTRA_ENABLED, false))
                return START_STICKY
            }

            ACTION_PAUSE_HOTSPOT -> {
                onPauseHotspot(intent.getBooleanExtra(EXTRA_ENABLED, false))
                return START_STICKY
            }

            ACTION_ALLOWANCE_CHANGED -> {
                runOnStatsThread { allowanceMonitor?.requestEvaluation() }
                return START_STICKY
            }

            ACTION_ALLOWANCE_RESUME -> {
                if (!_stateFlow.value.running) {
                    // Notification tapped after sharing stopped: nothing is paused. Don't let a
                    // PendingIntent bring the service up in the background.
                    runCatching { AllowanceNotifier(this).cancel() }
                    stopSelf(startId)
                    return START_NOT_STICKY
                }
                onAllowanceResume(intent.getBooleanExtra(EXTRA_FOR_CYCLE, false))
                return START_STICKY
            }

            ACTION_SET_MODE -> {
                val mode = normalizeMode(intent.getStringExtra(EXTRA_MODE))
                if (!_stateFlow.value.running) {
                    if (mode != null) {
                        synchronized(helloLock) {
                            activeHelloConfig = activeHelloConfig.copy(mode = mode)
                            }
                        updateState { it.copy(mode = mode) }
                    }
                    stopSelf()
                    return START_NOT_STICKY
                }
                if (mode != null) {
                    applyLocalModeChange(mode)
                }
                return START_STICKY
            }

            ACTION_RELOAD_POLICY -> {
                val cfg = activeHelloConfig
                if (_stateFlow.value.connected && requiresVpn(cfg.mode) && VpnService.prepare(this) == null) {
                    establishOrUpdateVpn(cfg)
                }
                return START_STICKY
            }

            ACTION_VPN_CONSENT_GRANTED -> {
                val cfg = activeHelloConfig
                if (VpnService.prepare(this) == null) {
                    cancelConsentNotification()
                    if (_stateFlow.value.connected && requiresVpn(cfg.mode)) {
                        val established = establishOrUpdateVpn(cfg)
                        val newStatus = if (established) "active" else "error"
                        updateState {
                            it.copy(
                                status = newStatus,
                                vpnConsentRequired = !established,
                                vpnActive = established,
                            )
                        }
                        currentSession?.sendControl(
                            TxProto.ControlPayload(mode = cfg.mode, mtu = cfg.mtu, status = newStatus),
                        )
                        refreshForegroundNotification()
                    } else {
                        updateState { it.copy(vpnConsentRequired = false) }
                    }
                }
                return START_STICKY
            }

            ACTION_ATTACH_AOA -> {
                val requestedMode = normalizeMode(intent.getStringExtra(EXTRA_MODE))
                if (requestedMode != null && !_stateFlow.value.running) {
                    synchronized(helloLock) {
                        activeHelloConfig = activeHelloConfig.copy(mode = requestedMode)
                        }
                    updateState { it.copy(mode = requestedMode) }
                }
                ensureRunningForeground()
                val accessory = IntentCompat.getParcelableExtra(
                    intent,
                    UsbManager.EXTRA_ACCESSORY,
                    UsbAccessory::class.java,
                )
                if (accessory != null) {
                    aoaHandler?.attachAccessory(accessory)
                } else {
                    aoaHandler?.scanAndAttach()
                }
                return START_STICKY
            }

            ACTION_START, null -> {
                if (intent != null) markUserStopped(false)
                val requestedMode = normalizeMode(intent?.getStringExtra(EXTRA_MODE))
                if (requestedMode != null) {
                    synchronized(helloLock) {
                        activeHelloConfig = activeHelloConfig.copy(mode = requestedMode)
                        }
                    updateState { it.copy(mode = requestedMode) }
                }
                ensureRunningForeground()
                aoaHandler?.scanAndAttach()
                return START_STICKY
            }

            else -> {
                ensureRunningForeground()
                return START_STICKY
            }
        }
    }

    // --- Device profiles, ad-block flag, hotspot pause ---

    private fun onSetDeviceProfile(profile: DeviceProfile) {
        if (profile.address.isBlank()) return
        runCatching { profileStore?.save(profile) }.onFailure { logW("save profile failed", it) }
        storedProfiles = storedProfiles + (profile.address to profile)
        publishDeviceProfiles()
    }

    private fun onForgetDevice(address: String) {
        runCatching { profileStore?.remove(address) }.onFailure { logW("forget profile failed", it) }
        storedProfiles = storedProfiles - address
        autoDeviceNames = autoDeviceNames - address
        publishDeviceProfiles()
    }

    private fun onSetAdBlock(enabled: Boolean) {
        runCatching { hotspotPrefs().edit().putBoolean(PREF_AD_BLOCK, enabled).apply() }
            .onFailure { logW("save ad-block failed", it) }
        adBlockOn = enabled
        if (enabled) runCatching { hostBlocklist.loadAsync() }
        updateState { it.copy(adBlockEnabled = enabled) }
    }

    private fun onPauseHotspot(paused: Boolean) {
        if (paused && !wifiDirectHotspotEnabled.get()) return
        manualPaused = paused
        if (!paused && autoPauseReason != null) {
            // Manual resume overrides the current auto-pause until its condition clears.
            autoPauseSuppressed = true
            autoPauseReason = null
        }
        if (!paused && allowanceGuestsPaused) {
            // A plain "Resume" while paused for the allowance lifts it for 1 hour.
            allowanceGuestsPaused = false
            runOnStatsThread { allowanceMonitor?.resume(forCycle = false, nowMs = System.currentTimeMillis()) }
        }
        logI("hotspot ${if (paused) "paused" else "resumed"} by user")
        applyPauseState()
    }

    /** "Resume for 1 hour" / "Resume for this cycle" (allowance notification or app). */
    private fun onAllowanceResume(forCycle: Boolean) {
        logI("allowance pause lifted ${if (forCycle) "for this cycle" else "for 1 hour"}")
        if (allowanceGuestsPaused) {
            allowanceGuestsPaused = false
            applyPauseState()
        }
        runOnStatsThread { allowanceMonitor?.resume(forCycle, System.currentTimeMillis()) }
    }

    /** Called on the stats thread by [AllowanceMonitor] when its pause decision changes. */
    private fun onAllowancePauseChanged(paused: Boolean) {
        if (allowanceGuestsPaused == paused) return
        allowanceGuestsPaused = paused
        logI(if (paused) "allowance reached: guest devices paused" else "allowance pause cleared")
        applyPauseState()
    }

    /** Runs [block] on the stats scheduler thread (never on the caller's). No-op after shutdown. */
    private fun runOnStatsThread(block: () -> Unit) {
        runCatching {
            statsScheduler?.execute {
                try {
                    block()
                } catch (t: Throwable) {
                    logW("allowance task failed", t)
                }
            }
        }
    }

    /**
     * Wires the allowance tracker to the stats scheduler. No disk or framework I/O here: the
     * tracker state loads on the first tick (stats thread), and NetworkStatsManager is queried
     * there at most every 15 min.
     */
    private fun initAllowance() {
        runCatching {
            allowanceMonitor = AllowanceMonitor(
                loadTracker = { AllowanceHub.loadBlocking(applicationContext) },
                planProvider = { AllowanceHub.plan.value },
                official = NetworkStatsUsageSource(this),
                alerts = AllowanceNotifier(this),
                publish = AllowanceHub::publish,
                saveSnapshot = { AllowanceHub.storeOrNull()?.saveSnapshot(it) ?: false },
                onGuestPause = ::onAllowancePauseChanged,
                onCycleStart = { allowanceCycleStart = it },
                log = ::logI,
            )
            AllowanceHub.serviceActive = true
        }.onFailure { logW("allowance tracker unavailable", it) }
        // Time zone / clock changes move cycle boundaries: re-evaluate at once. These are protected
        // system broadcasts, so a non-exported runtime receiver gets them; no new manifest component.
        runCatching {
            val receiver = object : BroadcastReceiver() {
                override fun onReceive(context: Context?, intent: Intent?) {
                    runOnStatsThread { allowanceMonitor?.requestEvaluation() }
                }
            }
            val filter = IntentFilter().apply {
                addAction(Intent.ACTION_TIMEZONE_CHANGED)
                addAction(Intent.ACTION_TIME_CHANGED)
                addAction(Intent.ACTION_DATE_CHANGED)
            }
            ContextCompat.registerReceiver(this, receiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
            timeChangeReceiver = receiver
        }.onFailure { logW("time-change receiver not registered", it) }
    }

    private fun onAutoPauseChanged(reason: String?) {
        if (!wifiDirectHotspotEnabled.get()) return
        if (reason == null) {
            autoPauseSuppressed = false
            if (autoPauseReason == null) return
            autoPauseReason = null
            logI("auto-pause cleared")
        } else {
            if (autoPauseSuppressed || autoPauseReason == reason) return
            autoPauseReason = reason
            logI("auto-pause: $reason")
        }
        applyPauseState()
    }

    private fun applyPauseState() {
        val enabled = wifiDirectHotspotEnabled.get()
        val paused = enabled && isHotspotPaused()
        val reason = if (enabled) autoPauseReason ?: REASON_ALLOWANCE.takeIf { allowanceGuestsPaused } else null
        updateState { it.copy(hotspotPaused = paused, autoPauseReason = reason) }
        refreshForegroundNotification()
    }

    private fun resetPauseState() {
        manualPaused = false
        autoPauseReason = null
        autoPauseSuppressed = false
        autoPauseMonitor?.reset()
    }

    private fun initPersistence() {
        runCatching {
            val ps = JsonDeviceProfileStore(this)
            profileStore = ps
            storedProfiles = ps.load()
        }.onFailure { logW("device profile store unavailable", it) }
        runCatching {
            usageStore = FileUsageHistoryStore(this)
        }.onFailure { logW("usage history store unavailable", it) }
        val adBlock = runCatching { hotspotPrefs().getBoolean(PREF_AD_BLOCK, false) }.getOrDefault(false)
        adBlockOn = adBlock
        val usage = currentUsageHistory()
        lastPublishedUsage = usageStore?.flow?.value
        updateState {
            it.copy(
                deviceProfiles = mergeProfileNames(storedProfiles, autoDeviceNames),
                adBlockEnabled = adBlock,
                usageHistory = usage,
            )
        }
    }

    /** Last [USAGE_HISTORY_DAYS] days, newest last (ServiceState order). */
    private fun currentUsageHistory(): List<DailyUsage> =
        runCatching { usageStore?.days(USAGE_HISTORY_DAYS)?.asReversed()?.toList() }.getOrNull().orEmpty()

    private fun publishDeviceProfiles() {
        val merged = mergeProfileNames(storedProfiles, autoDeviceNames)
        updateState { it.copy(deviceProfiles = merged) }
    }

    /** Called from the Wi-Fi Direct controller callback (only API 35+ reports client IPs). */
    private fun learnWifiDirectNames(ipToName: Map<String, String>) {
        if (ipToName.isEmpty()) return
        val next = autoDeviceNames + ipToName
        if (next == autoDeviceNames) return
        autoDeviceNames = next
        publishDeviceProfiles()
    }

    /** "Stopped" state; persistent fields survive so the UI keeps showing them. */
    private fun idleState(prev: ServiceState) = ServiceState(
        running = false,
        connected = false,
        mode = prev.mode,
        status = "idle",
        deviceProfiles = prev.deviceProfiles,
        adBlockEnabled = prev.adBlockEnabled,
        usageHistory = prev.usageHistory,
    )

    private fun markUserStopped(stopped: Boolean) {
        runCatching { hotspotPrefs().edit().putBoolean(PREF_USER_STOPPED, stopped).apply() }
    }

    private fun logI(msg: String) {
        runCatching { android.util.Log.i(TAG, msg) }
        DiagLog.record('I', TAG, msg)
    }

    private fun logW(msg: String, t: Throwable? = null) {
        runCatching { android.util.Log.w(TAG, msg, t) }
        DiagLog.record('W', TAG, msg, t)
    }

    override fun onRevoke() {
        teardownVpn()
        val cfg = activeHelloConfig
        if (_stateFlow.value.connected && requiresVpn(cfg.mode)) {
            postVpnConsentNotification()
            updateState {
                it.copy(
                    status = "pending_vpn_consent",
                    vpnConsentRequired = true,
                    vpnActive = false,
                )
            }
            currentSession?.sendControl(
                TxProto.ControlPayload(mode = cfg.mode, status = "pending_vpn_consent"),
            )
            refreshForegroundNotification()
        }
        super.onRevoke()
    }

    override fun onDestroy() {
        activeInstance.compareAndSet(this, null)
        DiagnosticsHub.detachService(selfHeal)
        runCatching { usageStore?.flush() }
        runCatching { allowanceMonitor?.flush() }
        // The service is gone: a "guests paused" alert's resume buttons would do nothing (or start
        // a background service), so clear it. Plain threshold alerts stay.
        if (AllowanceHub.status.value?.guestsPaused == true) runCatching { AllowanceNotifier(this).cancel() }
        AllowanceHub.serviceActive = false
        // Nothing is paused once the service is gone; don't leave resume buttons that do nothing.
        AllowanceHub.status.value?.takeIf { it.guestsPaused }?.let { AllowanceHub.publish(it.copy(guestsPaused = false)) }
        runCatching { timeChangeReceiver?.let(::unregisterReceiver) }
        timeChangeReceiver = null
        runCatching { splitTunnelStore.unregisterChangeListener(prefListener) }
        stopStatsTicker()
        stopAdbListener()
        stopWifiDirectHotspot()
        stopWirelessTransport()
        teardownAoaTransport()
        closeActiveSession()
        teardownVpn()
        releaseWakeLock()
        unregisterPhysicalNetworkRequest()
        updateState { idleState(it) }
        super.onDestroy()
    }

    private fun ensureRunningForeground() {
        updateState {
            it.copy(
                running = true,
                status = if (it.connected) it.status else "listening",
            )
        }
        startForegroundWithNotification(buildNotification(NotificationBuilder.content(_stateFlow.value)))
        startAdbListener()
        restoreWifiDirectHotspotIfRemembered()
        restoreWirelessBridgeIfRemembered()
    }

    /**
     * Brings the PC wireless bridge back after a process kill (sticky restart), update or
     * reboot if the user left it on. Only an explicit "turn off" / "Stop sharing" forgets it.
     */
    private fun restoreWirelessBridgeIfRemembered() {
        if (wirelessEnabled.get()) return
        if (!shouldRestoreWirelessBridge(this)) return
        logI("restoring PC wireless bridge")
        startWirelessTransport()
    }

    private fun rememberWirelessBridgeOn() {
        runCatching { hotspotPrefs().edit().putBoolean(PREF_WIRELESS_BRIDGE_ON, true).apply() }
    }

    /** Keeps the Wi-Fi radio out of power save while the PC bridge is on. */
    private fun acquireBridgeWifiLocks() {
        runCatching {
            if (bridgeWifiLocks.isEmpty()) {
                val wifi = applicationContext.getSystemService(WifiManager::class.java) ?: return
                bridgeWifiLocks = bridgeWifiLockModes(Build.VERSION.SDK_INT).mapNotNull { mode ->
                    runCatching {
                        wifi.createWifiLock(mode, "TetherX::Bridge$mode").apply { setReferenceCounted(false) }
                    }.getOrNull()
                }
            }
            bridgeWifiLocks.forEach { lock -> runCatching { if (!lock.isHeld) lock.acquire() } }
        }.onFailure { logW("bridge wifi lock failed", it) }
    }

    private fun releaseBridgeWifiLocks() {
        bridgeWifiLocks.forEach { lock -> runCatching { if (lock.isHeld) lock.release() } }
    }

    /** Releases the CPU wake lock unless a session, the bridge or the hotspot still needs it. */
    private fun releaseWakeLockIfIdle() {
        if (currentSession != null || wirelessEnabled.get() || wifiDirectHotspotEnabled.get()) return
        releaseWakeLock()
    }

    private val wifiStationCallback = object : ConnectivityManager.NetworkCallback() {
        override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
            val ip = stationIpv4(linkProperties)
            val previous = if (ip.isBlank()) wifiStationIps.remove(network) else wifiStationIps.put(network, ip)
            if (previous.orEmpty() != ip) mainHandler.post { onWifiStationChanged() }
        }

        override fun onLost(network: Network) {
            if (wifiStationIps.remove(network) != null) mainHandler.post { onWifiStationChanged() }
        }
    }

    private fun stationIpv4(lp: LinkProperties?): String =
        lp?.linkAddresses.orEmpty()
            .mapNotNull { (it.address as? Inet4Address)?.hostAddress }
            .firstOrNull { WifiDirectController.isUsableStationIpv4(it) }
            .orEmpty()

    /** IPv4 the phone holds as a Wi-Fi client (joined to an AP, e.g. the laptop's hotspot), or "". */
    private fun currentWifiStationIp(): String =
        hotspotJoinIp.ifBlank { wifiStationIps.values.firstOrNull { it.isNotBlank() }.orEmpty() }

    /** Starts (or restarts with new settings) the laptop hotspot joiner; stops it if unconfigured. */
    private fun startHotspotJoiner() {
        val config = LaptopHotspotConfig.load(this)
        if (!config.configured) {
            stopHotspotJoiner()
            return
        }
        val joiner = hotspotJoiner ?: HotspotJoiner(this) { status -> onHotspotJoinStatus(status) }
            .also { hotspotJoiner = it }
        joiner.start(config)
    }

    private fun stopHotspotJoiner() {
        hotspotJoiner?.stop()
        hotspotJoiner = null
        hotspotJoinIp = ""
        runCatching { wirelessListener?.bindTo(null) }
        updateState { it.copy(laptopHotspotStatus = "") }
    }

    /** Main thread. Joined / lost / retrying: bind the listener to the hotspot IP and refresh the host. */
    private fun onHotspotJoinStatus(status: HotspotJoinStatus) {
        if (!wirelessEnabled.get()) return
        val ip = if (status.phase == dev.tetherx.app.transport.HotspotJoinPolicy.Phase.JOINED) status.ip else ""
        if (ip != hotspotJoinIp) {
            hotspotJoinIp = ip
            val addr = ip.takeIf { it.isNotBlank() }?.let { runCatching { java.net.InetAddress.getByName(it) }.getOrNull() }
            runCatching { wirelessListener?.bindTo(addr) }.onFailure { logW("bridge rebind failed", it) }
            logI("laptop hotspot: ${status.phase} ${status.ssid} ip=$ip")
        }
        updateState { it.copy(laptopHotspotStatus = status.label()) }
        if (!maybeDropBridgeOnlyP2pGroup()) refreshWirelessState()
    }

    /** Watches Wi-Fi client networks so the bridge host follows Wi-Fi joins, IP changes and drops. */
    private fun registerWifiStationCallback() {
        if (!wifiStationCallbackRegistered.compareAndSet(false, true)) return
        wifiStationIps.clear() // drop anything a late callback added after the last unregister
        // Seed now: callbacks arrive asynchronously and startWirelessTransport decides right away.
        runCatching {
            @Suppress("DEPRECATION")
            for (net in connectivityManager.allNetworks) {
                val caps = connectivityManager.getNetworkCapabilities(net) ?: continue
                if (!caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) ||
                    !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                ) {
                    continue
                }
                val ip = stationIpv4(connectivityManager.getLinkProperties(net))
                if (ip.isNotBlank()) wifiStationIps[net] = ip
            }
        }
        val request = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
            // A laptop hotspot may have no internet of its own (it gets it through this phone).
            .removeCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .build()
        runCatching {
            connectivityManager.registerNetworkCallback(request, wifiStationCallback)
        }.onFailure {
            wifiStationCallbackRegistered.set(false)
            logW("wifi station callback failed", it)
        }
    }

    private fun unregisterWifiStationCallback() {
        if (wifiStationCallbackRegistered.compareAndSet(true, false)) {
            runCatching { connectivityManager.unregisterNetworkCallback(wifiStationCallback) }
        }
        wifiStationIps.clear()
    }

    /** Main thread. Wi-Fi joined, left or changed address: refresh the bridge host. */
    private fun onWifiStationChanged() {
        if (!wirelessEnabled.get()) return
        if (!maybeDropBridgeOnlyP2pGroup()) refreshWirelessState()
    }

    /** True if it stopped the group (which refreshes the bridge state through the p2p callback). */
    private fun maybeDropBridgeOnlyP2pGroup(): Boolean {
        val p2p = wifiDirectController ?: return false
        val info = latestWifiDirectInfo
        val station = currentWifiStationIp()
        if (!shouldDropBridgeOnlyP2pGroup(
                bridgeOn = wirelessEnabled.get(),
                hotspotOn = wifiDirectHotspotEnabled.get(),
                stationIp = station,
                groupActive = info.active,
                groupClientCount = info.clientCount,
            )
        ) {
            return false
        }
        logI("Wi-Fi joined ($station): stopping idle Wi-Fi Direct group used only by the bridge")
        latestWifiDirectInfo = WifiDirectInfo()
        p2p.stopGroup()
        return true
    }

    /**
     * Brings the Wi-Fi Direct hotspot back after the app restarts (update, crash, reboot)
     * if the user left it on. Only an explicit "turn off" forgets it.
     */
    private fun restoreWifiDirectHotspotIfRemembered() {
        if (wifiDirectHotspotEnabled.get()) return
        if (!shouldRestoreHotspot(this)) return
        startWifiDirectHotspot()
    }

    private fun hotspotPrefs() = getSharedPreferences(HOTSPOT_PREFS, MODE_PRIVATE)

    private fun rememberWifiDirectHotspot(on: Boolean) {
        runCatching { hotspotPrefs().edit().putBoolean(PREF_WIFI_DIRECT_ON, on).apply() }
    }

    /** Keeps the Wi-Fi radio out of power save while devices use the hotspot with the screen off. */
    @Suppress("DEPRECATION")
    private fun acquireWifiDirectWifiLock() {
        runCatching {
            val lock = wifiDirectWifiLock ?: applicationContext.getSystemService(WifiManager::class.java)
                ?.createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "TetherX::WifiDirect")
                ?.apply { setReferenceCounted(false) }
                ?.also { wifiDirectWifiLock = it }
            if (lock != null && !lock.isHeld) lock.acquire()
        }
    }

    private fun releaseWifiDirectWifiLock() {
        runCatching { wifiDirectWifiLock?.takeIf { it.isHeld }?.release() }
    }

    private fun stopServiceAndSession() {
        stopAdbListener()
        stopWifiDirectHotspot()
        stopWirelessTransport()
        aoaHandler?.close()
        closeActiveSession()
        teardownVpn()
        cancelConsentNotification()
        releaseWakeLock()
        updateState { idleState(it) }
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun startAdbListener() {
        if (adbListener?.isRunning == true) return
        val listener = AdbTransportListener { input, output ->
            attachTransport("adb", input, output)
        }
        runCatching {
            listener.start()
            adbListener = listener
        }.onFailure { err ->
            updateState { it.copy(lastError = err.message ?: "ADB listener failed") }
        }
    }

    private fun stopAdbListener() {
        adbListener?.stop()
        adbListener = null
    }

    private fun wirelessDeviceId(): String {
        val raw = runCatching {
            android.provider.Settings.Secure.getString(
                contentResolver,
                android.provider.Settings.Secure.ANDROID_ID,
            )
        }.getOrNull().orEmpty().trim()
        if (raw.isNotEmpty()) {
            return "tx-" + raw.take(12)
        }
        return (Build.MODEL ?: "android").replace(Regex("[^A-Za-z0-9_-]"), "-")
    }

    private fun startWirelessTransport() {
        if (!wirelessEnabled.compareAndSet(false, true)) {
            // Already on: the user asked again (e.g. "Show new pairing code"): fresh 5-min window.
            wirelessListener?.openPairingWindow()
            refreshWirelessState()
            return
        }
        requestCellularNetworkHold()
        reselectPhysicalNetwork()

        val listener = wirelessListener ?: WirelessTransportListener.forAndroid(
            context = this,
            deviceIdProvider = { wirelessDeviceId() },
            deviceNameProvider = { Build.MODEL?.takeIf { it.isNotBlank() } ?: "Android" },
            onPaired = { refreshWirelessState() },
            onPairingStateChanged = { refreshWirelessState() },
            onNewClientPaired = { clientId -> notifyNewWirelessClient(clientId) },
        ) { input, output ->
            attachTransport("wifi", input, output)
        }.also { wirelessListener = it }

        runCatching {
            listener.start()
        }.onFailure { err ->
            wirelessEnabled.set(false)
            releaseCellularNetworkHoldIfUnused()
            updateState {
                it.copy(
                    wirelessEnabled = false,
                    wirelessError = err.message ?: "Unable to start wireless TLS listener",
                )
            }
            return
        }
        // Weak-link hardening: keep the Wi-Fi radio out of power save and the CPU awake so the
        // listener answers the laptop's reconnects at once. Both are dropped when the bridge stops.
        acquireWakeLock()
        acquireBridgeWifiLocks()
        registerWifiStationCallback()
        startHotspotJoiner()

        val endpoint = WifiDirectController.detectBestWirelessEndpoint(currentWifiStationIp())
        // With a laptop hotspot configured the joiner brings Wi-Fi up; a Wi-Fi Direct group
        // would only win the host (192.168.49.x) and time-share the radio.
        if (endpoint.kind != "hotspot" && endpoint.kind != "wifi" && hotspotJoiner == null) {
            ensureWifiDirectGroupStarted()
        }
        refreshWirelessState()
    }

    private fun stopWirelessTransport() {
        val wasEnabled = wirelessEnabled.getAndSet(false)
        if (!wifiDirectHotspotEnabled.get()) {
            wifiDirectController?.stopGroup()
            latestWifiDirectInfo = WifiDirectInfo()
        }
        wirelessListener?.stop()
        wirelessListener = null
        stopHotspotJoiner() // after the listener is gone: no pointless wildcard rebind
        unregisterWifiStationCallback()
        releaseBridgeWifiLocks()
        releaseCellularNetworkHoldIfUnused()
        if (wasEnabled) {
            reselectPhysicalNetwork()
        }
        synchronized(sessionLock) {
            if (currentSession?.transportName == "wifi") {
                currentSession?.close()
                currentForwardEngine?.closeAll()
            }
        }
        // A closing Wi-Fi session releases it in onClosed; an ADB/AOA session or the hotspot keeps it.
        releaseWakeLockIfIdle()
        updateState {
            it.copy(
                wirelessEnabled = false,
                wirelessPort = 0,
                wirelessSsid = "",
                wirelessPassphrase = "",
                wirelessHost = "",
                wirelessPairCode = "",
                wirelessPairStatus = "",
                wirelessLinkType = "",
                wirelessPairingUri = "",
                wirelessError = null,
            )
        }
    }

    private fun ensureWifiDirectGroupStarted() {
        val p2p = wifiDirectController ?: WifiDirectController(this) { info ->
            latestWifiDirectInfo = info
            if (wirelessEnabled.get() && !maybeDropBridgeOnlyP2pGroup()) refreshWirelessState()
            if (wifiDirectHotspotEnabled.get()) refreshWifiDirectHotspotState()
            runCatching { learnWifiDirectNames(info.clientIpNames) }.onFailure { logW("name mapping failed", it) }
        }.also { wifiDirectController = it }
        p2p.startGroup()
    }

    private fun buildStandaloneProxy(): StandaloneProxyServer = StandaloneProxyServer(
        outboundNetworkProvider = { physicalNetwork.get()?.let(::AndroidOutboundNetwork) },
        pacHostProvider = {
            latestWifiDirectInfo.ownerIp.ifBlank {
                WifiDirectController.firstP2pIpv4().ifBlank { WifiDirectController.DEFAULT_OWNER_IP }
            }
        },
        mobileUserAgentProvider = { resolveDefaultUserAgent() },
        // Pause: refuse new hotspot connections at accept time (loopback stays allowed for the
        // watchdog probe). The policy below enforces the same once the proxy consults it.
        clientFilter = { addr ->
            StandaloneProxyServer.isAllowedClientAddress(addr) &&
                (addr.isLoopbackAddress || !isHotspotPaused())
        },
        policyProvider = { hotspotPolicy },
        // Guests can't reach the phone itself, other guests or private LANs. Escape hatch (code
        // only): DestinationGuard(allowLocalNetworkDestinations = true); enabled = false turns it off.
        destinationGuard = DestinationGuard(),
        wifiCredentialsProvider = {
            latestWifiDirectInfo.takeIf { it.ssid.isNotBlank() }?.let { WifiCredentials(it.ssid, it.passphrase) }
        },
        apkFileProvider = ::shareableApkFile,
    )

    /**
     * This app's APK for the setup page's `/tetherx.apk`. Null for split installs (from an
     * app bundle): base.apk alone wouldn't install on the other device.
     */
    private fun shareableApkFile(): File? {
        val info = applicationInfo ?: return null
        if (!info.splitSourceDirs.isNullOrEmpty()) return null
        return info.sourceDir?.let(::File)
    }

    private fun startWifiDirectHotspot() {
        if (!wifiDirectHotspotEnabled.compareAndSet(false, true)) {
            wifiDirectController?.requestGroupSnapshot()
            refreshWifiDirectHotspotState()
            return
        }
        acquireWakeLock()
        acquireWifiDirectWifiLock()
        requestCellularNetworkHold()
        reselectPhysicalNetwork()
        ensureWifiDirectGroupStarted()

        resetPauseState()
        selfHeal.reset()
        synchronized(usageLock) { usageTracker.reset() }

        val proxy = standaloneProxyServer ?: buildStandaloneProxy().also { standaloneProxyServer = it }

        runCatching {
            proxy.start()
        }.onFailure { err ->
            wifiDirectHotspotEnabled.set(false)
            releaseWifiDirectWifiLock()
            if (!wirelessEnabled.get()) {
                wifiDirectController?.stopGroup()
                latestWifiDirectInfo = WifiDirectInfo()
            }
            releaseCellularNetworkHoldIfUnused()
            reselectPhysicalNetwork()
            updateState {
                it.copy(
                    wifiDirectHotspotEnabled = false,
                    wifiDirectActive = false,
                    wifiDirectError = err.message ?: "Unable to start on-phone proxy server",
                )
            }
            return
        }

        lastStandaloneRxBytes = 0L
        lastStandaloneTxBytes = 0L
        refreshWifiDirectHotspotState()
        // Guests stay paused across a hotspot restart if the allowance is still used up.
        if (allowanceGuestsPaused) applyPauseState()
        refreshForegroundNotification()
    }

    private fun stopWifiDirectHotspot() {
        val wasEnabled = wifiDirectHotspotEnabled.getAndSet(false)
        releaseWifiDirectWifiLock()
        // Account the last partial tick before the proxy (and its counters) goes away.
        standaloneProxyServer?.let { recordHotspotUsage(it, System.currentTimeMillis()) }
        runCatching { usageStore?.flush() }
        synchronized(usageLock) { usageTracker.reset() }
        resetPauseState()
        synchronized(proxyLock) {
            standaloneProxyServer?.stop()
            standaloneProxyServer = null
        }
        lastStandaloneRxBytes = 0L
        lastStandaloneTxBytes = 0L
        if (!wirelessEnabled.get()) {
            wifiDirectController?.stopGroup()
            latestWifiDirectInfo = WifiDirectInfo()
        }
        releaseCellularNetworkHoldIfUnused()
        if (wasEnabled) {
            reselectPhysicalNetwork()
        }
        releaseWakeLockIfIdle()
        updateState {
            it.copy(
                wifiDirectHotspotEnabled = false,
                wifiDirectActive = false,
                wifiDirectSsid = "",
                wifiDirectPassphrase = "",
                wifiDirectHost = "",
                wifiDirectPacUrl = "",
                wifiDirectClientCount = 0,
                wifiDirectActiveConnections = 0,
                wifiDirectDevices = emptyList(),
                wifiDirectClientNames = emptyList(),
                wifiDirectError = null,
                hotspotPaused = false,
                autoPauseReason = null,
                usageHistory = currentUsageHistory(),
                rxBytes = if (currentSession == null) 0L else it.rxBytes,
                txBytes = if (currentSession == null) 0L else it.txBytes,
                rxMbps = if (currentSession == null) 0.0 else it.rxMbps,
                txMbps = if (currentSession == null) 0.0 else it.txMbps,
            )
        }
        refreshForegroundNotification()
    }

    private fun refreshWifiDirectHotspotState() {
        if (!wifiDirectHotspotEnabled.get()) return
        val info = latestWifiDirectInfo
        val proxy = standaloneProxyServer
        val p2pIp = WifiDirectController.firstP2pIpv4()
        val host = when {
            p2pIp.isNotBlank() -> p2pIp
            info.ownerIp.isNotBlank() -> info.ownerIp
            info.active -> WifiDirectController.DEFAULT_OWNER_IP
            else -> ""
        }
        val httpPort = proxy?.boundHttpPort ?: StandaloneProxyServer.DEFAULT_HTTP_PORT
        val socksPort = proxy?.boundSocksPort ?: StandaloneProxyServer.DEFAULT_SOCKS_PORT
        val st: StandaloneProxyStats = proxy?.stats() ?: StandaloneProxyStats()
        val pacUrl = if (host.isNotBlank()) "http://$host:$httpPort/proxy.pac" else ""
        val active = info.active && info.ssid.isNotBlank() && (proxy?.isRunning == true)

        updateState {
            it.copy(
                wifiDirectHotspotEnabled = true,
                wifiDirectActive = active,
                wifiDirectSsid = info.ssid,
                wifiDirectPassphrase = info.passphrase,
                wifiDirectHost = host,
                wifiDirectHttpProxyPort = httpPort,
                wifiDirectSocksPort = socksPort,
                wifiDirectPacUrl = pacUrl,
                wifiDirectClientCount = info.clientCount,
                wifiDirectActiveConnections = st.activeConnections,
                wifiDirectDevices = proxy?.clientStats().orEmpty(),
                adBlockedCount = proxy?.blockedHostCount ?: it.adBlockedCount,
                wifiDirectClientNames = info.clients,
                wifiDirectError = info.error,
            )
        }
    }

    private fun refreshWirelessState() {
        val enabled = wirelessEnabled.get()
        if (!enabled) return
        val listener = wirelessListener
        val info = latestWifiDirectInfo
        val detected = WifiDirectController.detectBestWirelessEndpoint(currentWifiStationIp())
        val host = when {
            detected.ip.isNotBlank() -> detected.ip
            info.active && info.ownerIp.isNotBlank() -> info.ownerIp
            else -> ""
        }
        val linkType = when {
            detected.kind.isNotBlank() -> detected.kind
            info.active -> "wifi_direct"
            else -> ""
        }
        val pairCode = listener?.currentPairToken().orEmpty()
        val deviceModel = Build.MODEL?.takeIf { it.isNotBlank() } ?: "Android"
        val uri = if (listener != null && listener.isRunning && host.isNotBlank()) {
            listener.buildPairingUri(
                deviceId = wirelessDeviceId(),
                host = host,
                deviceName = deviceModel,
                ssid = info.ssid,
                psk = info.passphrase,
            )
        } else {
            ""
        }
        updateState {
            it.copy(
                wirelessEnabled = true,
                wirelessPort = listener?.boundPort ?: WirelessTransportListener.DEFAULT_PORT,
                wirelessSsid = info.ssid,
                wirelessPassphrase = info.passphrase,
                wirelessHost = host,
                wirelessPairCode = pairCode,
                wirelessPairStatus = listener?.pairingStatus().orEmpty(),
                wirelessLinkType = linkType,
                wirelessPairingUri = uri,
                wirelessError = if (host.isNotBlank()) null else info.error,
            )
        }
    }

    private val cellularHoldCallback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            val caps = runCatching { connectivityManager.getNetworkCapabilities(network) }.getOrNull()
            if (caps != null && isEligiblePhysicalNetwork(caps)) {
                physicalNetworks[network] = caps
                reselectPhysicalNetwork()
            }
        }
    }

    private fun requestCellularNetworkHold() {
        if (!cellularHoldRegistered.compareAndSet(false, true)) return
        val req = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_CELLULAR)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            .build()
        runCatching {
            connectivityManager.requestNetwork(req, cellularHoldCallback)
        }.onFailure {
            cellularHoldRegistered.set(false)
        }
    }

    private fun releaseCellularNetworkHoldIfUnused() {
        if (wirelessEnabled.get() || wifiDirectHotspotEnabled.get()) return
        if (!cellularHoldRegistered.compareAndSet(true, false)) return
        runCatching { connectivityManager.unregisterNetworkCallback(cellularHoldCallback) }
    }

    private fun initAoaTransport() {
        val usbManager = runCatching { getSystemService(UsbManager::class.java) }.getOrNull() ?: return
        val handler = AoaTransportHandler.forAndroid(
            context = this,
            usbManager = usbManager,
            onTransportAttached = { input, output ->
                attachTransport("aoa", input, output)
            },
            onAccessoryError = { message ->
                updateState { it.copy(lastError = message) }
            },
        )
        val receiver = AoaTransportHandler.createBroadcastReceiver(handler)
        aoaHandler = handler
        aoaReceiver = receiver
        if (aoaReceiverRegistered.compareAndSet(false, true)) {
            runCatching {
                ContextCompat.registerReceiver(
                    this,
                    receiver,
                    AoaTransportHandler.broadcastIntentFilter(),
                    ContextCompat.RECEIVER_NOT_EXPORTED,
                )
            }.onFailure {
                aoaReceiverRegistered.set(false)
            }
        }
    }

    private fun teardownAoaTransport() {
        if (aoaReceiverRegistered.compareAndSet(true, false)) {
            runCatching { aoaReceiver?.let(::unregisterReceiver) }
        }
        aoaReceiver = null
        aoaHandler?.close()
        aoaHandler = null
    }

    /**
     * Attaches an incoming transport stream pair (ADB or USB AOA) as the active TX v1 session.
     */
    fun attachTransport(transportName: String, input: InputStream, output: OutputStream) {
        ensureRunningForeground()

        lateinit var newSession: SessionEngine
        lateinit var newForward: ForwardProxyEngine

        synchronized(sessionLock) {
            // Park before closing the old session so its streams survive a transport switch.
            currentForwardEngine?.let { parkOrCloseLocked(it) }
            currentSession?.close()
            teardownVpn()
            val resumeOn = sessionResumeEnabled()
            val adopted = parkedForward?.takeIf { resumeOn && !it.isClosed && it.isParked }
            if (adopted == null) {
                parkedForward?.closeAll()
                parkedForward = null
                resumeToken = ""
            }
            parkedForward = null

            val desiredMode = _stateFlow.value.mode.ifBlank { "forward" }
            val sessionHolder = AtomicReference<SessionEngine?>()

            // ForwardProxyEngine writes through the SessionEngine created right below.
            val lazySink = object : dev.tetherx.app.net.FrameSink {
                private fun sink(): SessionEngineFrameSink? =
                    sessionHolder.get()?.let(::SessionEngineFrameSink)

                override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean =
                    sink()?.sendTcpOpenAck(streamId, statusCode, initialWindow) ?: false

                override fun sendTcpData(streamId: Int, data: ByteArray): Boolean =
                    sink()?.sendTcpData(streamId, data) ?: false

                override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean =
                    sink()?.sendTcpWindow(streamId, creditDelta) ?: false

                override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean =
                    sink()?.sendTcpClose(streamId, closeFlags) ?: false

                override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean =
                    sink()?.sendUdpDatagram(flowId, payload) ?: false

                override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean =
                    sink()?.sendIcmpReply(seqId, payload) ?: false

                override fun sendCtrlFrame(frame: TxFrame): Boolean =
                    sink()?.sendCtrlFrame(frame) ?: false
            }

            newForward = adopted?.also { it.adopt(lazySink) } ?: ForwardProxyEngine(
                outboundNetworkProvider = { currentPhysicalNetwork()?.let(::AndroidOutboundNetwork) },
                frameSink = lazySink,
            )
            val helloToken = if (adopted != null) resumeToken else ""
            val baseCaps = listOf("forward", "reverse", "lan", "ipv6")

            val deviceModel = Build.MODEL?.takeIf { it.isNotBlank() } ?: "Android"
            newSession = SessionEngine(
                transportName = transportName,
                input = input,
                output = output,
                listener = createSessionListener(transportName, newForward, sessionHolder, resumeOn, helloToken),
                // Resume binds its token to a stable id; the adb serial differs from Wi-Fi's.
                deviceId = if (transportName == "wifi" || resumeOn) wirelessDeviceId() else "",
                capabilities = if (resumeOn) baseCaps + ResumeProto.CAP_RESUME else baseCaps,
                resumeToken = helloToken,
                resumeWindowMs = if (resumeOn) DEFAULT_RESUME_WINDOW_MS.toInt() else 0,
                deviceName = deviceModel,
                initialMode = desiredMode,
                userAgent = resolveDefaultUserAgent(),
                sendInitialHello = true,
                keepaliveIntervalMs = SessionEngine.timeoutsFor(transportName).first,
                deadTimeoutMs = SessionEngine.timeoutsFor(transportName).second,
            )
            sessionHolder.set(newSession)

            currentForwardEngine = newForward
            currentSession = newSession
            lastRxBytes = 0L
            lastTxBytes = 0L
            lastStatsTimeMs = System.currentTimeMillis()
        }

        acquireWakeLock()
        updateState {
            it.copy(
                running = true,
                connected = false,
                transport = transportName,
                status = "handshaking",
                lastError = null,
            )
        }
        refreshForegroundNotification()
        newSession.start()
    }

    private fun createSessionListener(
        transportName: String,
        forwardEngine: ForwardProxyEngine,
        sessionHolder: AtomicReference<SessionEngine?>,
        resumeOn: Boolean = false,
        helloToken: String = "",
    ): SessionListener = object : SessionListener {

        override fun onHello(payload: TxProto.HelloPayload): TxProto.HelloPayload {
            val requestedMode = payload.mode.ifBlank { _stateFlow.value.mode.ifBlank { "forward" } }.lowercase()
            val normalized = payload.copy(
                mode = requestedMode,
                ipv4 = payload.ipv4.ifBlank { DEFAULT_LAN_IPV4 },
                mtu = if (payload.mtu in 576..65535) payload.mtu else DEFAULT_MTU,
                dns = if (payload.dns.isNotEmpty()) payload.dns else listOf(DEFAULT_DNS_IPV4),
            )
            synchronized(helloLock) {
                activeHelloConfig = normalized
            }

            val vpnPrepared = VpnService.prepare(this@TetherXService) == null
            val status = resolveHandshakeStatus(requestedMode, vpnPrepared)
            val vpnReady = if (requiresVpn(requestedMode) && vpnPrepared) {
                establishOrUpdateVpn(normalized)
            } else {
                teardownVpn()
                false
            }

            if (status == "pending_vpn_consent") {
                postVpnConsentNotification()
            } else {
                cancelConsentNotification()
            }

            updateState {
                it.copy(
                    running = true,
                    connected = true,
                    transport = transportName,
                    mode = requestedMode,
                    status = if (status == "pending_vpn_consent") "pending_vpn_consent" else "active",
                    deviceId = normalized.deviceId,
                    deviceName = normalized.deviceName.ifBlank { Build.MODEL ?: "Android" },
                    virtualIpv4 = normalized.ipv4,
                    virtualIpv6 = normalized.ipv6,
                    mtu = normalized.mtu,
                    dnsServers = normalized.dns,
                    vpnConsentRequired = status == "pending_vpn_consent",
                    vpnActive = vpnReady,
                    lastError = null,
                )
            }
            refreshForegroundNotification()

            return TxProto.HelloPayload(
                version = TxProto.VERSION.toInt(),
                deviceId = normalized.deviceId,
                deviceName = Build.MODEL?.takeIf { it.isNotBlank() } ?: "Android",
                capabilities = listOf("forward", "reverse", "lan", "ipv6"),
                mode = requestedMode,
                ipv4 = normalized.ipv4,
                ipv6 = normalized.ipv6,
                mtu = normalized.mtu,
                dns = normalized.dns,
                status = status,
                userAgent = resolveDefaultUserAgent(),
            )
        }

        override fun onHelloAck(payload: TxProto.HelloPayload) {
            val negotiated = resumeOn && ResumeProto.CAP_RESUME in payload.capabilities &&
                RESUME_TOKEN_RE.matches(payload.resumeToken)
            val resumed = negotiated && payload.resumed && helloToken.isNotEmpty() && payload.resumeToken == helloToken
            synchronized(sessionLock) {
                if (currentSession === sessionHolder.get()) {
                    resumeToken = if (negotiated) payload.resumeToken else ""
                    resumeWindowMs = if (negotiated && payload.resumeWindowMs > 0) {
                        minOf(payload.resumeWindowMs.toLong(), DEFAULT_RESUME_WINDOW_MS)
                    } else {
                        DEFAULT_RESUME_WINDOW_MS
                    }
                }
            }
            // Before any stream frame of this session (same reader thread).
            forwardEngine.onHandshake(negotiated, resumed)
            updateState {
                it.copy(
                    connected = true,
                    transport = transportName,
                    status = if (it.vpnConsentRequired) "pending_vpn_consent" else "active",
                )
            }
            refreshForegroundNotification()
        }

        override fun onIpPacket(packet: ByteArray) {
            if (packet.isEmpty() || !tunRunning.get()) return
            if (!tunOutboundQueue.offer(packet)) {
                // Drop oldest packet if Android TUN consumer is backpressured so readLoop never blocks.
                tunOutboundQueue.poll()
                tunOutboundQueue.offer(packet)
            }
        }

        override fun onTcpOpen(streamId: Int, payload: TxProto.TcpOpenPayload) {
            if (!allowsForward(_stateFlow.value.mode)) {
                sessionHolder.get()?.sendTcpOpenAck(streamId, ForwardProxyEngine.STATUS_ERROR, 0L)
                return
            }
            forwardEngine.handleTcpOpen(streamId, payload)
        }

        override fun onTcpData(streamId: Int, data: ByteArray) {
            forwardEngine.handleTcpData(streamId, data)
        }

        override fun onTcpWindow(streamId: Int, creditDelta: Long) {
            forwardEngine.handleTcpWindow(streamId, creditDelta)
        }

        override fun onTcpClose(streamId: Int, closeFlags: Byte) {
            forwardEngine.handleTcpClose(streamId, closeFlags)
        }

        override fun onTcpAck(streamId: Int, rxTotal: Long) {
            forwardEngine.handleTcpAck(streamId, rxTotal)
        }

        override fun onResume(entries: List<ResumeProto.StreamState>, final: Boolean) {
            forwardEngine.handleResume(entries, final)
        }

        override fun onUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload) {
            if (!allowsForward(_stateFlow.value.mode)) return
            forwardEngine.handleUdpDatagram(flowId, payload)
        }

        override fun onIcmpEcho(seqId: Int, payload: TxProto.IcmpPayload) {
            if (!allowsForward(_stateFlow.value.mode)) return
            forwardEngine.handleIcmpEcho(seqId, payload)
        }

        override fun onControl(payload: TxProto.ControlPayload) {
            val nextMode = resolveControlMode(payload)
            val updated = synchronized(helloLock) {
                activeHelloConfig = activeHelloConfig.copy(
                    mode = nextMode,
                    mtu = if (payload.mtu in 576..65535) payload.mtu else activeHelloConfig.mtu,
                    dns = if (payload.dnsServers.isNotEmpty()) payload.dnsServers else activeHelloConfig.dns,
                )
                activeHelloConfig
            }

            val vpnPrepared = VpnService.prepare(this@TetherXService) == null
            val needVpn = requiresVpn(updated.mode)
            val status: String
            val vpnReady: Boolean
            if (needVpn && !vpnPrepared) {
                teardownVpn()
                postVpnConsentNotification()
                status = "pending_vpn_consent"
                vpnReady = false
            } else if (needVpn) {
                cancelConsentNotification()
                vpnReady = establishOrUpdateVpn(updated)
                status = if (vpnReady) "applied" else "error"
            } else {
                cancelConsentNotification()
                teardownVpn()
                vpnReady = false
                status = "applied"
            }

            updateState {
                it.copy(
                    mode = updated.mode,
                    mtu = updated.mtu,
                    dnsServers = updated.dns,
                    status = if (status == "pending_vpn_consent") "pending_vpn_consent" else "active",
                    vpnConsentRequired = status == "pending_vpn_consent",
                    vpnActive = vpnReady,
                )
            }
            sessionHolder.get()?.sendControl(
                TxProto.ControlPayload(
                    mode = updated.mode,
                    mtu = updated.mtu,
                    status = status,
                ),
            )
            refreshForegroundNotification()
        }

        override fun onRttUpdated(rttMs: Double) {
            updateState { it.copy(rttMs = rttMs) }
        }

        override fun onClosed(error: Throwable?) {
            val shouldCleanup = synchronized(sessionLock) {
                // Link loss (error) may park; an explicit close (null) never does, unless the
                // engine was already parked by attachTransport for a transport switch.
                if (forwardEngine.isParked && parkedForward === forwardEngine) {
                    Unit
                } else if (error != null && currentSession === sessionHolder.get()) {
                    parkOrCloseLocked(forwardEngine)
                } else {
                    forwardEngine.closeAll()
                }
                if (currentSession === sessionHolder.get()) {
                    currentSession = null
                    currentForwardEngine = null
                    true
                } else {
                    false
                }
            }
            if (shouldCleanup) {
                teardownVpn()
                // The bridge / hotspot hold it while on, so the next reconnect is accepted promptly.
                releaseWakeLockIfIdle()
                updateState {
                    it.copy(
                        connected = false,
                        transport = "none",
                        status = if (it.running) "listening" else "idle",
                        vpnActive = false,
                        rxMbps = 0.0,
                        txMbps = 0.0,
                        lastError = error?.message,
                    )
                }
                refreshForegroundNotification()
            }
        }
    }

    private fun resolveControlMode(payload: TxProto.ControlPayload): String {
        if (payload.mode.isNotBlank()) return payload.mode.lowercase()
        val fwd = payload.enableForward
        val rev = payload.enableReverse
        if (fwd == null && rev == null) return _stateFlow.value.mode.ifBlank { "forward" }
        val f = fwd ?: allowsForward(_stateFlow.value.mode)
        val r = rev ?: (_stateFlow.value.mode in setOf("both", "reverse"))
        return when {
            f && r -> "both"
            f -> "forward"
            r -> "reverse"
            else -> "lan"
        }
    }

    private fun applyLocalModeChange(mode: String) {
        val sess: SessionEngine?
        val updated: TxProto.HelloPayload
        synchronized(sessionLock) {
            sess = currentSession
            updated = synchronized(helloLock) {
                activeHelloConfig = activeHelloConfig.copy(mode = mode)
                activeHelloConfig
            }
        }

        if (sess == null) {
            updateState { it.copy(mode = mode) }
            refreshForegroundNotification()
            return
        }

        val vpnPrepared = VpnService.prepare(this) == null
        val needVpn = requiresVpn(mode)
        val status: String
        val vpnReady: Boolean
        if (needVpn && !vpnPrepared) {
            teardownVpn()
            postVpnConsentNotification()
            status = "pending_vpn_consent"
            vpnReady = false
        } else if (needVpn) {
            cancelConsentNotification()
            vpnReady = establishOrUpdateVpn(updated)
            status = if (vpnReady) "active" else "error"
        } else {
            cancelConsentNotification()
            teardownVpn()
            vpnReady = false
            status = "active"
        }

        updateState {
            it.copy(
                mode = mode,
                status = if (status == "pending_vpn_consent") "pending_vpn_consent" else "active",
                vpnConsentRequired = status == "pending_vpn_consent",
                vpnActive = vpnReady,
            )
        }
        sess.sendControl(
            TxProto.ControlPayload(
                mode = mode,
                enableForward = allowsForward(mode),
                enableReverse = mode == "both" || mode == "reverse",
                status = status,
            ),
        )
        refreshForegroundNotification()
    }

    private fun establishOrUpdateVpn(config: TxProto.HelloPayload): Boolean {
        if (VpnService.prepare(this) != null) {
            return false
        }
        val policy = splitTunnelStore.loadPolicy()
        synchronized(vpnLock) {
            stopTunPumpsLocked()
            val adapter = AndroidVpnBuilder(Builder())
            configureVpnBuilder(adapter, config, policy)
            val pfd = runCatching { adapter.establish() }.getOrNull() ?: return false
            tunPfd = pfd
            physicalNetwork.get()?.let { net ->
                runCatching { setUnderlyingNetworks(arrayOf(net)) }
            }
            startTunPumpsLocked(pfd, config.mtu)
            return true
        }
    }

    private fun teardownVpn() {
        synchronized(vpnLock) {
            stopTunPumpsLocked()
        }
    }

    private fun startTunPumpsLocked(pfd: ParcelFileDescriptor, mtu: Int) {
        tunOutboundQueue.clear()
        tunRunning.set(true)
        val fd = pfd.fileDescriptor
        val readBufSize = max(mtu + 128, 4096)

        tunReaderThread = Thread({
            val inp = FileInputStream(fd)
            val buf = ByteArray(readBufSize)
            try {
                while (tunRunning.get()) {
                    val n = inp.read(buf)
                    if (n < 0) break
                    if (n == 0) continue
                    val pkt = buf.copyOf(n)
                    currentSession?.sendIpPacket(pkt)
                }
            } catch (_: Throwable) {
                // TUN fd closed during teardown.
            }
        }, "tx-tun-reader").apply {
            isDaemon = true
            start()
        }

        tunWriterThread = Thread({
            val out = FileOutputStream(fd)
            try {
                while (tunRunning.get()) {
                    val pkt = tunOutboundQueue.take()
                    if (!tunRunning.get()) break
                    if (pkt.isNotEmpty()) {
                        out.write(pkt)
                    }
                }
            } catch (_: InterruptedException) {
                // Shutdown.
            } catch (_: Throwable) {
                // TUN fd closed during teardown.
            }
        }, "tx-tun-writer").apply {
            isDaemon = true
            start()
        }
    }

    private fun stopTunPumpsLocked() {
        tunRunning.set(false)
        tunOutboundQueue.clear()
        runCatching { tunPfd?.close() }
        tunPfd = null
        tunReaderThread?.interrupt()
        tunWriterThread?.interrupt()
        tunReaderThread = null
        tunWriterThread = null
    }

    private fun closeActiveSession() {
        val sess: SessionEngine?
        val fwd: ForwardProxyEngine?
        synchronized(sessionLock) {
            sess = currentSession
            fwd = currentForwardEngine
            currentSession = null
            currentForwardEngine = null
            parkedForward?.closeAll()
            parkedForward = null
            resumeToken = ""
        }
        fwd?.closeAll()
        sess?.close()
    }

    private fun currentPhysicalNetwork(): Network? {
        physicalNetwork.get()?.let { return it }
        refreshKnownPhysicalNetworks()
        return physicalNetwork.get()
    }

    private fun refreshKnownPhysicalNetworks() {
        runCatching {
            @Suppress("DEPRECATION")
            val knownNetworks = connectivityManager.allNetworks
            for (net in knownNetworks) {
                val caps = connectivityManager.getNetworkCapabilities(net)
                if (caps != null && isEligiblePhysicalNetwork(caps)) {
                    physicalNetworks[net] = caps
                }
            }
            val current = connectivityManager.activeNetwork
            val caps = current?.let { connectivityManager.getNetworkCapabilities(it) }
            if (current != null && caps != null && isEligiblePhysicalNetwork(caps)) {
                physicalNetworks[current] = caps
            }
            reselectPhysicalNetwork()
        }
    }

    private fun registerPhysicalNetworkRequest() {
        if (!networkCallbackRegistered.compareAndSet(false, true)) return
        refreshKnownPhysicalNetworks()
        val request = NetworkRequest.Builder()
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            .build()
        runCatching {
            connectivityManager.registerNetworkCallback(request, physicalNetworkCallback)
        }.onFailure {
            networkCallbackRegistered.set(false)
        }
    }

    private fun unregisterPhysicalNetworkRequest() {
        if (!networkCallbackRegistered.compareAndSet(true, false)) return
        runCatching {
            connectivityManager.unregisterNetworkCallback(physicalNetworkCallback)
        }
        physicalNetworks.clear()
        physicalNetwork.set(null)
        physicalNetworkType.set("")
    }

    private fun reselectPhysicalNetwork() {
        val activeNet = runCatching { connectivityManager.activeNetwork }.getOrNull()
        val cellularOnly = wirelessEnabled.get() || wifiDirectHotspotEnabled.get() || _stateFlow.value.transport == "wifi"
        val candidates = physicalNetworks.entries.map { (net, caps) ->
            toPhysicalNetworkCandidate(net, caps)
        }
        val best = selectBestPhysicalNetwork(candidates, activeNetworkKey = activeNet, cellularOnly = cellularOnly)
        if (best == null) {
            physicalNetwork.set(null)
            physicalNetworkType.set("")
            updateState {
                it.copy(
                    physicalNetworkAvailable = false,
                    physicalNetworkType = "",
                )
            }
            if (_stateFlow.value.vpnActive) {
                runCatching { setUnderlyingNetworks(null) }
            }
            return
        }

        val previous = physicalNetwork.getAndSet(best.key)
        physicalNetworkType.set(best.transportType)
        updateState {
            it.copy(
                physicalNetworkAvailable = true,
                physicalNetworkType = best.transportType,
            )
        }
        if (previous != null && previous != best.key) {
            synchronized(sessionLock) { currentForwardEngine }?.resetOnNetworkChange()
        }
        if (_stateFlow.value.vpnActive && previous != best.key) {
            runCatching { setUnderlyingNetworks(arrayOf(best.key)) }
        }
    }

    private fun startStatsTicker() {
        val exec = Executors.newSingleThreadScheduledExecutor { runnable ->
            Thread(runnable, "tx-stats-ticker").apply { isDaemon = true }
        }
        statsScheduler = exec
        lastStatsTimeMs = System.currentTimeMillis()
        exec.scheduleWithFixedDelay({
            // An exception escaping a scheduled task cancels all future ticks, so every
            // stage is isolated.
            try {
                publishStatsSnapshot()
            } catch (t: Throwable) {
                logW("stats tick failed", t)
            }
            runCatching { runHotspotMaintenance() }.onFailure { logW("hotspot maintenance failed", it) }
            runCatching { runAllowanceTick() }.onFailure { logW("allowance tick failed", it) }
            runCatching { maybeRefreshNotification() }.onFailure { logW("notification refresh failed", it) }
            runCatching { DiagnosticsHub.onServiceTick() } // heartbeat; 30 s thread check + exit-state summary
        }, 1_000L, 1_000L, TimeUnit.MILLISECONDS)
    }

    private fun stopStatsTicker() {
        statsScheduler?.shutdownNow()
        statsScheduler = null
    }

    private fun publishStatsSnapshot() {
        statsTickCount++
        if (wirelessEnabled.get()) {
            refreshWirelessState()
        }
        if (wifiDirectHotspotEnabled.get()) {
            if (statsTickCount % 3L == 0L) {
                wifiDirectController?.requestGroupSnapshot()
            }
            refreshWifiDirectHotspotState()
        }
        val sess = currentSession
        if (sess == null) {
            val proxy = standaloneProxyServer
            if (wifiDirectHotspotEnabled.get() && proxy != null && proxy.isRunning) {
                val snap = proxy.stats()
                val nowMs = System.currentTimeMillis()
                val dtSec = ((nowMs - lastStatsTimeMs).coerceAtLeast(1L)) / 1000.0
                val rxDelta = (snap.rxBytes - lastStandaloneRxBytes).coerceAtLeast(0L)
                val txDelta = (snap.txBytes - lastStandaloneTxBytes).coerceAtLeast(0L)
                lastStatsTimeMs = nowMs
                lastStandaloneRxBytes = snap.rxBytes
                lastStandaloneTxBytes = snap.txBytes
                val rxMbps = (rxDelta * 8.0) / (dtSec * 1_000_000.0)
                val txMbps = (txDelta * 8.0) / (dtSec * 1_000_000.0)
                val sample = SpeedSample(nowMs, rxMbps, txMbps)
                updateState {
                    it.copy(
                        rxBytes = snap.rxBytes,
                        txBytes = snap.txBytes,
                        rxMbps = rxMbps,
                        txMbps = txMbps,
                        wifiDirectActiveConnections = snap.activeConnections,
                        speedHistory = appendSpeedSample(it.speedHistory, sample),
                    )
                }
            }
            return
        }
        val snap = sess.stats()
        val nowMs = System.currentTimeMillis()
        val dtSec = ((nowMs - lastStatsTimeMs).coerceAtLeast(1L)) / 1000.0
        val rxDelta = (snap.rxBytes - lastRxBytes).coerceAtLeast(0L)
        val txDelta = (snap.txBytes - lastTxBytes).coerceAtLeast(0L)
        lastStatsTimeMs = nowMs
        lastRxBytes = snap.rxBytes
        lastTxBytes = snap.txBytes
        if (usbCountsTowardAllowance()) pendingAllowanceUsbBytes.addAndGet(rxDelta + txDelta)

        val rxMbps = (rxDelta * 8.0) / (dtSec * 1_000_000.0)
        val txMbps = (txDelta * 8.0) / (dtSec * 1_000_000.0)
        val sample = SpeedSample(nowMs, rxMbps, txMbps)

        updateState {
            it.copy(
                connected = snap.connected,
                rxBytes = snap.rxBytes,
                txBytes = snap.txBytes,
                rxMbps = rxMbps,
                txMbps = txMbps,
                rttMs = snap.rttMs,
                speedHistory = appendSpeedSample(it.speedHistory, sample),
            )
        }

        if (snap.connected) {
            val radio = radioStats.snapshot() // cached; refreshes every 15 s
            sess.sendStats(
                TxProto.StatsPayload(
                    batteryPct = readBatteryPct(),
                    thermalState = readThermalState(),
                    networkType = physicalNetworkType.get(),
                    rxBytes = snap.rxBytes,
                    txBytes = snap.txBytes,
                    cell = radio.cell,
                    batteryTempC = radio.batteryTempC,
                    charging = radio.charging,
                    thermalStatus = radio.thermalStatus,
                ),
            )
        }
    }

    /**
     * Per-tick hotspot upkeep on the stats thread: per-device usage accounting, usage-history
     * publishing, auto-pause polling and the proxy / Wi-Fi Direct group watchdog.
     */
    private fun runHotspotMaintenance() {
        if (!wifiDirectHotspotEnabled.get()) return
        val nowMs = System.currentTimeMillis()
        standaloneProxyServer?.takeIf { it.isRunning }?.let { recordHotspotUsage(it, nowMs) }
        publishUsageHistoryIfChanged()
        if (statsTickCount % AUTO_PAUSE_POLL_TICKS == 0L) {
            autoPauseMonitor?.poll()
        }
        if (statsTickCount % HOTSPOT_WATCHDOG_TICKS == 0L) {
            runHotspotWatchdog(nowMs)
        }
    }

    private fun recordHotspotUsage(proxy: StandaloneProxyServer, nowMs: Long) {
        runCatching {
            val deltas = synchronized(usageLock) { usageTracker.update(proxy.clientStats()) }
            val store = usageStore
            var total = 0L
            for (d in deltas) {
                store?.record(d.address, d.rxDelta, d.txDelta, nowMs)
                total += d.rxDelta + d.txDelta
            }
            // The hotspot proxy's upstream is cellular-only; checked like the USB path anyway.
            if (total > 0L && physicalNetworkType.get() == "cellular") pendingAllowanceGuestBytes.addAndGet(total)
        }.onFailure { logW("usage accounting failed", it) }
    }

    /**
     * USB/ADB session bytes count toward the allowance only when they ride the phone's cellular
     * data: Phone -> PC ("forward") or Both (which may slightly over-count reverse traffic;
     * Android's own count is max()-ed in anyway). PC -> Phone and LAN do not use mobile data.
     */
    private fun usbCountsTowardAllowance(): Boolean {
        if (physicalNetworkType.get() != "cellular") return false
        val mode = _stateFlow.value.mode.lowercase()
        return mode == "forward" || mode == "both" || mode.isEmpty()
    }

    /** Feeds the allowance tracker (stats thread). Cheap except every 15 min (official query). */
    private fun runAllowanceTick() {
        val monitor = allowanceMonitor ?: return
        val usb = pendingAllowanceUsbBytes.getAndSet(0L)
        val guests = pendingAllowanceGuestBytes.getAndSet(0L)
        monitor.tick(usb, guests, System.currentTimeMillis())
    }

    private fun publishUsageHistoryIfChanged() {
        val snapshot = usageStore?.flow?.value ?: return
        if (snapshot === lastPublishedUsage) return
        lastPublishedUsage = snapshot
        val history = currentUsageHistory()
        updateState { it.copy(usageHistory = history) }
    }

    /**
     * Every [HOTSPOT_WATCHDOG_TICKS] s while the hotspot is on: [selfHeal] restarts the on-phone
     * proxy if its listeners stopped accepting and re-requests a vanished Wi-Fi Direct group,
     * with capped backoff + jitter, a global restart budget and debounced network events.
     */
    private fun runHotspotWatchdog(nowMs: Long) {
        selfHeal.onTick(nowMs)
    }

    private fun restartStandaloneProxy(old: StandaloneProxyServer?) = synchronized(proxyLock) {
        // Re-check under the lock: the hotspot may have been turned off meanwhile.
        if (!wifiDirectHotspotEnabled.get() || standaloneProxyServer !== old) return@synchronized
        proxyRestartCount++
        logW("on-phone proxy not accepting; restarting (restart #$proxyRestartCount)")
        runCatching { old?.stop() }
        val proxy = old ?: buildStandaloneProxy()
        standaloneProxyServer = proxy
        runCatching { proxy.start() }
            .onSuccess {
                // A reused instance keeps its cumulative counters across stop()/start(), so the
                // baselines stay valid; resetting them would re-count all bytes (usage history,
                // daily caps) and spike the speed graph. Only a fresh instance starts from zero.
                if (old == null) {
                    synchronized(usageLock) { usageTracker.reset() }
                    lastStandaloneRxBytes = 0L
                    lastStandaloneTxBytes = 0L
                }
            }
            // Keep the instance; the next watchdog pass retries.
            .onFailure { logW("proxy restart failed", it) }
    }

    /** True if something accepts TCP on 127.0.0.1:[port]. The probe connects and closes at once. */
    private fun probeLocalPort(port: Int): Boolean = runCatching {
        Socket().use { sock ->
            sock.connect(InetSocketAddress(InetAddress.getLoopbackAddress(), port), 1_000)
        }
        true
    }.getOrDefault(false)


    private fun readBatteryPct(): Int {
        return runCatching {
            val bm = getSystemService(BatteryManager::class.java)
            val prop = bm?.getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY) ?: -1
            if (prop in 0..100) {
                prop
            } else {
                val sticky = registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
                val level = sticky?.getIntExtra(BatteryManager.EXTRA_LEVEL, -1) ?: -1
                val scale = sticky?.getIntExtra(BatteryManager.EXTRA_SCALE, -1) ?: -1
                if (level >= 0 && scale > 0) (level * 100) / scale else 0
            }
        }.getOrDefault(0)
    }

    private fun readThermalState(): String {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return ""
        return runCatching {
            when (getSystemService(PowerManager::class.java)?.currentThermalStatus) {
                PowerManager.THERMAL_STATUS_NONE -> "none"
                PowerManager.THERMAL_STATUS_LIGHT -> "light"
                PowerManager.THERMAL_STATUS_MODERATE -> "moderate"
                PowerManager.THERMAL_STATUS_SEVERE -> "severe"
                PowerManager.THERMAL_STATUS_CRITICAL -> "critical"
                PowerManager.THERMAL_STATUS_EMERGENCY -> "emergency"
                PowerManager.THERMAL_STATUS_SHUTDOWN -> "shutdown"
                else -> ""
            }
        }.getOrDefault("")
    }

    private fun acquireWakeLock() {
        runCatching {
            if (wakeLock?.isHeld == false) {
                wakeLock?.acquire()
            }
        }
    }

    private fun releaseWakeLock() {
        runCatching {
            if (wakeLock?.isHeld == true) {
                wakeLock?.release()
            }
        }
    }

    private fun createNotificationChannels() {
        val bridgeChannel = NotificationChannel(
            CHANNEL_ID,
            "TetherX Bridge",
            NotificationManager.IMPORTANCE_LOW,
        ).apply {
            description = "Active USB tethering and reverse-tethering status"
        }
        val consentChannel = NotificationChannel(
            CONSENT_CHANNEL_ID,
            "TetherX VPN Approval",
            NotificationManager.IMPORTANCE_HIGH,
        ).apply {
            description = "Prompts when Android VPN approval is required for Reverse Tether or LAN"
        }
        notificationManager.createNotificationChannel(bridgeChannel)
        notificationManager.createNotificationChannel(consentChannel)
        runCatching { AllowanceNotifier.createChannel(notificationManager) }
    }

    private fun startForegroundWithNotification(notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                NOTIFICATION_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE,
            )
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
    }

    /** Immediate refresh, for state transitions. */
    private fun refreshForegroundNotification() {
        val state = _stateFlow.value
        if (!state.running) return
        runCatching {
            val content = NotificationBuilder.content(state)
            synchronized(notificationLock) {
                lastNotificationContent = content
                lastNotificationPostMs = System.currentTimeMillis()
            }
            notificationManager.notify(NOTIFICATION_ID, buildNotification(content))
        }
    }

    /** Ticker refresh for live speeds: at most once per second and only when the text changed. */
    private fun maybeRefreshNotification() {
        val state = _stateFlow.value
        if (!state.running) return
        val content = NotificationBuilder.content(state)
        val now = System.currentTimeMillis()
        synchronized(notificationLock) {
            if (content == lastNotificationContent) return
            if (now - lastNotificationPostMs < NOTIFICATION_MIN_INTERVAL_MS) return
            lastNotificationContent = content
            lastNotificationPostMs = now
        }
        runCatching { notificationManager.notify(NOTIFICATION_ID, buildNotification(content)) }
    }

    private fun buildNotification(content: NotificationContent): Notification {
        val openAppIntent = Intent().setClassName(this, MAIN_ACTIVITY_CLASS).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        }
        return NotificationBuilder.build(this, CHANNEL_ID, content, openAppIntent)
    }

    private fun postVpnConsentNotification() {
        val consentIntent = Intent().setClassName(this, MAIN_ACTIVITY_CLASS).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
            putExtra(EXTRA_REQUEST_VPN_CONSENT, true)
        }
        val pendingIntent = PendingIntent.getActivity(
            this,
            2,
            consentIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(this, CONSENT_CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle("Approve TetherX VPN")
            .setContentText("Tap to grant VPN permission for Reverse Tether & Virtual LAN (Forward proxy stays active).")
            .setAutoCancel(true)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setContentIntent(pendingIntent)
            .build()
        runCatching {
            notificationManager.notify(CONSENT_NOTIFICATION_ID, notification)
        }
    }

    /** "New computer paired" notice with a one-tap Revoke, so a pairing the user didn't make is visible. */
    private fun notifyNewWirelessClient(clientId: String) {
        val revoke = Intent(this, TetherXService::class.java)
            .setAction(ACTION_REVOKE_WIRELESS_CLIENT)
            .putExtra(EXTRA_CLIENT_ID, clientId)
        val revokePi = PendingIntent.getService(
            this,
            clientId.hashCode(),
            revoke,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(this, CONSENT_CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle("New computer paired with TetherX")
            .setContentText("A computer just paired over Wi-Fi. Not you? Tap Revoke.")
            .setAutoCancel(true)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .addAction(0, "Revoke", revokePi)
            .build()
        runCatching { notificationManager.notify(PAIRED_NOTIFICATION_ID, notification) }
    }

    private fun onRevokeWirelessClient(clientId: String) {
        val listener = wirelessListener
        if (listener != null) {
            listener.revokeClient(clientId)
        } else {
            WirelessTransportListener.SharedPrefsCredentialStore(this).remove(clientId)
        }
        runCatching { notificationManager.cancel(PAIRED_NOTIFICATION_ID) }
        logI("revoked wireless client $clientId")
    }

    private fun cancelConsentNotification() {
        runCatching {
            notificationManager.cancel(CONSENT_NOTIFICATION_ID)
        }
    }

    private inline fun updateState(transform: (ServiceState) -> ServiceState) {
        while (true) {
            val cur = _stateFlow.value
            val next = transform(cur)
            // Nothing changed: don't publish (avoids needless UI recomposition each tick).
            if (next == cur) return
            if (_stateFlow.compareAndSet(cur, next)) return
        }
    }
}
