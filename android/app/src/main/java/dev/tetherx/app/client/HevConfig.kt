package dev.tetherx.app.client

/**
 * Fixed addresses and sizes of the client tunnel (research: client_mode.md sections 1 and 3).
 * hev terminates TCP locally, so the large TUN MTU never reaches the Wi-Fi Direct link.
 */
object ClientTunnel {
    const val TUN_IPV4 = "198.18.0.1"
    const val TUN_IPV4_PREFIX = 32

    /** Any ULA works; it only exists so `::/0` can be routed into the TUN (no IPv6 leaks). */
    const val TUN_IPV6 = "fdfe:dcba:9876::1"
    const val TUN_IPV6_PREFIX = 126

    /** DNS server handed to Android. hev answers it itself (mapdns), so it is never on the wire. */
    const val MAPPED_DNS = "198.18.0.2"

    /** Fake-IP pool for mapdns answers: 240.0.0.0/4, as in SocksTun (hev's own default is CGNAT space). */
    const val MAPDNS_NETWORK = "240.0.0.0"
    const val MAPDNS_NETMASK = "240.0.0.0"
    const val MAPDNS_CACHE_SIZE = 10_000

    /** VpnService.Builder MTU. */
    const val VPN_MTU = 8500

    /** hev's read buffer size for the TUN fd. Must be >= [VPN_MTU] (checked in [HevConfig.build]). */
    const val HEV_MTU = 8500

    /**
     * Per-session memory. hev's README sizes the task stack as 20480 + tcp-buffer-size. 16 KiB
     * buffers sit between hev's low-memory profile (4 KiB, which the research expects to cap
     * per-flow speed) and its 64 KiB default; 1200 sessions bound the worst case to about 43 MiB
     * on a Fire TV class device.
     */
    const val TCP_BUFFER_SIZE = 16_384
    const val TASK_STACK_SIZE = 20_480 + TCP_BUFFER_SIZE
    const val MAX_SESSION_COUNT = 1_200

    /** 198.18.0.0/15 holds the TUN address and the mapped DNS server; a host there would loop. */
    val RESERVED_TUN_RANGE = Ipv4Prefix(Ipv4.parse("198.18.0.0")!!, 15)
}

/**
 * Builds the hev-socks5-tunnel YAML for client mode. Pure and unit-tested.
 *
 * - TCP goes to the host's SOCKS5 server; UDP uses standard UDP ASSOCIATE (`udp: 'udp'`, never
 *   `'tcp'`, which is hev's non-standard cmd 5 that the TetherX host does not speak).
 * - `udp-address` is the host itself, in case the host answers UDP ASSOCIATE with BND.ADDR 0.0.0.0.
 * - `mapdns` answers A queries with fake IPs and sends the name to the host, so browsing works even
 *   if the host's UDP relay misbehaves. AAAA gets an empty answer, which keeps apps on IPv4.
 * - With an external TUN fd hev ignores `tunnel.ipv4/ipv6/name`, so they are left out. `offload`
 *   stays unset (jumbo writes stalled downloads on Android, hev issue #338).
 */
object HevConfig {
    val LOG_LEVELS = setOf("debug", "info", "warn", "error")

    fun build(
        endpoint: HostEndpoint,
        mtu: Int = ClientTunnel.HEV_MTU,
        logLevel: String = "warn",
    ): String {
        require(endpoint.port in 1..65535) { "bad port ${endpoint.port}" }
        require(endpoint.host.isNotEmpty() && endpoint.host.length <= 253) { "bad host length" }
        require(endpoint.host.none { it.isISOControl() || it.isWhitespace() }) { "host has control characters" }
        require(mtu in ClientTunnel.VPN_MTU..65535) { "hev mtu $mtu must be >= the TUN mtu ${ClientTunnel.VPN_MTU}" }
        require(logLevel in LOG_LEVELS) { "bad log level $logLevel" }
        val host = quote(endpoint.host)
        return buildString {
            append("tunnel:\n")
            append("  mtu: ").append(mtu).append('\n')
            append("socks5:\n")
            append("  port: ").append(endpoint.port).append('\n')
            append("  address: ").append(host).append('\n')
            append("  udp: 'udp'\n")
            append("  udp-address: ").append(host).append('\n')
            append("mapdns:\n")
            append("  address: ").append(ClientTunnel.MAPPED_DNS).append('\n')
            append("  port: 53\n")
            append("  network: ").append(ClientTunnel.MAPDNS_NETWORK).append('\n')
            append("  netmask: ").append(ClientTunnel.MAPDNS_NETMASK).append('\n')
            append("  cache-size: ").append(ClientTunnel.MAPDNS_CACHE_SIZE).append('\n')
            append("misc:\n")
            append("  task-stack-size: ").append(ClientTunnel.TASK_STACK_SIZE).append('\n')
            append("  tcp-buffer-size: ").append(ClientTunnel.TCP_BUFFER_SIZE).append('\n')
            append("  max-session-count: ").append(ClientTunnel.MAX_SESSION_COUNT).append('\n')
            append("  log-level: ").append(logLevel).append('\n')
        }
    }

    /** YAML single-quoted scalar: only `'` needs escaping (doubled); no other escapes exist. */
    fun quote(value: String): String = "'" + value.replace("'", "''") + "'"
}
