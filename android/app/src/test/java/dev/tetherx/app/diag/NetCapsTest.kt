package dev.tetherx.app.diag

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

class NetCapsTest {

    private class FakeCaps(private val caps: Set<Int>, private val transports: Set<Int>) : CapsReader {
        override fun hasCapability(capability: Int) = capability in caps
        override fun hasTransport(transport: Int) = transport in transports
    }

    private val healthyCell = setOf(NetCap.INTERNET, NetCap.NOT_VPN, NetCap.VALIDATED, NetCap.NOT_SUSPENDED, NetCap.NOT_ROAMING)

    private fun cell(caps: Set<Int> = healthyCell, blocked: Boolean = false, link: LinkInfo? = null) =
        UpstreamSnapshot.fromCaps(FakeCaps(caps, setOf(NetCap.TRANSPORT_CELLULAR)), blocked, link)

    private fun wifi(caps: Set<Int> = healthyCell + NetCap.NOT_METERED) =
        UpstreamSnapshot.fromCaps(FakeCaps(caps, setOf(NetCap.TRANSPORT_WIFI)))

    private fun phone(c: UpstreamSnapshot?, d: UpstreamSnapshot? = null, cellularRequired: Boolean = true) =
        DoctorChecks.evaluatePhoneData(PhoneDataInputs(c, d, cellularRequired))

    @Test
    fun adapterReadsCapabilityBits() {
        val s = cell(healthyCell - NetCap.NOT_ROAMING)
        assertEquals(UpstreamSnapshot.TRANSPORT_CELL, s.transport)
        assertTrue(s.hasInternet && s.validated && s.notSuspended)
        assertFalse(s.captivePortal)
        assertTrue("NOT_ROAMING absent means roaming", s.roaming)
        assertTrue("NOT_METERED absent means metered", s.metered)
        assertFalse(wifi().metered)
    }

    @Test
    fun vpnIsDetectedBeforeUnderlyingTransport() {
        val vpn = UpstreamSnapshot.fromCaps(
            FakeCaps(setOf(NetCap.INTERNET, NetCap.VALIDATED), setOf(NetCap.TRANSPORT_VPN, NetCap.TRANSPORT_CELLULAR)),
        )
        assertTrue(vpn.isVpn)
        // Missing NOT_VPN alone also marks a VPN.
        assertTrue(UpstreamSnapshot.fromCaps(FakeCaps(setOf(NetCap.INTERNET), setOf(NetCap.TRANSPORT_WIFI))).isVpn)
    }

    @Test
    fun healthyCellularIsGreen() {
        val row = phone(cell())
        assertEquals(CheckStatus.OK, row.status)
        assertNull(row.fix)
    }

    @Test
    fun validatedButNotSuspendedFlagMissingIsTunnelCase() {
        val row = phone(cell(healthyCell - NetCap.NOT_SUSPENDED))
        assertEquals(CheckStatus.FAIL, row.status)
        assertEquals("suspended", row.code)
        assertNull("suspension is 'wait', no fix button", row.fix)
    }

    @Test
    fun captivePortalAndBlockedAreRedWithFixes() {
        val captive = phone(cell(healthyCell - NetCap.VALIDATED + NetCap.CAPTIVE_PORTAL))
        assertEquals(CheckStatus.FAIL, captive.status)
        assertEquals(FixAction.OPEN_SIGN_IN, captive.fix)

        val blocked = phone(cell(blocked = true))
        assertEquals(CheckStatus.FAIL, blocked.status)
        assertEquals(FixAction.ALLOW_BACKGROUND_DATA, blocked.fix)
        assertEquals("blocked", blocked.code)
    }

    @Test
    fun blockedWinsOverCaptiveAndSuspended() {
        val row = phone(cell(setOf(NetCap.INTERNET, NetCap.NOT_VPN, NetCap.CAPTIVE_PORTAL), blocked = true))
        assertEquals("blocked", row.code)
    }

    @Test
    fun notValidatedIsOnlyAWarning() {
        val row = phone(cell(healthyCell - NetCap.VALIDATED))
        assertEquals(CheckStatus.WARN, row.status)
        assertEquals("not_validated", row.code)
    }

    @Test
    fun hotspotNeedsCellularEvenIfWifiWorks() {
        val row = phone(null, wifi(), cellularRequired = true)
        assertEquals(CheckStatus.FAIL, row.status)
        assertEquals("no_cellular", row.code)
        assertEquals(FixAction.OPEN_INTERNET_SETTINGS, row.fix)
    }

    @Test
    fun usbModeCanUseValidatedWifi() {
        val row = phone(null, wifi(), cellularRequired = false)
        assertEquals(CheckStatus.OK, row.status)
    }

    @Test
    fun noNetworkAtAllIsRed() {
        assertEquals("no_network", phone(null, null, cellularRequired = false).code)
    }

    @Test
    fun notReadyIsUnknownNotRed() {
        val row = DoctorChecks.evaluatePhoneData(PhoneDataInputs(null, null, true, ready = false))
        assertEquals(CheckStatus.WARN, row.status)
    }

    @Test
    fun upstreamSelectionMirrorsService() {
        val c = cell()
        val w = wifi()
        assertSame(c, PhoneDataInputs(c, w, cellularRequired = true).upstream())
        assertSame("validated default wins in USB mode", w, PhoneDataInputs(c, w, cellularRequired = false).upstream())
        val unvalidatedWifi = wifi(healthyCell - NetCap.VALIDATED)
        assertSame("validated cellular beats unvalidated default", c, PhoneDataInputs(c, unvalidatedWifi, false).upstream())
        val vpn = UpstreamSnapshot.fromCaps(FakeCaps(setOf(NetCap.INTERNET, NetCap.VALIDATED), setOf(NetCap.TRANSPORT_VPN)))
        assertSame("a VPN default is never the upstream", c, PhoneDataInputs(c, vpn, false).upstream())
    }

    @Test
    fun transitionKeyIgnoresLinkDetails() {
        val a = cell(link = LinkInfo(hasIpv4 = true))
        val b = cell(link = LinkInfo(hasIpv4 = true, hasGlobalIpv6 = true))
        assertEquals(a.transitionKey(), b.transitionKey())
        assertTrue(a.transitionKey() != cell(healthyCell - NetCap.VALIDATED).transitionKey())
    }

    @Test
    fun describeMentionsXlat() {
        val s = cell(link = LinkInfo(hasIpv4 = true, hasGlobalIpv6 = true, nat64 = true))
        assertTrue(s.describe(), s.describe().contains("464XLAT"))
        assertTrue(s.describe().contains("IPv4+IPv6"))
    }
}
