package dev.tetherx.app.net

import dev.tetherx.app.net.DestinationGuard.Verdict
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress

class DestinationGuardTest {
    private fun a(s: String): InetAddress = InetAddress.getByName(s)

    /** Forces an [Inet6Address] (InetAddress.getByName would turn ::ffff:x into IPv4). */
    private fun v6(s: String): Inet6Address = Inet6Address.getByAddress(null, a(s).let {
        if (it is Inet6Address) it.address else ByteArray(10) + byteArrayOf(-1, -1) + it.address
    }, -1)

    private val guard = DestinationGuard(ownAddresses = { emptyList() })

    private fun assertVerdict(expected: Verdict, addr: InetAddress, g: DestinationGuard = guard) =
        assertEquals("$addr", expected, g.check(addr))

    @Test
    fun ipv4BlockedRanges() {
        mapOf(
            "127.0.0.1" to Verdict.LOOPBACK,
            "127.255.255.254" to Verdict.LOOPBACK,
            "0.0.0.0" to Verdict.UNSPECIFIED,
            "0.1.2.3" to Verdict.UNSPECIFIED,
            "169.254.0.1" to Verdict.LINK_LOCAL,
            "169.254.169.254" to Verdict.LINK_LOCAL,
            "224.0.0.1" to Verdict.MULTICAST,
            "239.255.255.250" to Verdict.MULTICAST,
            "240.0.0.1" to Verdict.RESERVED,
            "255.255.255.255" to Verdict.RESERVED,
            "192.168.49.1" to Verdict.GROUP_SUBNET,
            "192.168.49.0" to Verdict.GROUP_SUBNET,
            "192.168.49.255" to Verdict.GROUP_SUBNET,
            "10.0.0.1" to Verdict.PRIVATE_NETWORK,
            "10.255.255.255" to Verdict.PRIVATE_NETWORK,
            "172.16.0.0" to Verdict.PRIVATE_NETWORK,
            "172.31.255.255" to Verdict.PRIVATE_NETWORK,
            "192.168.0.1" to Verdict.PRIVATE_NETWORK,
            "192.168.48.255" to Verdict.PRIVATE_NETWORK,
            "192.168.50.0" to Verdict.PRIVATE_NETWORK,
            "100.64.0.0" to Verdict.PRIVATE_NETWORK,
            "100.127.255.255" to Verdict.PRIVATE_NETWORK,
        ).forEach { (ip, v) -> assertVerdict(v, a(ip)) }
    }

    @Test
    fun ipv4PublicAndRangeEdgesAllowed() {
        listOf(
            "8.8.8.8", "1.1.1.1", "93.184.216.34", "203.0.113.10",
            "9.255.255.255", "11.0.0.0", "126.255.255.255", "128.0.0.1",
            "169.253.255.255", "169.255.0.0", "172.15.255.255", "172.32.0.0",
            "100.63.255.255", "100.128.0.0", "192.167.255.255", "192.169.0.0",
            "223.255.255.255",
        ).forEach { assertVerdict(Verdict.ALLOWED, a(it)) }
    }

    @Test
    fun ipv6Ranges() {
        mapOf(
            "::1" to Verdict.LOOPBACK,
            "::" to Verdict.UNSPECIFIED,
            "fe80::1" to Verdict.LINK_LOCAL,
            "febf:ffff::1" to Verdict.LINK_LOCAL,
            "ff02::1" to Verdict.MULTICAST,
            "ff05::fb" to Verdict.MULTICAST,
            "fc00::1" to Verdict.PRIVATE_NETWORK,
            "fd12:3456:789a::1" to Verdict.PRIVATE_NETWORK,
            "fec0::1" to Verdict.PRIVATE_NETWORK,
            "2001:4860:4860::8888" to Verdict.ALLOWED,
            "2606:4700:4700::1111" to Verdict.ALLOWED,
            "fbff:ffff::1" to Verdict.ALLOWED,
        ).forEach { (ip, v) -> assertVerdict(v, a(ip)) }
    }

