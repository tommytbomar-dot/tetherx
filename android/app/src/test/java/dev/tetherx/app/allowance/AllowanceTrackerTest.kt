package dev.tetherx.app.allowance

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.ZoneId
import java.time.ZonedDateTime

class AllowanceTrackerTest {

    private val gb = AllowancePlan.BYTES_PER_GB
    private val utc = ZoneId.of("UTC")
    private fun at(iso: String) = ZonedDateTime.parse(iso).toInstant().toEpochMilli()
    private val plan = AllowancePlan(enabled = true, capBytes = 10 * gb, cycleAnchorDay = 1)

    @Test
    fun eachThresholdFiresOncePerCycleAndRearmsAfterReset() {
        val t = AllowanceTracker()
        val now = at("2026-12-10T10:00Z")
        t.record(0L, 5 * gb, now, utc)
        assertEquals(50, t.evaluate(plan, now, utc).alertThreshold)
        assertNull(t.evaluate(plan, now + 1000, utc).alertThreshold)
        t.record(3 * gb, 0L, now + 2000, utc)
        assertEquals(75, t.evaluate(plan, now + 3000, utc).alertThreshold)
        assertNull(t.evaluate(plan, now + 4000, utc).alertThreshold)

        // Survives a restart (persisted fired set): no repeat.
        val restored = AllowanceTracker(AllowanceStore.decodeSnapshot(AllowanceStore.encodeSnapshot(t.snapshot())))
        val e = restored.evaluate(plan, now + 5000, utc)
        assertNull(e.alertThreshold)
        assertEquals(8 * gb, e.status.usedBytes)
        assertEquals(3 * gb, e.status.usbBytes)
        assertEquals(5 * gb, e.status.guestBytes)

        // Next cycle: usage starts over and alerts are re-armed.
        val jan = at("2027-01-01T00:00:05Z")
        val reset = restored.evaluate(plan, jan, utc)
        assertTrue(reset.cycleReset)
        assertEquals("2027-01-01", reset.status.cycleStart)
        assertEquals(0L, reset.status.usedBytes)
        restored.record(0L, 6 * gb, jan + 1000, utc)
        assertEquals(50, restored.evaluate(plan, jan + 2000, utc).alertThreshold)
    }

    @Test
    fun displayedUsageIsMaxOfLiveAndOfficialTimesCalibration() {
        val t = AllowanceTracker()
        val now = at("2026-12-10T10:00Z")
        t.record(1 * gb, 1 * gb, now, utc)
        var s = t.evaluate(plan, now, utc).status
        assertEquals(2 * gb, s.usedBytes)
        assertFalse(s.officialAvailable)

        // Android counted more (headers, retransmits): it wins.
        t.recordOfficial(s.cycleStart, 3 * gb, now)
        s = t.evaluate(plan, now, utc).status
        assertEquals(3 * gb, s.measuredBytes)
        assertEquals(3 * gb, s.usedBytes)
        assertEquals(3 * gb, s.officialBytes)

        // A failed query keeps the last good figure for this cycle.
        t.recordOfficial(s.cycleStart, null, now + 1000)
        assertEquals(3 * gb, t.evaluate(plan, now + 1000, utc).status.officialBytes)

        val calibrated = plan.copy(calibrationRatio = 1.1, seedBytes = gb, seedCycleStart = s.cycleStart)
        s = t.evaluate(calibrated, now + 2000, utc).status
        assertEquals(Math.round(4 * gb * 1.1), s.usedBytes)
        assertEquals(gb, s.seedBytes)

        // An official figure from another cycle is ignored.
        val other = AllowanceTracker()
        other.record(0L, gb, now, utc)
        other.recordOfficial("2026-11-01", 9 * gb, now)
        assertEquals(gb, other.evaluate(plan, now, utc).status.usedBytes)
    }

