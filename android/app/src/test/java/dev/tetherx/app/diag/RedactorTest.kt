package dev.tetherx.app.diag

import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.service.ServiceState
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

class RedactorTest {

    @get:Rule val tmp = TemporaryFolder()

    private val r = Redactor("test-salt")

    @Before
    fun setUp() {
        DiagLog.clearForTest()
        DiagLog.persist = null
    }

    @After
    fun tearDown() {
        DiagLog.clearForTest()
        DiagLog.persist = null
    }

    @Test
    fun hashesClientIpsButKeepsGateway() {
        val out = r.redact("client 192.168.49.23 via gateway 192.168.49.1 and 10.0.0.5:443")
        assertTrue(out, out.contains("192.168.49.1 "))
        assertFalse(out.contains("192.168.49.23"))
        assertFalse(out.contains("10.0.0.5"))
        assertTrue(out.contains("ip#" + r.hash("192.168.49.23")))
        assertTrue("port survives", out.contains(":443"))
    }

    @Test
    fun hashesAreStablePerSaltAndDifferAcrossSalts() {
        assertEquals(r.redact("a 1.2.3.4"), r.redact("a 1.2.3.4"))
        assertNotEquals(r.redact("a 1.2.3.4"), Redactor("other").redact("a 1.2.3.4"))
        assertEquals(8, r.hash("x").length)
    }

    @Test
    fun hashesMacsInEitherSeparatorStyle() {
        val out = r.redact("peer AA:BB:CC:DD:EE:FF and aa-bb-cc-dd-ee-ff")
        assertFalse(out, out.contains("AA:BB") || out.contains("aa-bb"))
        val h = r.hash("aa:bb:cc:dd:ee:ff")
        assertEquals("same device, same id", 2, Regex("mac#$h").findAll(out).count())
    }

    @Test
    fun hashesIpv6IncludingScopedAndMappedForms() {
        val out = r.redact("up 2606:4700:4700::1111 ll fe80::1%p2p0 full 2001:db8:0:0:0:0:0:1 mapped ::ffff:203.0.113.9 lo ::1")
        assertFalse(out, out.contains("2606:4700"))
        assertFalse(out.contains("fe80::1"))
        assertFalse(out.contains("2001:db8"))
        assertFalse(out.contains("203.0.113.9"))
        assertFalse("no partial IPv4 tail leaks", out.contains("113.9"))
        assertTrue("loopback kept", out.endsWith("lo ::1"))
    }

    @Test
    fun dropsUrls() {
        val out = r.redact("GET https://example.com/path?q=secret then http://192.168.49.1:8282/proxy.pac ok")
        assertEquals("GET <url> then <url> ok", out)
    }

    @Test
    fun leavesTimesStackFramesAndCodeAlone() {
        val text = "12-10 14:02:33.123 at dev.tetherx.app.service.TetherXService.onCreate(TetherXService.kt:761) " +
            "Foo::bar held by thread 42 sysTid=1234 0x7b4c"
        assertEquals(text, r.redact(text))
    }

    @Test
    fun ipv6ValidatorRejectsLookalikes() {
        assertFalse(Redactor.looksLikeIpv6("14:02:33"))
        assertFalse(Redactor.looksLikeIpv6("::"))
        assertFalse(Redactor.looksLikeIpv6("1:2:3:4:5:6:7:8:9"))
        assertTrue(Redactor.looksLikeIpv6("fd7e:7e40::10"))
        assertTrue(Redactor.looksLikeIpv6("1:2:3:4:5:6:7:8"))
    }

    // --- log ring ---

    @Test
    fun ringKeepsNewestLines() {
        val ring = RingLog(capacity = 3)
        (1..5).forEach { ring.add("l$it") }
        assertEquals(listOf("l3", "l4", "l5"), ring.snapshot())
        ring.add("x".repeat(5_000))
        assertTrue(ring.snapshot().last().length <= 1_001)
    }

