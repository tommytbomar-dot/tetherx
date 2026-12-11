package dev.tetherx.app.net

import dev.tetherx.app.service.DeviceProfile

/**
 * [ClientPolicy] built from the user's per-device settings.
 *
 * - `profile.blocked` -> [PolicyDecision.BLOCK_DEVICE]
 * - `dailyCapMb > 0` and `todayBytes(ip) >= dailyCapMb MiB` -> [PolicyDecision.CAP_REACHED]
 *   (1 MB = 1024 * 1024 bytes, matching how the UI formats sizes)
 * - `cycleCapMb > 0` and `cycleBytes(ip) >= cycleCapMb MiB` -> [PolicyDecision.CYCLE_CAP_REACHED]
 *   (checked the same way; [cycleBytes] sums the device's days since the billing-cycle start)
 * - ad blocking on and [blocklist] matches the host -> [PolicyDecision.BLOCK_HOST]
 * - speed limit: `speedLimitKbps * 1000 / 8` bytes per second (0 = unlimited)
 *
 * All lambdas are called on proxy worker threads and must be cheap and thread-safe
 * (e.g. read a volatile snapshot). [profiles] is keyed by device IPv4 address.
 */
class ProxyPolicyEngine(
    private val profiles: () -> Map<String, DeviceProfile>,
    private val todayBytes: (String) -> Long,
    private val adBlockEnabled: () -> Boolean,
    private val blocklist: HostBlocklist,
    private val cycleBytes: (String) -> Long = { 0L },
) : ClientPolicy {

    override fun decide(clientIp: String, host: String?): PolicyDecision {
        val profile = profiles()[clientIp]
        if (profile != null) {
            if (profile.blocked) return PolicyDecision.BLOCK_DEVICE
            if (profile.dailyCapMb > 0 && todayBytes(clientIp) >= profile.dailyCapMb.toLong() * BYTES_PER_MB) {
                return PolicyDecision.CAP_REACHED
            }
            if (profile.cycleCapMb > 0 && cycleBytes(clientIp) >= profile.cycleCapMb.toLong() * BYTES_PER_MB) {
                return PolicyDecision.CYCLE_CAP_REACHED
            }
        }
        if (host != null && adBlockEnabled() && blocklist.matches(host)) return PolicyDecision.BLOCK_HOST
        return PolicyDecision.ALLOW
    }

    override fun bytesPerSecondLimit(clientIp: String): Long {
        val kbps = profiles()[clientIp]?.speedLimitKbps ?: return 0L
        return if (kbps > 0) kbps.toLong() * 1000L / 8L else 0L
    }

    companion object {
        const val BYTES_PER_MB = 1024L * 1024L
    }
}
