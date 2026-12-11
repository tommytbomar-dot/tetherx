package dev.tetherx.app.service

import dev.tetherx.app.net.ClientPolicy
import dev.tetherx.app.net.PolicyDecision

/**
 * Wraps the current proxy policy: while [paused] returns true every client is refused
 * ([PolicyDecision.BLOCK_DEVICE]); otherwise decisions come from [inner]. Never throws: an
 * exception from the inner policy falls back to ALLOW / unlimited so the hotspot keeps working.
 */
class PausablePolicy(
    private val inner: () -> ClientPolicy,
    private val paused: () -> Boolean,
) : ClientPolicy {
    override fun decide(clientIp: String, host: String?): PolicyDecision {
        if (paused()) return PolicyDecision.BLOCK_DEVICE
        return runCatching { inner().decide(clientIp, host) }.getOrDefault(PolicyDecision.ALLOW)
    }

    override fun bytesPerSecondLimit(clientIp: String): Long =
        runCatching { inner().bytesPerSecondLimit(clientIp) }.getOrDefault(0L)
}
