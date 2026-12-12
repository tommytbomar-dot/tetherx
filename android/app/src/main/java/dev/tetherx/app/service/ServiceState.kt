package dev.tetherx.app.service

import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.net.StandaloneProxyServer
import kotlinx.serialization.Serializable

/**
 * Immutable snapshot of everything the UI / tile / notification show.
 * Published by [TetherXService.stateFlow]; written only inside TetherXService via its CAS updateState.
 */
data class ServiceState(
    val running: Boolean = false,
    val connected: Boolean = false,
    val transport: String = "none",
    val mode: String = "forward",
    val status: String = "idle",
    val deviceId: String = "",
    val deviceName: String = "",
    val virtualIpv4: String = "",
    val virtualIpv6: String = "",
    val mtu: Int = TetherXService.DEFAULT_MTU,
    val dnsServers: List<String> = emptyList(),
    val rxBytes: Long = 0L,
    val txBytes: Long = 0L,
    val rxMbps: Double = 0.0,
    val txMbps: Double = 0.0,
    val rttMs: Double = 0.0,
    val physicalNetworkAvailable: Boolean = false,
    val physicalNetworkType: String = "",
    val vpnConsentRequired: Boolean = false,
    val vpnActive: Boolean = false,
    val wirelessEnabled: Boolean = false,
    val wirelessPort: Int = 0,
    val wirelessSsid: String = "",
    val wirelessPassphrase: String = "",
    val wirelessHost: String = "",
    val wirelessPairCode: String = "",
    /** Why no pairing code is shown (expired / locked); blank while a code is shown. */
    val wirelessPairStatus: String = "",
    val wirelessLinkType: String = "",
    val wirelessPairingUri: String = "",
    val wirelessError: String? = null,
    /** Laptop hotspot joiner status line (blank when not configured or bridge off). */
    val laptopHotspotStatus: String = "",
    val wifiDirectHotspotEnabled: Boolean = false,
    val wifiDirectActive: Boolean = false,
    val wifiDirectSsid: String = "",
    val wifiDirectPassphrase: String = "",
    val wifiDirectHost: String = "",
    val wifiDirectHttpProxyPort: Int = StandaloneProxyServer.DEFAULT_HTTP_PORT,
    val wifiDirectSocksPort: Int = StandaloneProxyServer.DEFAULT_SOCKS_PORT,
    val wifiDirectPacUrl: String = "",
    val wifiDirectClientCount: Int = 0,
    val wifiDirectActiveConnections: Int = 0,
    val wifiDirectDevices: List<ProxyClientStats> = emptyList(),
    val wifiDirectClientNames: List<String> = emptyList(),
    val wifiDirectError: String? = null,
    val lastError: String? = null,
    // --- Extension points (Step 0). Defaults only; owners populate later. ---
    /** Per-device settings keyed by device IPv4 address. */
    val deviceProfiles: Map<String, DeviceProfile> = emptyMap(),
    val adBlockEnabled: Boolean = false,
    val adBlockedCount: Long = 0,
    /** Rolling throughput history, last [SPEED_HISTORY_SIZE] samples (oldest first). */
    val speedHistory: List<SpeedSample> = emptyList(),
    val autoPauseReason: String? = null,
    val hotspotPaused: Boolean = false,
    /** Daily per-device totals, newest last (filled by the service from UsageHistoryStore). */
    val usageHistory: List<DailyUsage> = emptyList(),
) {
    companion object {
        const val SPEED_HISTORY_SIZE = 60
    }
}

/**
 * User settings for one hotspot client. [address] is the device IPv4 (also the map key in
 * [ServiceState.deviceProfiles]). Numeric limits use 0 = unlimited.
 *
 * Schema evolution: new fields must have defaults. Profiles saved before a field existed decode
 * with the default (kotlinx.serialization), and defaults are not written back (encodeDefaults is
 * off), so older app versions can still read the file.
 */
@Serializable
data class DeviceProfile(
    val address: String,
    val name: String = "",
    val kind: String = "",
    val blocked: Boolean = false,
    val speedLimitKbps: Int = 0,
    val dailyCapMb: Int = 0,
    /** Cap for the current billing cycle (Settings > Hotspot allowance), in MiB. 0 = off. */
    val cycleCapMb: Int = 0,
)

/** One throughput sample for the speed graph. */
data class SpeedSample(val atMs: Long, val rxMbps: Double, val txMbps: Double)
