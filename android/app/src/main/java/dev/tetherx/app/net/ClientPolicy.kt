package dev.tetherx.app.net

/** Outcome of [ClientPolicy.decide] for one proxied request/tunnel. */
enum class PolicyDecision {
    ALLOW,
    BLOCK_DEVICE,
    BLOCK_HOST,
    /** Per-device daily cap reached. */
    CAP_REACHED,
    /** Per-device billing-cycle cap reached. */
    CYCLE_CAP_REACHED,
    ;

    /** The whole device is refused (not just one host): stop open tunnels too. */
    val refusesDevice: Boolean get() = this == BLOCK_DEVICE || this == CAP_REACHED || this == CYCLE_CAP_REACHED
}

/**
 * Per-client policy consulted by [StandaloneProxyServer] (via its `policyProvider`).
 * Implementations must be thread-safe and cheap: they are called on proxy worker threads.
 * Defaults allow everything, so a partial implementation is always safe.
 */
interface ClientPolicy {
    /** [host] is the requested hostname (CONNECT/HTTP Host/SOCKS domain) or null if unknown. */
    fun decide(clientIp: String, host: String?): PolicyDecision = PolicyDecision.ALLOW

    /** Bytes per second budget for [clientIp]; 0 = unlimited. */
    fun bytesPerSecondLimit(clientIp: String): Long = 0L

    object AllowAll : ClientPolicy
}
