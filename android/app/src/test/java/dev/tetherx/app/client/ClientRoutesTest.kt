package dev.tetherx.app.client

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.random.Random

class ClientRoutesTest {

    private fun ip(s: String) = Ipv4.parse(s)!!
    private fun prefix(s: String) = Ipv4Prefix.parse(s)!!

    @Test
    fun bypassIsTheHostSlash24() {
        assertEquals(prefix("192.168.49.0/24"), ClientRoutes.hostBypassPrefix(HostEndpoint.DEFAULT))
        assertEquals(prefix("10.0.7.0/24"), ClientRoutes.hostBypassPrefix(HostEndpoint("10.0.7.200", 1081)))
    }

    @Test
    fun noBypassForNamesOrLoopback() {
        assertNull(ClientRoutes.hostBypassPrefix(HostEndpoint("tetherx.lan", 1081)))
        assertNull(ClientRoutes.hostBypassPrefix(HostEndpoint("127.0.0.1", 1081)))
    }

    @Test
    fun complementOfHostLanHas24DisjointPrefixes() {
        val excluded = prefix("192.168.49.0/24")
        val routes = ClientRoutes.complement(excluded)
        assertEquals(24, routes.size)
        assertEquals(prefix("0.0.0.0/1"), routes.first())
        assertEquals(prefix("192.168.48.0/24"), routes.last())
        for (i in routes.indices) for (j in routes.indices) {
            if (i != j) {
                assertFalse("${routes[i]} overlaps ${routes[j]}", routes[i].contains(routes[j].address))
            }
        }
    }

    @Test
    fun complementCoversEverythingExceptTheExcludedPrefix() {
        val excluded = prefix("192.168.49.0/24")
        val routes = ClientRoutes.complement(excluded)
        val random = Random(7)
        val probes = listOf(
            "0.0.0.0", "1.1.1.1", "8.8.8.8", "127.0.0.1", "192.168.48.255", "192.168.50.0",
            "198.18.0.2", "240.0.0.1", "255.255.255.255", "192.168.49.0", "192.168.49.1", "192.168.49.255",
        ).map(::ip) + List(4_000) { random.nextInt() }
        for (addr in probes) {
            val inExcluded = excluded.contains(addr)
            val matches = routes.count { it.contains(addr) }
            assertEquals("address ${Ipv4.format(addr)}", if (inExcluded) 0 else 1, matches)
        }
    }

    @Test
    fun tunnelDnsAndFakeIpsStayRoutedIntoTheTunnel() {
        val routes = ClientRoutes.complement(ClientRoutes.hostBypassPrefix(HostEndpoint.DEFAULT)!!)
        assertTrue(routes.any { it.contains(ip(ClientTunnel.MAPPED_DNS)) })
        assertTrue(routes.any { it.contains(ip(ClientTunnel.TUN_IPV4)) })
        assertTrue(routes.any { it.contains(ip("240.1.2.3")) })
    }

    @Test
    fun complementOfShortPrefixes() {
        assertEquals(listOf(prefix("128.0.0.0/1")), ClientRoutes.complement(prefix("0.0.0.0/1")))
        assertEquals(emptyList<Ipv4Prefix>(), ClientRoutes.complement(prefix("0.0.0.0/0")))
        assertEquals(32, ClientRoutes.complement(prefix("10.0.0.1/32")).size)
    }

    @Test
    fun pickNetworkChoosesTheNetworkWithTheHostOnLink() {
        val cellular = NetworkCandidate(isVpn = false, ipv4Prefixes = listOf(prefix("100.71.4.9/30")))
        val wifiDirect = NetworkCandidate(isVpn = false, ipv4Prefixes = listOf(prefix("192.168.49.57/24")))
        val vpn = NetworkCandidate(isVpn = true, ipv4Prefixes = listOf(prefix("192.168.49.2/24")))
        assertEquals(1, ClientRoutes.pickNetwork(ip("192.168.49.1"), listOf(cellular, wifiDirect)))
        assertEquals(2, ClientRoutes.pickNetwork(ip("192.168.49.1"), listOf(vpn, cellular, wifiDirect)))
        assertNull(ClientRoutes.pickNetwork(ip("192.168.49.1"), listOf(cellular, vpn)))
        assertNull(ClientRoutes.pickNetwork(ip("192.168.49.1"), emptyList()))
    }

    @Test
    fun pickNetworkPrefersTheMostSpecificMatchAndIgnoresDefaultRoutes() {
        val wide = NetworkCandidate(isVpn = false, ipv4Prefixes = listOf(prefix("192.168.0.0/16")))
        val narrow = NetworkCandidate(isVpn = false, ipv4Prefixes = listOf(prefix("192.168.49.0/24")))
        val catchAll = NetworkCandidate(isVpn = false, ipv4Prefixes = listOf(prefix("0.0.0.0/0")))
        assertEquals(1, ClientRoutes.pickNetwork(ip("192.168.49.1"), listOf(wide, narrow)))
        assertEquals(0, ClientRoutes.pickNetwork(ip("192.168.49.1"), listOf(narrow, wide)))
        assertNull(ClientRoutes.pickNetwork(ip("192.168.49.1"), listOf(catchAll)))
    }

    @Test
    fun backoffDoublesAndCaps() {
        val b = ClientBackoff()
        assertEquals(
            listOf(1_000L, 1_000L, 2_000L, 4_000L, 8_000L, 16_000L, 30_000L, 30_000L),
            (0..7).map { b.delayMs(it) },
        )
        assertEquals(30_000L, b.delayMs(1_000))
        assertEquals(30_000L, b.delayMs(Int.MAX_VALUE))
    }

    @Test
    fun backoffWithCustomBounds() {
        val b = ClientBackoff(baseMs = 500L, maxMs = 3_000L)
        assertEquals(listOf(500L, 1_000L, 2_000L, 3_000L, 3_000L), (1..5).map { b.delayMs(it) })
    }
}
