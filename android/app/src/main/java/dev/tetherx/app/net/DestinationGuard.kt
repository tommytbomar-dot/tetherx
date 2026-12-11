package dev.tetherx.app.net

import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress
import java.net.NetworkInterface

/**
 * Decides which destinations hotspot guests may reach through [StandaloneProxyServer] (SSRF
 * guard). Without it a guest could CONNECT to the phone itself (127.0.0.1, 192.168.49.1, ADB on
 * :5555, other apps' local servers) or to other guests: Linux's `local` routing table is
 * consulted before the socket's cellular network binding.
 *
 * It judges resolved addresses, never names. Callers resolve once, keep the addresses
 * [isAllowed] accepts, and connect to exactly those [InetAddress] objects, so a second DNS
 * answer (rebinding) can't slip a local target in between the check and the connect.
 *
 * Always refused: loopback, unspecified / "this network" (0.0.0.0/8, ::), link-local
 * (169.254/16, fe80::/10), multicast (224/4, ff00::/8), reserved and broadcast (240/4), the
 * Wi-Fi Direct group subnet 192.168.49.0/24, and any address assigned to the phone.
 * Refused unless [allowLocalNetworkDestinations]: private and carrier ranges 10/8, 172.16/12,
 * 192.168/16, 100.64/10 (CGNAT), fc00::/7 (ULA) and the deprecated site-local fec0::/10.
 * IPv4-mapped (::ffff:a.b.c.d), IPv4-compatible (::a.b.c.d) and NAT64 (64:ff9b::a.b.c.d)
 * addresses are judged as the IPv4 address they carry.
 */
