package dev.tetherx.app.client

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class HostEndpointTest {

    private fun valid(input: String): HostEndpoint {
        val r = HostEndpoint.parse(input)
        assertTrue("expected valid for '$input' but got $r", r is HostParseResult.Valid)
        return (r as HostParseResult.Valid).endpoint
    }

    private fun invalid(input: String): String {
        val r = HostEndpoint.parse(input)
        assertTrue("expected invalid for '$input' but got $r", r is HostParseResult.Invalid)
        return (r as HostParseResult.Invalid).message
    }

    @Test
    fun blankMeansDefaultHost() {
        assertEquals(HostEndpoint("192.168.49.1", 1081), valid(""))
        assertEquals(HostEndpoint.DEFAULT, valid("   "))
        assertEquals("192.168.49.1:1081", HostEndpoint.DEFAULT.display())
    }

    @Test
    fun ipv4WithAndWithoutPort() {
        assertEquals(HostEndpoint("192.168.49.1", 1081), valid("192.168.49.1"))
        assertEquals(HostEndpoint("192.168.49.1", 1080), valid(" 192.168.49.1:1080 "))
        assertEquals(HostEndpoint("10.0.0.5", 65535), valid("10.0.0.5:65535"))
        assertEquals(HostEndpoint("192.168.49.1", 1), valid("192.168.49.1:1"))
    }

    @Test
    fun leadingZerosAreNormalizedToDecimal() {
        // getaddrinfo could read "049" as octal; the stored form is unambiguous.
        assertEquals(HostEndpoint("192.168.49.1", 1081), valid("192.168.049.001"))
    }

    @Test
    fun socksSchemeAndTrailingSlashAreAccepted() {
        assertEquals(HostEndpoint("192.168.49.1", 1081), valid("socks5://192.168.49.1:1081"))
        assertEquals(HostEndpoint("192.168.49.1", 1081), valid("SOCKS5h://192.168.49.1:1081/"))
    }

    @Test
    fun otherSchemesAreRejected() {
        invalid("http://192.168.49.1:8282")
    }

    @Test
    fun hostNamesAreLowercased() {
        assertEquals(HostEndpoint("tetherx.lan", 1081), valid("TetherX.LAN"))
        assertEquals(HostEndpoint("host-1.example", 2000), valid("host-1.example.:2000"))
        assertEquals(HostEndpoint("localhost", 1081), valid("localhost"))
    }

    @Test
    fun badPortsAreRejected() {
        invalid("192.168.49.1:")
        invalid("192.168.49.1:0")
        invalid("192.168.49.1:65536")
        invalid("192.168.49.1:12a")
        invalid("192.168.49.1:-1")
        invalid("192.168.49.1:100000")
    }

    @Test
    fun malformedIpv4IsRejectedNotTreatedAsName() {
        invalid("192.168.49")
        invalid("192.168.49.300")
        invalid("192.168.49.1.5")
        invalid("1234.1.1.1")
        invalid("192..49.1")
    }

    @Test
    fun unusableAddressesAreRejected() {
        invalid("0.0.0.0")
        invalid("0.1.2.3")
        invalid("224.0.0.1")
        invalid("255.255.255.255")
        invalid("240.0.0.1")
        // The tunnel's own range (TUN address and mapped DNS).
        invalid("198.18.0.2")
        invalid("198.19.255.1")
    }

    @Test
    fun ipv6IsRejectedWithAClearMessage() {
        assertTrue(invalid("[fe80::1]:1081").contains("IPv6"))
        assertTrue(invalid("fd00::1").contains("IPv6"))
    }

    @Test
    fun badHostNamesAreRejected() {
        invalid("-bad.example")
        invalid("bad-.example")
        invalid("under_score.example")
        invalid("a b")
        invalid("host\nname")
        invalid("a".repeat(64) + ".example")
        invalid("example.123")
        invalid("'; rm -rf /")
        invalid(":1081")
    }

    @Test
    fun ipv4HelpersRoundTrip() {
        val ip = Ipv4.parse("192.168.49.1")!!
        assertEquals("192.168.49.1", Ipv4.format(ip))
        assertEquals(ip, Ipv4.fromBytes(byteArrayOf(192.toByte(), 168.toByte(), 49, 1)))
        assertNull(Ipv4.fromBytes(ByteArray(16)))
        assertEquals("255.255.255.255", Ipv4.format(Ipv4.parse("255.255.255.255")!!))
        assertEquals(ip, HostEndpoint("192.168.49.1", 1081).ipv4)
        assertNull(HostEndpoint("tetherx.lan", 1081).ipv4)
    }

    @Test
    fun prefixMasksAndContains() {
        val p = Ipv4Prefix(Ipv4.parse("192.168.49.77")!!, 24)
        assertEquals("192.168.49.0/24", p.toString())
        assertTrue(p.contains(Ipv4.parse("192.168.49.255")!!))
        assertTrue(!p.contains(Ipv4.parse("192.168.50.1")!!))
        assertEquals(Ipv4Prefix.parse("192.168.49.0/24"), p)
        assertTrue(Ipv4Prefix(0, 0).contains(Ipv4.parse("8.8.8.8")!!))
        assertNull(Ipv4Prefix.parse("1.2.3.4/33"))
    }
}