    @Test
    fun diagLogRedactsAtWriteTimeAndPersistsWarningsOnly() {
        DiagLog.redactor = r
        val persisted = mutableListOf<String>()
        DiagLog.persist = { persisted.add(it) }
        DiagLog.record('I', "T", "client 192.168.49.50 opened https://example.com/x")
        DiagLog.record('W', "T", "two\nlines", IllegalStateException("bad 10.1.2.3"))
        val lines = DiagLog.lines()
        assertEquals(3, lines.size)
        assertFalse(lines.joinToString().contains("192.168.49.50"))
        assertFalse(lines.joinToString().contains("example.com"))
        assertFalse(lines.joinToString().contains("10.1.2.3"))
        assertTrue(lines[2].startsWith("    "))
        assertEquals(1, persisted.size)
        assertFalse(persisted[0].contains('\n'))
    }

    @Test
    fun diagLogIsBoundedTo500Lines() {
        repeat(700) { DiagLog.record('I', "T", "n$it") }
        val lines = DiagLog.lines()
        assertEquals(RingLog.DEFAULT_CAPACITY, lines.size)
        assertTrue(lines.last().endsWith("n699"))
    }

    @Test
    fun eventFileRotates() {
        val f = File(tmp.newFolder(), "events.log")
        val ev = EventFile(f, maxBytes = 100)
        repeat(20) { ev.append("line-$it-" + "x".repeat(20)) }
        assertTrue(File(f.parentFile, "events.log.1").isFile)
        assertTrue(f.length() < 200)
        assertTrue(ev.tail(3).last().startsWith("line-19"))
    }

    // --- thread budget ---

    @Test
    fun threadBudgetWarnsOnCrossingThenRateLimits() {
        val b = ThreadBudget(threshold = 1_200, repeatWarnMs = 300_000L)
        assertNull(b.record(800, 0L))
        assertTrue(b.record(1_300, 30_000L)!!.contains("1300"))
        assertNull("still over, warned recently", b.record(1_350, 60_000L))
        assertTrue(b.record(1_400, 400_000L) != null)
        assertNull(b.record(900, 430_000L))
        assertTrue("new crossing warns again", b.record(1_250, 460_000L) != null)
        val s = b.status
        assertEquals(1_400, s.peak)
        assertEquals(2, s.overCount)
        assertEquals(460_000L, s.lastOverAtMs)
    }

    @Test
    fun threadCounterFallsBackWhenProcIsMissing() {
        assertTrue(ThreadCounter.count(File(tmp.root, "nope")) > 0)
        val fake = tmp.newFolder("task")
        repeat(3) { File(fake, "$it").mkdir() }
        assertEquals(3, ThreadCounter.count(fake))
    }

    // --- report ---

    @Test
    fun reportHasNoSecretsAndHashesClients() {
        val state = ServiceState(
            running = true,
            wifiDirectHotspotEnabled = true,
            wifiDirectActive = true,
            wifiDirectSsid = "DIRECT-TX-Secret",
            wifiDirectPassphrase = "hunter2pass",
            wifiDirectClientCount = 1,
            wifiDirectDevices = listOf(ProxyClientStats("192.168.49.77", 10, 10, 1, 0L)),
        )
        val rows = listOf(
            DoctorChecks.evaluateLink(state),
            DoctorChecks.evaluateClients(state, 0L),
        )
        val report = DoctorReport(DoctorReport.initial(0L).rows.map { row -> rows.firstOrNull { it.id == row.id } ?: row }, 0L, 1L)
        val text = ReportBuilder.build(
            ReportInput(
                generatedAtMs = 0L,
                appVersion = "1.0.0",
                androidVersion = "16 (API 36)",
                device = "Google Pixel",
                report = report,
                exits = emptyList(),
                logLines = listOf("01-01 00:00:00.000 W/T: visited https://bank.example/login from 192.168.49.77"),
            ),
            r,
        )
        assertFalse(text.contains("hunter2pass"))
        assertFalse(text.contains("DIRECT-TX-Secret"))
        assertFalse(text.contains("192.168.49.77"))
        assertFalse(text.contains("bank.example"))
        assertTrue(text.contains("ip#" + r.hash("192.168.49.77")))
        assertTrue(text.contains("Connected devices"))
    }
}
