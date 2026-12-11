package dev.tetherx.app.client

/** One network Android knows about, reduced to what [ClientRoutes.pickNetwork] needs. */
data class NetworkCandidate(val isVpn: Boolean, val ipv4Prefixes: List<Ipv4Prefix>)

/** Pure IPv4 route math for the client VPN. */
object ClientRoutes {

    /**
     * The host's /24 (the Wi-Fi Direct group is 192.168.49.0/24), kept outside the tunnel so
     * other apps can reach the host's setup page directly and the host is never asked to proxy
     * a connection to itself. Null for host names and loopback (nothing to exclude).
     */
    fun hostBypassPrefix(endpoint: HostEndpoint): Ipv4Prefix? {
        val ip = endpoint.ipv4 ?: return null
        if ((ip ushr 24) == 127) return null
        return Ipv4Prefix(ip, 24)
    }

    /**
     * Prefixes that together cover 0.0.0.0/0 except [excluded], for Android 10–12 where
     * `VpnService.Builder.excludeRoute` does not exist. Returns [excluded].prefixLength
     * disjoint prefixes, from /1 down to /prefixLength.
     */
    fun complement(excluded: Ipv4Prefix): List<Ipv4Prefix> {
        val out = ArrayList<Ipv4Prefix>(excluded.prefixLength)
        for (len in 1..excluded.prefixLength) {
            // Same leading (len - 1) bits as the excluded prefix, with bit (len - 1) flipped.
            val flipBit = 1 shl (32 - len)
            out += Ipv4Prefix(excluded.address xor flipBit, len)
        }
        return out
    }

    /**
     * Index of the network whose directly connected subnet contains [hostIp], so the
     * `:client` process (and hev's sockets in it) can be bound to it. Without this, a phone
     * whose default network is cellular (Wi-Fi DIRECT-xx has no internet) would send the
     * tunnel's own SOCKS connections out over cellular. VPNs are skipped; the most specific
     * match wins. Null when no network has the host on-link (then the default is used).
     */
    fun pickNetwork(hostIp: Int, candidates: List<NetworkCandidate>): Int? {
        var best: Int? = null
        var bestLength = -1
        candidates.forEachIndexed { index, c ->
            if (c.isVpn) return@forEachIndexed
            for (p in c.ipv4Prefixes) {
                if (p.prefixLength in 1..32 && p.contains(hostIp) && p.prefixLength > bestLength) {
                    best = index
                    bestLength = p.prefixLength
                }
            }
        }
        return best
    }
}

/** Capped exponential backoff for host probes: 1 s, 2 s, 4 s, 8 s, 16 s, then 30 s. */
class ClientBackoff(
    private val baseMs: Long = 1_000L,
    private val maxMs: Long = 30_000L,
) {
    init {
        require(baseMs > 0 && maxMs >= baseMs) { "bad backoff bounds" }
    }

    /** Delay before retry number [attempt] (1 = first retry after a failure). */
    fun delayMs(attempt: Int): Long {
        if (attempt <= 1) return baseMs
        val shift = (attempt - 1).coerceAtMost(30)
        val raw = baseMs shl shift
        return if (raw <= 0L || raw > maxMs) maxMs else raw
    }
}