    @Test
    fun timeZoneChangeDoesNotResetOrRefire() {
        val tokyo = ZoneId.of("Asia/Tokyo")
        val la = ZoneId.of("America/Los_Angeles")
        val p = plan.copy(cycleAnchorDay = 15)
        val t = AllowanceTracker()
        // 00:30 Dec 15 in Tokyo: a new cycle has just started there.
        val now = at("2026-12-15T00:30+09:00")
        t.record(0L, 6 * gb, now, tokyo)
        val e1 = t.evaluate(p, now, tokyo)
        assertEquals("2026-12-15", e1.status.cycleStart)
        assertEquals(50, e1.alertThreshold)

        // Fly to LA: it is Dec 14 there, but the cycle must not go back to Nov 15.
        val later = now + 60_000
        t.record(0L, gb, later, la)
        val e2 = t.evaluate(p, later, la)
        assertEquals("2026-12-15", e2.status.cycleStart)
        assertFalse(e2.cycleReset)
        assertNull(e2.alertThreshold)
        assertEquals(7 * gb, e2.status.usedBytes) // bytes recorded on "Dec 14" stay in this cycle
        assertEquals("2027-01-15", e2.status.resetDate)
    }

    @Test
    fun planEditRearmsOnlyThresholdsNoLongerCrossed() {
        val t = AllowanceTracker()
        val now = at("2026-12-10T10:00Z")
        t.record(0L, 9 * gb, now, utc)
        assertEquals(90, t.evaluate(plan, now, utc).alertThreshold)
        // Cap raised to 20 GB: 45% now; 50/75/90 armed again.
        val bigger = plan.copy(capBytes = 20 * gb)
        assertNull(t.evaluate(bigger, now + 1000, utc).alertThreshold)
        t.record(0L, 2 * gb, now + 2000, utc)
        assertEquals(50, t.evaluate(bigger, now + 3000, utc).alertThreshold)
    }

    @Test
    fun disabledPlanRecordsButNeverAlertsOrPauses() {
        val t = AllowanceTracker()
        val now = at("2026-12-10T10:00Z")
        val off = plan.copy(enabled = false, autoPause = AutoPauseMode.GUESTS)
        t.record(0L, 20 * gb, now, utc)
        val e = t.evaluate(off, now, utc)
        assertNull(e.alertThreshold)
        assertFalse(e.pauseGuests)
        assertEquals(20 * gb, e.status.liveBytes)
        // Turning it on mid-cycle uses what was already counted.
        val on = t.evaluate(off.copy(enabled = true), now + 1000, utc)
        assertEquals(100, on.alertThreshold)
        assertTrue(on.pauseGuests)
    }

    @Test
    fun resumeForHourAndForCycle() {
        val p = plan.copy(autoPause = AutoPauseMode.GUESTS)
        val t = AllowanceTracker()
        val now = at("2026-12-10T10:00Z")
        t.record(0L, 11 * gb, now, utc)
        assertTrue(t.evaluate(p, now, utc).pauseGuests)
        t.resume(forCycle = false, nowMs = now)
        assertFalse(t.evaluate(p, now + 59 * 60_000, utc).pauseGuests)
        assertTrue(t.evaluate(p, now + 61 * 60_000, utc).pauseGuests)
        t.resume(forCycle = true, nowMs = now + 62 * 60_000)
        val e = t.evaluate(p, now + 5 * 3_600_000, utc)
        assertFalse(e.pauseGuests)
        assertTrue(e.status.resumedForCycle)
    }

    @Test
    fun forecastFromPace() {
        val t = AllowanceTracker()
        // 10 days into a Dec 1 cycle, 1 GB/day on each of the last 7 days.
        for (d in 1..10) t.record(0L, gb, at("2026-12-%02dT12:00Z".format(d)), utc)
        val now = at("2026-12-10T23:59Z")
        val p = plan.copy(capBytes = 15 * gb)
        val f = t.evaluate(p, now, utc).status.forecast
        assertEquals(Forecast.Kind.HITS_CAP, f.kind)
        // 5 GB left at ~1 GB/day -> around Dec 15/16, i.e. ~16 days before Jan 1.
        assertTrue(f.daysBeforeReset in 15..17)
        assertEquals(Forecast.Kind.SAFE, t.evaluate(plan.copy(capBytes = 100 * gb), now, utc).status.forecast.kind)
    }

    @Test
    fun ledgerIsPruned() {
        val t = AllowanceTracker()
        t.record(0L, gb, at("2026-08-01T12:00Z"), utc)
        t.record(0L, gb, at("2026-12-09T12:00Z"), utc)
        t.evaluate(plan, at("2026-12-10T12:00Z"), utc)
        assertEquals(listOf("2026-12-09"), t.snapshot().days.map { it.day })
    }
}
