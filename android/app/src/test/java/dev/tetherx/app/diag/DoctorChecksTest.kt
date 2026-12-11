package dev.tetherx.app.diag

import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.service.ServiceState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DoctorChecksTest {

    private fun row(id: CheckId, status: CheckStatus, code: String = "") = DoctorRow(id, status, "c", code = code)

    private fun report(vararg statuses: CheckStatus, finished: Boolean = true) = DoctorReport(
        rows = CheckId.entries.mapIndexed { i, id -> row(id, statuses.getOrElse(i) { CheckStatus.OK }) },
        startedAtMs = 1L,
        finishedAtMs = if (finished) 2L else 0L,
    )

    // --- ordering / root cause ---

    @Test
    fun rowsAreInDependencyOrder() {
        assertEquals(
            listOf("PHONE_DATA", "SERVICE", "LINK", "PROXY", "DNS", "IP_FAMILIES", "CLIENTS"),
            CheckId.entries.map { it.name },
        )
        assertEquals(CheckId.entries, DoctorReport.initial(0L).rows.map { it.id })
    }

    @Test
    fun firstRedRowIsRootCause() {
        val r = report(CheckStatus.OK, CheckStatus.WARN, CheckStatus.FAIL, CheckStatus.FAIL, CheckStatus.FAIL)
        assertEquals(CheckId.LINK, r.rootCause?.id)
        assertEquals(CheckStatus.FAIL, r.headline().first)
    }

    @Test
    fun skippedAndWarnRowsAreNeverRootCause() {
        val r = report(CheckStatus.WARN, CheckStatus.OK, CheckStatus.SKIPPED, CheckStatus.OK, CheckStatus.WARN)
        assertNull(r.rootCause)
        assertEquals(CheckStatus.WARN to "Working, with 2 warnings", r.headline())
    }

    @Test
    fun laterRedIsNotRootCauseWhileEarlierRowStillRunning() {
        val r = report(CheckStatus.OK, CheckStatus.OK, CheckStatus.OK, CheckStatus.RUNNING, CheckStatus.FAIL, finished = false)
        assertNull(r.rootCause)
        assertEquals(CheckStatus.RUNNING, r.headline().first)
        val done = r.with(row(CheckId.PROXY, CheckStatus.OK))
        assertEquals(CheckId.DNS, done.rootCause?.id)
    }

    @Test
    fun allGreenHeadline() {
        assertEquals(CheckStatus.OK to "Everything looks good", report().headline())
    }

    @Test
    fun withKeepsOrder() {
        val r = DoctorReport.initial(0L).with(row(CheckId.DNS, CheckStatus.OK))
        assertEquals(CheckId.entries, r.rows.map { it.id })
        assertEquals(CheckStatus.OK, r.row(CheckId.DNS)?.status)
    }

    // --- reconcile ---

    @Test
    fun unvalidatedPlusFailedFetchPromotesPhoneDataToRoot() {
        val rows = report().rows
            .map { if (it.id == CheckId.PHONE_DATA) it.copy(status = CheckStatus.WARN, code = "not_validated") else it }
            .map { if (it.id == CheckId.PROXY) it.copy(status = CheckStatus.FAIL, code = "upstream_timeout") else it }
        val fixed = DoctorReport(DoctorChecks.reconcile(rows), 1L, 2L)
        assertEquals(CheckId.PHONE_DATA, fixed.rootCause?.id)
        assertEquals("not_validated_confirmed", fixed.rootCause?.code)
    }

    @Test
    fun listenerFailureDoesNotBlamePhoneData() {
        val rows = report().rows
            .map { if (it.id == CheckId.PHONE_DATA) it.copy(status = CheckStatus.WARN, code = "not_validated") else it }
            .map { if (it.id == CheckId.PROXY) it.copy(status = CheckStatus.FAIL, code = "listener_down") else it }
        assertEquals(CheckId.PROXY, DoctorReport(DoctorChecks.reconcile(rows), 1L, 2L).rootCause?.id)
    }

    // --- service ---

    private val threadsOk = ThreadBudgetStatus(current = 300, threshold = 1_200, sampledAtMs = 1L)

    @Test
    fun serviceStates() {
        assertEquals(FixAction.START_SHARING, DoctorChecks.evaluateService(false, null, true, threadsOk, null, 0L).fix)
        assertEquals("starting", DoctorChecks.evaluateService(true, null, true, threadsOk, null, 0L).code)
        assertEquals("heartbeat_stale", DoctorChecks.evaluateService(true, 16_000L, true, threadsOk, null, 0L).code)
        // A few seconds' stall (e.g. a slow stats query) is not "stopped responding".
        assertEquals(CheckStatus.OK, DoctorChecks.evaluateService(true, 6_000L, true, threadsOk, null, 0L).status)
        assertEquals(CheckStatus.OK, DoctorChecks.evaluateService(true, 900L, true, threadsOk, null, 0L).status)
        assertEquals("battery_optimized", DoctorChecks.evaluateService(true, 900L, false, threadsOk, null, 0L).code)
    }

    @Test
    fun threadAlarmOutranksStallAndBattery() {
        val hot = threadsOk.copy(current = 1_500)
        val stall = StallEvent(atMs = 1_000L, durationMs = 3_100L, stack = "")
        assertEquals("threads_high", DoctorChecks.evaluateService(true, 500L, false, hot, stall, 2_000L).code)
        assertEquals("recent_stall", DoctorChecks.evaluateService(true, 500L, false, threadsOk, stall, 2_000L).code)
        val oldStall = stall.copy(atMs = 0L)
        assertEquals("battery_optimized", DoctorChecks.evaluateService(true, 500L, false, threadsOk, oldStall, 60 * 60_000L).code)
    }

    // --- link ---

    @Test
    fun linkStates() {
        assertEquals(CheckStatus.SKIPPED, DoctorChecks.evaluateLink(ServiceState(running = false)).status)
        assertEquals("no_link", DoctorChecks.evaluateLink(ServiceState(running = true)).code)
        val usb = DoctorChecks.evaluateLink(ServiceState(running = true, connected = true, transport = "adb", rttMs = 12.0))
        assertEquals(CheckStatus.OK, usb.status)
        assertTrue(usb.cause, usb.cause.contains("USB (ADB, 12 ms)"))
        val groupDown = DoctorChecks.evaluateLink(
            ServiceState(running = true, connected = true, transport = "adb", wifiDirectHotspotEnabled = true, wifiDirectActive = false),
        )
        assertEquals(FixAction.RECREATE_GROUP, groupDown.fix)
        val paused = DoctorChecks.evaluateLink(
            ServiceState(running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = true, hotspotPaused = true, wifiDirectClientCount = 1),
        )
        assertEquals(FixAction.RESUME_HOTSPOT, paused.fix)
        val lonely = DoctorChecks.evaluateLink(ServiceState(running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = true))
        assertEquals("no_clients", lonely.code)
        val busy = DoctorChecks.evaluateLink(
            ServiceState(running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = true, wifiDirectClientCount = 2),
        )
        assertEquals(CheckStatus.OK, busy.status)
        assertTrue(busy.cause.contains("2 devices joined"))
    }

    // --- proxy end-to-end ---

    @Test
    fun proxyEndToEnd() {
        val ok = HttpsOutcome(true, 204, 120L, endpoint = "connectivitycheck.gstatic.com")
        assertEquals(CheckStatus.OK, DoctorChecks.evaluateProxy(ok, null, null).status)
        assertEquals(CheckStatus.OK, DoctorChecks.evaluateProxy(ok, ListenerOutcome(true, true, 8282, 1081), null).status)

        val down = DoctorChecks.evaluateProxy(ok, ListenerOutcome(true, false, 8282, 1081), null)
        assertEquals(CheckStatus.FAIL, down.status)
        assertEquals(FixAction.RESTART_PROXY, down.fix)
        assertTrue(down.cause.contains("1081"))

        val dns = DoctorChecks.evaluateProxy(HttpsOutcome(false, error = ProbeError.DNS), null, null)
        assertEquals("upstream_dns", dns.code)
        val busy = DoctorChecks.evaluateProxy(HttpsOutcome(false, error = ProbeError.BUSY), null, null)
        assertEquals(CheckStatus.WARN, busy.status)
        val noNet = DoctorChecks.evaluateProxy(HttpsOutcome(false, error = ProbeError.NO_NETWORK), null, null)
        assertEquals(FixAction.OPEN_INTERNET_SETTINGS, noNet.fix)
    }

    @Test
    fun proxyRowMentionsPausedAutoRepair() {
        val ok = HttpsOutcome(true, 204, 120L)
        val heal = SelfHealStatus(watching = true, budgetUsed = 5, budgetMax = 5, pausedUntilMs = 1_000L)
        val row = DoctorChecks.evaluateProxy(ok, ListenerOutcome(false, true, 8282, 1081), heal)
        assertTrue(row.detail, row.detail.contains("Auto-repair paused"))
    }

    // --- DNS ---

    @Test
    fun dnsStates() {
        val good = listOf(DnsOutcome("a", true, 1, 1, 30L), DnsOutcome("b", true, 2, 0, 45L))
        assertEquals(CheckStatus.OK, DoctorChecks.evaluateDns(good, false).status)
        val partial = listOf(DnsOutcome("a", true, 1, 0, 30L), DnsOutcome("b", false, error = ProbeError.TIMEOUT))
        assertEquals("dns_partial", DoctorChecks.evaluateDns(partial, false).code)
        val dead = listOf(DnsOutcome("a", false, error = ProbeError.DNS), DnsOutcome("b", false, error = ProbeError.TIMEOUT))
        val deadRow = DoctorChecks.evaluateDns(dead, privateDnsStrict = true)
        assertEquals(CheckStatus.FAIL, deadRow.status)
        assertTrue(deadRow.nextStep.contains("Private DNS"))
        val hijack = listOf(DnsOutcome("a", true, 1, 0, 30L, privateAnswer = true), DnsOutcome("b", true, 1, 0, 30L))
        assertEquals("dns_private_answer", DoctorChecks.evaluateDns(hijack, false).code)
    }

    // --- IPv4 / IPv6 ---

    @Test
    fun ipFamilies() {
        val ok = FamilyOutcome(true, 40L)
        val bad = FamilyOutcome(false, error = ProbeError.TIMEOUT)
        assertEquals(CheckStatus.OK, DoctorChecks.evaluateIpFamilies(ok, ok, null).status)
        assertEquals("ipv4_only", DoctorChecks.evaluateIpFamilies(ok, bad, LinkInfo(hasIpv4 = true)).code)
        assertEquals("ipv6_broken", DoctorChecks.evaluateIpFamilies(ok, bad, LinkInfo(hasIpv4 = true, hasGlobalIpv6 = true)).code)
        val clat = DoctorChecks.evaluateIpFamilies(bad, ok, LinkInfo(hasGlobalIpv6 = true, nat64 = true))
        assertEquals("ipv4_broken", clat.code)
        assertTrue(clat.cause.contains("464XLAT"))
        assertEquals(CheckStatus.FAIL, DoctorChecks.evaluateIpFamilies(bad, bad, null).status)
    }

    // --- clients ---

    @Test
    fun clientTable() {
        val now = 1_000_000L
        val s = ServiceState(
            running = true,
            wifiDirectHotspotEnabled = true,
            wifiDirectActive = true,
            wifiDirectClientCount = 3,
            wifiDirectDevices = listOf(
                ProxyClientStats("192.168.49.20", 100, 10, 2, now),
                ProxyClientStats("192.168.49.21", 50, 5, 0, now - 10 * 60_000L),
                ProxyClientStats("192.168.49.22", 5, 5, 0, now - 1_000L),
            ),
            deviceProfiles = mapOf(
                "192.168.49.20" to DeviceProfile("192.168.49.20", name = "Laptop"),
                "192.168.49.22" to DeviceProfile("192.168.49.22", blocked = true),
            ),
        )
        val row = DoctorChecks.evaluateClients(s, now)
        assertEquals(CheckStatus.WARN, row.status)
        assertEquals(listOf("Active", "Not seen for 10 min", "Blocked by you"), row.clients.map { it.note })
        assertEquals("Laptop", row.clients[0].name)
    }

    @Test
    fun joinedButNotUsingProxy() {
        val s = ServiceState(running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = true, wifiDirectClientCount = 1)
        val row = DoctorChecks.evaluateClients(s, 0L)
        assertEquals("joined_not_using", row.code)
        assertTrue(row.nextStep.contains("192.168.49.1:8282"))
        assertEquals(CheckStatus.SKIPPED, DoctorChecks.evaluateClients(ServiceState(running = true), 0L).status)
    }
}
