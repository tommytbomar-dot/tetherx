package dev.tetherx.app.allowance

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.ZoneId
import java.time.ZonedDateTime

class AllowanceMonitorTest {

    private val gb = AllowancePlan.BYTES_PER_GB
    private val utc = ZoneId.of("UTC")
    private val start = ZonedDateTime.parse("2026-12-10T10:00Z").toInstant().toEpochMilli()

    private class Sink : AllowanceAlertSink {
        val posts = mutableListOf<Pair<Int?, Boolean>>()
        var cancels = 0
        override fun post(threshold: Int?, status: AllowanceStatus, paused: Boolean) {
            posts += threshold to paused
        }
        override fun cancel() {
            cancels++
        }
    }

    private class Harness(var plan: AllowancePlan, val official: OfficialUsageSource) {
        val tracker = AllowanceTracker()
        val sink = Sink()
        val pauses = mutableListOf<Boolean>()
        var status: AllowanceStatus? = null
        var saves = 0
        var cycleKey = ""
        val monitor = AllowanceMonitor(
            loadTracker = { tracker },
            planProvider = { plan },
            official = official,
            alerts = sink,
            publish = { status = it },
            saveSnapshot = { saves++; true },
            onGuestPause = { pauses += it },
            onCycleStart = { cycleKey = it },
            systemZone = { ZoneId.of("UTC") },
            queryExecutor = { it.run() },
        )
    }

    @Test
    fun securityExceptionFallsBackToLiveCounters() {
        var calls = 0
        val h = Harness(AllowancePlan(enabled = true, capBytes = 10 * gb)) { _, _ ->
            calls++
            throw SecurityException("no access")
        }
        h.monitor.tick(gb, 2 * gb, start)
        val s = h.status!!
        assertFalse(s.officialAvailable)
        assertEquals(3 * gb, s.usedBytes)
        assertEquals(1, calls)
        assertEquals("2026-12-01", h.cycleKey)
        assertEquals(listOf(false), h.pauses) // initial decision reported once
    }

    @Test
    fun officialQueriedAtMostEvery15Minutes() {
        val ranges = mutableListOf<Pair<Long, Long>>()
        val h = Harness(AllowancePlan(enabled = true, capBytes = 10 * gb)) { s, e ->
            ranges += s to e
            4 * gb
        }
        // One tick per second for 20 minutes.
        for (i in 0 until 20 * 60) h.monitor.tick(0L, 0L, start + i * 1000L)
        assertEquals(2, ranges.size)
        val cycleStart = ZonedDateTime.parse("2026-12-01T00:00Z").toInstant().toEpochMilli()
        assertEquals(cycleStart, ranges[0].first)
        assertTrue("end extends past now", ranges[0].second > start)
        assertEquals(4 * gb, h.status!!.usedBytes) // official > live (0)
        assertTrue(h.saves >= 1)
    }

    @Test
    fun noQueriesWhilePlanIsOff() {
        var calls = 0
        val h = Harness(AllowancePlan()) { _, _ -> calls++; 0L }
        for (i in 0 until 100) h.monitor.tick(1000L, 0L, start + i * 1000L)
        assertEquals(0, calls)
        assertFalse(h.status!!.tracking)
        assertTrue(h.sink.posts.isEmpty())
    }

    @Test
    fun autoPauseOnlyWhenEnabledAndResumable() {
        val h = Harness(AllowancePlan(enabled = true, capBytes = 10 * gb)) { _, _ -> null }
        h.monitor.tick(0L, 11 * gb, start)
        // Auto-pause is off by default: alert only.
        assertEquals(listOf(false), h.pauses)
        assertEquals(listOf<Pair<Int?, Boolean>>(100 to false), h.sink.posts)

        h.plan = h.plan.copy(autoPause = AutoPauseMode.GUESTS)
        h.monitor.requestEvaluation()
        h.monitor.tick(0L, 0L, start + 1000)
        assertEquals(listOf(false, true), h.pauses)
        assertTrue(h.status!!.guestsPaused)
        // 100% was already announced; the pause itself gets a notice with the resume actions.
        assertEquals(listOf<Pair<Int?, Boolean>>(100 to false, null to true), h.sink.posts)

        h.monitor.resume(forCycle = false, nowMs = start + 2000)
        assertEquals(listOf(false, true, false), h.pauses)
        assertTrue("resume clears the pause alert", h.sink.cancels >= 1)

        // After the hour the guests are paused again, with a notification carrying the actions.
        h.monitor.tick(0L, 0L, start + 2000 + AllowancePause.RESUME_HOUR_MS + AllowanceMonitor.EVAL_INTERVAL_MS)
        assertEquals(listOf(false, true, false, true), h.pauses)
        assertEquals(null to true, h.sink.posts.last())

        h.monitor.resume(forCycle = true, nowMs = start + 3 * AllowancePause.RESUME_HOUR_MS)
        h.monitor.tick(0L, 0L, start + 5 * AllowancePause.RESUME_HOUR_MS)
        assertFalse(h.pauses.last())
    }

    @Test
    fun cycleResetCancelsAndRearms() {
        val h = Harness(AllowancePlan(enabled = true, capBytes = 10 * gb)) { _, _ -> null }
        h.monitor.tick(0L, 6 * gb, start)
        assertEquals(50, h.sink.posts.single().first)
        val jan = ZonedDateTime.parse("2027-01-01T00:00:10Z").toInstant().toEpochMilli()
        h.monitor.tick(0L, 0L, jan)
        assertEquals(1, h.sink.cancels)
        assertEquals("2027-01-01", h.cycleKey)
        h.monitor.tick(0L, 6 * gb, jan + AllowanceMonitor.EVAL_INTERVAL_MS)
        assertEquals(listOf<Int?>(50, 50), h.sink.posts.map { it.first })
        assertEquals(6 * gb, h.status!!.usedBytes)
    }
}