    @Test
    fun mappedCompatibleAndNat64AreJudgedAsIpv4() {
        val mappedLoop = v6("::ffff:127.0.0.1")
        assertTrue(mappedLoop is Inet6Address)
        assertVerdict(Verdict.LOOPBACK, mappedLoop)
        assertVerdict(Verdict.GROUP_SUBNET, v6("::ffff:192.168.49.1"))
        assertVerdict(Verdict.PRIVATE_NETWORK, v6("::ffff:10.1.2.3"))
        assertVerdict(Verdict.UNSPECIFIED, v6("::ffff:0.0.0.0"))
        assertVerdict(Verdict.ALLOWED, v6("::ffff:8.8.8.8"))
        // Deprecated IPv4-compatible form.
        assertVerdict(Verdict.LOOPBACK, a("::127.0.0.1"))
        assertVerdict(Verdict.LINK_LOCAL, a("::169.254.1.1"))
        // Well-known NAT64 prefix: DNS64 answers for public hosts must keep working.
        assertVerdict(Verdict.LOOPBACK, a("64:ff9b::7f00:1"))
        assertVerdict(Verdict.GROUP_SUBNET, a("64:ff9b::c0a8:3101"))
        assertVerdict(Verdict.ALLOWED, a("64:ff9b::808:808"))

        val unmapped = DestinationGuard.canonical(mappedLoop)
        assertTrue(unmapped is Inet4Address)
        assertEquals("127.0.0.1", unmapped.hostAddress)
        val plain = a("2001:db8::1")
        assertSame(plain, DestinationGuard.canonical(plain))
    }

    @Test
    fun phonesOwnAddressesAreRefused() {
        val g = DestinationGuard(ownAddresses = { listOf(a("203.0.113.7"), a("2001:db8::42")) })
        assertVerdict(Verdict.OWN_ADDRESS, a("203.0.113.7"), g)
        assertVerdict(Verdict.OWN_ADDRESS, v6("::ffff:203.0.113.7"), g)
        assertVerdict(Verdict.OWN_ADDRESS, a("2001:db8::42"), g)
        assertVerdict(Verdict.ALLOWED, a("203.0.113.8"), g)
        assertVerdict(Verdict.ALLOWED, a("2001:db8::43"), g)
    }

    @Test
    fun localNetworkEscapeHatchOpensOnlyPrivateRanges() {
        val g = DestinationGuard(
            allowLocalNetworkDestinations = true,
            ownAddresses = { listOf(a("192.168.1.50")) },
        )
        listOf("10.0.0.5", "172.16.1.1", "192.168.1.1", "100.64.0.1", "fd00::1")
            .forEach { assertVerdict(Verdict.ALLOWED, a(it), g) }
        assertVerdict(Verdict.OWN_ADDRESS, a("192.168.1.50"), g)
        assertVerdict(Verdict.LOOPBACK, a("127.0.0.1"), g)
        assertVerdict(Verdict.GROUP_SUBNET, a("192.168.49.1"), g)
        assertVerdict(Verdict.LINK_LOCAL, a("169.254.1.1"), g)
        assertVerdict(Verdict.MULTICAST, a("224.0.0.251"), g)
        assertVerdict(Verdict.LOOPBACK, a("::1"), g)
        assertVerdict(Verdict.LINK_LOCAL, a("fe80::1"), g)
    }

    @Test
    fun disabledGuardAllowsEverything() {
        assertTrue(DestinationGuard.DISABLED.isAllowed(a("127.0.0.1")))
        assertTrue(DestinationGuard.DISABLED.isAllowed(a("192.168.49.1")))
        assertTrue(DestinationGuard(enabled = false).isAllowed(a("::1")))
    }

    @Test
    fun failingOwnAddressSourceStillAppliesRanges() {
        val g = DestinationGuard(ownAddresses = { throw IllegalStateException("no ifaces") })
        assertFalse(g.isAllowed(a("127.0.0.1")))
        assertTrue(g.isAllowed(a("8.8.8.8")))
    }

    @Test
    fun ownAddressCacheRefreshesAfterTtlAndKeepsLastGoodList() {
        var now = 0L
        var reads = 0
        var fail = false
        var current = listOf(a("203.0.113.1"))
        val cache = DestinationGuard.CachedAddresses(ttlMs = 1_000L, nowMs = { now }) {
            reads++
            if (fail) error("boom")
            current
        }
        assertEquals(current, cache().toList())
        now = 999L
        current = listOf(a("203.0.113.2"))
        assertEquals(listOf(a("203.0.113.1")), cache().toList())
        assertEquals(1, reads)
        now = 1_000L
        assertEquals(listOf(a("203.0.113.2")), cache().toList())
        assertEquals(2, reads)
        fail = true
        now = 5_000L
        assertEquals(listOf(a("203.0.113.2")), cache().toList())
        assertEquals(3, reads)
    }

    @Test
    fun systemInterfaceAddressesIncludeLoopback() {
        // Reads the build machine's real interfaces; loopback is always present.
        val own = DestinationGuard.systemInterfaceAddresses()()
        assertTrue(own.toString(), own.any { it.isLoopbackAddress })
    }
}
