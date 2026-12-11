package dev.tetherx.app.allowance

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.LocalDate
import java.time.ZoneId
import java.time.ZonedDateTime
import java.util.Locale

class AllowanceMathTest {

    private val gb = AllowancePlan.BYTES_PER_GB
    private val day = 24L * 60 * 60 * 1000
    private val utc = ZoneId.of("UTC")

    @Test
    fun measuredIsMaxOfLiveAndOfficial() {
        assertEquals(10L, Measurement.measured(10L, 4L))
        assertEquals(12L, Measurement.measured(10L, 12L))
        assertEquals(10L, Measurement.measured(10L, null))
        assertEquals(10L, Measurement.measured(10L, -1L)) // unavailable
        assertEquals(0L, Measurement.measured(-5L, null))
    }

    @Test
    fun estimatedAppliesSeedThenCalibration() {
        assertEquals(10 * gb, Measurement.estimated(10 * gb, 8 * gb, 0L, 1.0))
        assertEquals(11 * gb, Measurement.estimated(8 * gb, 10 * gb, 0L, 1.1))
        // (max(5, 6) + 4) x 1.0
        assertEquals(10 * gb, Measurement.estimated(5 * gb, 6 * gb, 4 * gb, 1.0))
        // A stored ratio outside the clamp is clamped; NaN means uncalibrated.
        assertEquals((10 * gb * 1.25).toLong(), Measurement.estimated(10 * gb, null, 0L, 3.0))
        assertEquals(10 * gb, Measurement.estimated(10 * gb, null, 0L, Double.NaN))
        assertEquals(50.0, Measurement.percent(15 * gb, 30 * gb), 1e-9)
        assertEquals(0.0, Measurement.percent(15 * gb, 0L), 1e-9)
    }

    @Test
    fun calibrationRatio() {
        assertEquals(1.05, Calibration.ratioFor((10.5 * gb).toLong(), 10 * gb)!!, 1e-9)
        assertEquals(Calibration.MAX_RATIO, Calibration.ratioFor(20 * gb, 10 * gb)!!, 1e-9)
        assertEquals(Calibration.MIN_RATIO, Calibration.ratioFor(5 * gb, 10 * gb)!!, 1e-9)
        assertTrue(Calibration.wasClamped(20 * gb, 10 * gb))
        assertFalse(Calibration.wasClamped((10.5 * gb).toLong(), 10 * gb))
        assertNull("too little data", Calibration.ratioFor(gb, 100L * 1024 * 1024))
        assertNull(Calibration.ratioFor(0L, 10 * gb))
        assertEquals(1.0, Calibration.sanitize(-2.0), 1e-9)
        assertEquals(1.0, AllowancePlan(calibrationRatio = Double.POSITIVE_INFINITY).ratio, 1e-9)
    }

    @Test
    fun paceUsesRecentWindowWhenLongEnough() {
        // Recent window of 3 days with 3 GB -> 1 GB/day, regardless of the cycle average.
        assertEquals(gb.toDouble() / day, Forecast.pace(20 * gb, 10 * day, 3 * gb, 3 * day), 1e-6)
        // Window too short -> cycle average.
        assertEquals(2.0 * gb / day, Forecast.pace(20 * gb, 10 * day, 3 * gb, day), 1e-6)
        // First hour of the cycle: at least 6 h of elapsed time is assumed.
        assertEquals(gb.toDouble() / Forecast.MIN_ELAPSED_MS, Forecast.pace(gb, 60_000L, 0L, 0L), 1e-9)
        assertEquals(0.0, Forecast.pace(gb, 0L, 0L, 0L), 1e-9)
    }

    @Test
    fun forecastDateAndDaysBeforeReset() {
        val now = ZonedDateTime.parse("2026-12-10T12:00Z").toInstant().toEpochMilli()
        val cycle = CycleMath.cycleAt(now, 1, utc) // Dec 1 .. Jan 1
        // 20 of 30 GB used, 1 GB/day -> 10 more days -> Dec 20 12:00, 12 days before Jan 1.
        val f = Forecast.of(20 * gb, 30 * gb, now, cycle, utc, gb.toDouble() / day)
        assertEquals(Forecast.Kind.HITS_CAP, f.kind)
        assertEquals(LocalDate.parse("2026-12-20"), CycleMath.localDate(f.hitMs, utc))
        assertEquals(12, f.daysBeforeReset)
        assertEquals(
            "At this pace you'll reach 100% on Dec 20, 12 days before reset.",
            AllowanceText.forecast(f, cycle.end, utc, Locale.US),
        )
        // Slow pace: reset comes first.
        val safe = Forecast.of(20 * gb, 30 * gb, now, cycle, utc, 0.1 * gb / day)
        assertEquals(Forecast.Kind.SAFE, safe.kind)
        assertEquals(Forecast.Kind.REACHED, Forecast.of(30 * gb, 30 * gb, now, cycle, utc, 1.0).kind)
        assertEquals(Forecast.Kind.UNKNOWN, Forecast.of(1 * gb, 30 * gb, now, cycle, utc, 0.0).kind)
        assertEquals(Forecast.Kind.UNKNOWN, Forecast.of(1 * gb, 0L, now, cycle, utc, 1.0).kind)
        assertEquals("Allowance used up. Resets Jan 1.", AllowanceText.forecast(Forecast(Forecast.Kind.REACHED), cycle.end, utc, Locale.US))
    }

