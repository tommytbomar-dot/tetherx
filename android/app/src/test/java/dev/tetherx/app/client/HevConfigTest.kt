package dev.tetherx.app.client

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class HevConfigTest {

    @Test
    fun defaultConfigMatchesTheResearchedLayout() {
        val expected = """
            tunnel:
              mtu: 8500
            socks5:
              port: 1081
              address: '192.168.49.1'
              udp: 'udp'
              udp-address: '192.168.49.1'
            mapdns:
              address: 198.18.0.2
              port: 53
              network: 240.0.0.0
              netmask: 240.0.0.0
              cache-size: 10000
            misc:
              task-stack-size: 36864
              tcp-buffer-size: 16384
              max-session-count: 1200
              log-level: warn

        """.trimIndent()
        assertEquals(expected, HevConfig.build(HostEndpoint.DEFAULT))
    }

    @Test
    fun usesStandardUdpAssociateNeverUdpInTcp() {
        val yaml = HevConfig.build(HostEndpoint.DEFAULT)
        assertTrue(yaml.contains("  udp: 'udp'\n"))
        assertFalse(yaml.contains("'tcp'"))
    }

    @Test
    fun neverEnablesOffloadOrTunnelAddresses() {
        val yaml = HevConfig.build(HostEndpoint.DEFAULT)
        assertFalse(yaml.contains("offload"))
        assertFalse(yaml.contains("jumbo"))
        // Ignored by hev with an external TUN fd; leaving them out avoids implying otherwise.
        assertFalse(yaml.contains("ipv4:"))
        assertFalse(yaml.contains("ipv6:"))
    }

    @Test
    fun customHostAndPortGoToAddressAndUdpAddress() {
        val yaml = HevConfig.build(HostEndpoint("10.1.2.3", 2080))
        assertTrue(yaml.contains("  port: 2080\n"))
        assertTrue(yaml.contains("  address: '10.1.2.3'\n"))
        assertTrue(yaml.contains("  udp-address: '10.1.2.3'\n"))
    }

    @Test
    fun hevMtuIsNeverBelowTheTunMtu() {
        assertTrue(ClientTunnel.HEV_MTU >= ClientTunnel.VPN_MTU)
        assertTrue(HevConfig.build(HostEndpoint.DEFAULT).contains("  mtu: ${ClientTunnel.VPN_MTU}\n"))
        assertThrows { HevConfig.build(HostEndpoint.DEFAULT, mtu = ClientTunnel.VPN_MTU - 1) }
        assertThrows { HevConfig.build(HostEndpoint.DEFAULT, mtu = 70_000) }
    }

    @Test
    fun taskStackFollowsTheReadmeFormula() {
        assertEquals(20_480 + ClientTunnel.TCP_BUFFER_SIZE, ClientTunnel.TASK_STACK_SIZE)
    }

    @Test
    fun quotingIsYamlSingleQuoteSafe() {
        assertEquals("'plain'", HevConfig.quote("plain"))
        assertEquals("'it''s'", HevConfig.quote("it's"))
        assertEquals("''''''", HevConfig.quote("''"))
        assertEquals("'a: b # c'", HevConfig.quote("a: b # c"))
    }

    @Test
    fun hostileHostsCannotInjectYaml() {
        // HostEndpoint.parse never produces these, but build() must not trust its caller.
        assertThrows { HevConfig.build(HostEndpoint("1.2.3.4'\nmisc:\n  log-file: /x", 1081)) }
        assertThrows { HevConfig.build(HostEndpoint("a b", 1081)) }
        assertThrows { HevConfig.build(HostEndpoint("", 1081)) }
        val yaml = HevConfig.build(HostEndpoint("we'ird", 1081))
        assertTrue(yaml.contains("  address: 'we''ird'\n"))
        assertEquals(1, yaml.lines().count { it.startsWith("socks5:") })
    }

    @Test
    fun rejectsBadPortAndLogLevel() {
        assertThrows { HevConfig.build(HostEndpoint("1.2.3.4", 0)) }
        assertThrows { HevConfig.build(HostEndpoint("1.2.3.4", 65536)) }
        assertThrows { HevConfig.build(HostEndpoint.DEFAULT, logLevel = "verbose") }
        assertTrue(HevConfig.build(HostEndpoint.DEFAULT, logLevel = "debug").contains("  log-level: debug\n"))
    }

    @Test
    fun hostNamesAreQuotedToo() {
        val yaml = HevConfig.build(HostEndpoint("tetherx.lan", 1081))
        assertTrue(yaml.contains("  address: 'tetherx.lan'\n"))
    }

    private fun assertThrows(block: () -> Unit) {
        try {
            block()
        } catch (_: IllegalArgumentException) {
            return
        }
        throw AssertionError("expected IllegalArgumentException")
    }
}