class DestinationGuard(
    /** Master switch, on by default. Off allows every destination (the old behavior). */
    val enabled: Boolean = true,
    /**
     * Escape hatch, off by default: lets guests reach private LAN, CGNAT and ULA addresses (a
     * printer or NAS on a network the phone is also on). It never opens loopback, link-local,
     * multicast, the group subnet or the phone's own addresses.
     */
    val allowLocalNetworkDestinations: Boolean = false,
    /** Addresses assigned to the phone right now. Called on every check, so keep it cheap. */
    private val ownAddresses: () -> Collection<InetAddress> = systemInterfaceAddresses(),
) {
    enum class Verdict {
        ALLOWED,
        LOOPBACK,
        UNSPECIFIED,
        LINK_LOCAL,
        MULTICAST,
        RESERVED,
        GROUP_SUBNET,
        PRIVATE_NETWORK,
        OWN_ADDRESS,
    }

    fun check(address: InetAddress): Verdict {
        if (!enabled) return Verdict.ALLOWED
        val addr = canonical(address)
        val range = classify(addr)
        val rangeAllowed = range == Verdict.ALLOWED ||
            (range == Verdict.PRIVATE_NETWORK && allowLocalNetworkDestinations)
        if (!rangeAllowed) return range
        // InetAddress equality compares the address bytes only (IPv6 scope ignored).
        val own = runCatching { ownAddresses() }.getOrNull().orEmpty()
        if (own.any { canonical(it) == addr }) return Verdict.OWN_ADDRESS
        return Verdict.ALLOWED
    }

    fun isAllowed(address: InetAddress): Boolean = check(address) == Verdict.ALLOWED

    companion object {
        /** Allows everything: for tests and for turning the guard off in code. */
        val DISABLED = DestinationGuard(enabled = false, ownAddresses = { emptyList() })

        private const val OWN_ADDRESS_TTL_MS = 5_000L

        /** Unwraps IPv4-mapped, IPv4-compatible and NAT64 (64:ff9b::/96) IPv6 to plain IPv4. */
        fun canonical(addr: InetAddress): InetAddress {
            if (addr !is Inet6Address) return addr
            val b = addr.address
            fun u(i: Int) = b[i].toInt() and 0xFF
            fun zero(from: Int, until: Int) = (from until until).all { b[it].toInt() == 0 }
            val embedsV4 = when {
                // ::ffff:a.b.c.d
                zero(0, 10) && u(10) == 0xFF && u(11) == 0xFF -> true
                // 64:ff9b::a.b.c.d (well-known NAT64 prefix)
                u(0) == 0x00 && u(1) == 0x64 && u(2) == 0xFF && u(3) == 0x9B && zero(4, 12) -> true
                // ::a.b.c.d (deprecated IPv4-compatible), but not :: or ::1
                zero(0, 12) && !(zero(12, 15) && u(15) <= 1) -> true
                else -> false
            }
            return if (embedsV4) InetAddress.getByAddress(b.copyOfRange(12, 16)) else addr
        }

        /** The address range verdict alone, ignoring own addresses and the escape hatch. */
        fun classify(address: InetAddress): Verdict {
            val addr = canonical(address)
            val b = addr.address
            if (addr is Inet4Address) {
                val b0 = b[0].toInt() and 0xFF
                val b1 = b[1].toInt() and 0xFF
                val b2 = b[2].toInt() and 0xFF
                return when {
                    b0 == 0 -> Verdict.UNSPECIFIED
                    b0 == 127 -> Verdict.LOOPBACK
                    b0 == 169 && b1 == 254 -> Verdict.LINK_LOCAL
                    b0 in 224..239 -> Verdict.MULTICAST
                    b0 >= 240 -> Verdict.RESERVED
                    b0 == 192 && b1 == 168 && b2 == 49 -> Verdict.GROUP_SUBNET
                    b0 == 10 -> Verdict.PRIVATE_NETWORK
                    b0 == 172 && b1 in 16..31 -> Verdict.PRIVATE_NETWORK
                    b0 == 192 && b1 == 168 -> Verdict.PRIVATE_NETWORK
                    b0 == 100 && b1 in 64..127 -> Verdict.PRIVATE_NETWORK
                    else -> Verdict.ALLOWED
                }
            }
            if (b.all { it.toInt() == 0 }) return Verdict.UNSPECIFIED
            if ((0 until 15).all { b[it].toInt() == 0 } && b[15].toInt() == 1) return Verdict.LOOPBACK
            val b0 = b[0].toInt() and 0xFF
            val b1 = b[1].toInt() and 0xFF
            return when {
                b0 == 0xFF -> Verdict.MULTICAST
                b0 == 0xFE && (b1 and 0xC0) == 0x80 -> Verdict.LINK_LOCAL
                b0 == 0xFE && (b1 and 0xC0) == 0xC0 -> Verdict.PRIVATE_NETWORK
                (b0 and 0xFE) == 0xFC -> Verdict.PRIVATE_NETWORK
                else -> Verdict.ALLOWED
            }
        }

        /** Every address on the phone's interfaces, re-read at most every [ttlMs]. */
        fun systemInterfaceAddresses(ttlMs: Long = OWN_ADDRESS_TTL_MS): () -> Collection<InetAddress> =
            CachedAddresses(ttlMs) {
                val ifaces = NetworkInterface.getNetworkInterfaces() ?: return@CachedAddresses emptyList()
                ifaces.toList().flatMap { it.inetAddresses.toList() }.map(::canonical)
            }
    }

    /**
     * Caches [source] for [ttlMs] so per-datagram checks stay cheap. The phone's addresses change
     * (cellular reconnect), so the list is refreshed; a failed read keeps the previous list.
     */
    internal class CachedAddresses(
        private val ttlMs: Long,
        private val nowMs: () -> Long = { System.nanoTime() / 1_000_000L },
        private val source: () -> List<InetAddress>,
    ) : () -> Collection<InetAddress> {
        @Volatile private var cached: List<InetAddress> = emptyList()
        @Volatile private var loadedAtMs = 0L
        @Volatile private var loaded = false

        private companion object {
            const val RETRY_AFTER_FAILURE_MS = 1_000L
        }

        override fun invoke(): Collection<InetAddress> {
            if (loaded && nowMs() - loadedAtMs < ttlMs) return cached
            synchronized(this) {
                val now = nowMs()
                if (!loaded || now - loadedAtMs >= ttlMs) {
                    val result = runCatching(source)
                    result.onSuccess { cached = it }
                    // A failed read keeps the previous list but retries after ~1 s instead of a
                    // full TTL, so a first-time failure doesn't leave own addresses unguarded long.
                    loadedAtMs = if (result.isSuccess) now else now - ttlMs + minOf(ttlMs, RETRY_AFTER_FAILURE_MS)
                    loaded = true
                    result.onFailure { runCatching { android.util.Log.w("TetherX.Guard", "own-address read failed", it) } }
                }
            }
            return cached
        }
    }
}