    @Test
    fun thresholdsFireOnceAndHighestWins() {
        val t = listOf(50, 75, 90, 100)
        var fired = emptySet<Int>()
        var d = AllowanceAlerts.evaluate(t, fired, 49.9)
        assertNull(d.fire)
        d = AllowanceAlerts.evaluate(t, d.fired, 50.0)
        assertEquals(50, d.fire)
        fired = d.fired
        d = AllowanceAlerts.evaluate(t, fired, 60.0)
        assertNull("already fired", d.fire)
        // Jump past 75 and 90 at once: announce 90 only, mark both.
        d = AllowanceAlerts.evaluate(t, d.fired, 95.0)
        assertEquals(90, d.fire)
        assertEquals(setOf(50, 75, 90), d.fired)
        d = AllowanceAlerts.evaluate(t, d.fired, 100.0)
        assertEquals(100, d.fire)
        assertNull(AllowanceAlerts.evaluate(t, d.fired, 130.0).fire)
        // Rearm after a plan edit: only thresholds still crossed stay fired.
        assertEquals(setOf(50), AllowanceAlerts.rearm(setOf(50, 75, 90), 60.0))
    }

    @Test
    fun autoPauseDecision() {
        val key = "2026-12-01"
        val now = 1_000_000L
        // Off by default, even far over the cap.
        val defaults = AllowancePlan(enabled = true, capBytes = 30 * gb)
        assertEquals(AutoPauseMode.OFF, AllowancePlan().autoPause)
        assertFalse(AllowancePause.shouldPause(defaults, 150.0, key, "", 0L, now))

        val on = defaults.copy(autoPause = AutoPauseMode.GUESTS)
        assertFalse(AllowancePause.shouldPause(on, 99.9, key, "", 0L, now))
        assertTrue(AllowancePause.shouldPause(on, 100.0, key, "", 0L, now))
        // Resume for 1 hour.
        assertFalse(AllowancePause.shouldPause(on, 120.0, key, "", now + 1, now))
        assertTrue(AllowancePause.shouldPause(on, 120.0, key, "", now, now))
        // Resume for this cycle; a later cycle pauses again.
        assertFalse(AllowancePause.shouldPause(on, 120.0, key, key, 0L, now))
        assertTrue(AllowancePause.shouldPause(on, 120.0, "2027-01-01", key, 0L, now))
        // Tracking disabled or no cap: never pauses.
        assertFalse(AllowancePause.shouldPause(on.copy(enabled = false), 200.0, key, "", 0L, now))
        assertFalse(AllowancePause.shouldPause(on.copy(capBytes = 0L), 200.0, key, "", 0L, now))
    }

    @Test
    fun planSanitizing() {
        val p = AllowancePlan(cycleAnchorDay = 40, thresholds = listOf(90, 0, 50, 50, 101, 75))
        assertEquals(31, p.anchorDay)
        assertEquals(listOf(50, 75, 90), p.activeThresholds)
        assertEquals(ZoneId.of("UTC"), AllowancePlan(timeZoneId = "Not/AZone").zone(ZoneId.of("UTC")))
        assertEquals(ZoneId.of("Asia/Tokyo"), AllowancePlan(timeZoneId = "Asia/Tokyo").zone(ZoneId.of("UTC")))
        val seeded = AllowancePlan(seedBytes = 5 * gb, seedCycleStart = "2026-12-01")
        assertEquals(5 * gb, seeded.seedFor("2026-12-01"))
        assertEquals(0L, seeded.seedFor("2027-01-01"))
        assertFalse(AllowancePlan(enabled = true).isTracking)
        assertEquals(0L, AllowancePlan.gbToBytes(-1.0))
    }

    @Test
    fun noticeText() {
        val s = status(used = 31 * gb, cap = 30 * gb, paused = true)
        val n = AllowanceNotices.content(100, s, paused = true, locale = Locale.US)
        assertEquals("Hotspot allowance used up", n.title)
        assertTrue(n.text, n.text.startsWith("31.0 GB of 30.0 GB · resets Jan 1."))
        assertTrue(n.text.contains("USB sharing to your computer keeps working"))
        assertTrue(n.resumeActions)
        val warn = AllowanceNotices.content(75, status(used = 23 * gb, cap = 30 * gb, paused = false), paused = false, locale = Locale.US)
        assertEquals("Hotspot allowance: 75% used", warn.title)
        assertFalse(warn.resumeActions)
        assertEquals("Hotspot allowance reached: guest devices paused", AllowanceNotices.content(null, s, true, Locale.US).title)
    }

    private fun status(used: Long, cap: Long, paused: Boolean) = AllowanceStatus(
        tracking = true, cycleStart = "2026-12-01", resetDate = "2027-01-01", resetMs = 0L, daysLeft = 21,
        capBytes = cap, usedBytes = used, measuredBytes = used, liveBytes = used, usbBytes = 0L, guestBytes = used,
        officialBytes = -1L, officialAtMs = 0L, seedBytes = 0L, ratio = 1.0, percent = used * 100.0 / cap,
        forecast = if (used >= cap) Forecast(Forecast.Kind.REACHED) else Forecast(Forecast.Kind.SAFE),
        guestsPaused = paused, autoPause = AutoPauseMode.GUESTS, resumeUntilMs = 0L, resumedForCycle = false,
        zoneId = "UTC",
    )
}
