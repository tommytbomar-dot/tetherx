package dev.tetherx.app.ui.allowance

import dev.tetherx.app.allowance.AllowancePlan
import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.ui.devices.CYCLE_CAP_OPTIONS_MB
import dev.tetherx.app.ui.devices.dailyCapLabel
import dev.tetherx.app.ui.devices.deviceBytesSince
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.ZoneId
import java.time.ZonedDateTime

class AllowanceModelsTest {

    private val gb = AllowancePlan.BYTES_PER_GB
    private val utc = ZoneId.of("UTC")

    @Test
    fun parsesGbInput() {
        assertEquals(30.0, parseGb("30")!!, 1e-9)
        assertEquals(30.5, parseGb(" 30,5 ")!!, 1e-9)
        assertNull(parseGb(""))
        assertNull(parseGb("abc"))
        assertNull(parseGb("-1"))
        assertNull(parseGb("0"))
        assertEquals("30", gbFieldText(30 * gb))
        assertEquals("12.5", gbFieldText((12.5 * gb).toLong()))
        assertEquals("", gbFieldText(0L))
    }

    @Test
    fun labels() {
        assertEquals("99%", percentLabel(99.97))
        assertEquals("0%", percentLabel(Double.NaN))
        assertEquals(1f, progressFraction(130.0))
        assertEquals(AllowanceLevel.WARN, allowanceLevel(75.0))
        assertEquals(AllowanceLevel.CRITICAL, allowanceLevel(90.0))
        assertEquals("50%, 75%, 90%, 100%", thresholdsLabel(AllowancePlan.DEFAULT_THRESHOLDS))
        assertEquals("No alerts", thresholdsLabel(emptyList()))
        assertEquals("Day 31 of each month (or the month's last day)", anchorLabel(31))
        assertNull(calibrationLabel(1.0))
        assertEquals("carrier calibration ×1.06", calibrationLabel(1.06))
        assertTrue(PRESETS_NOTE.startsWith("Check your plan"))
        assertEquals("10 GB", dailyCapLabel(CYCLE_CAP_OPTIONS_MB[3]))
    }

    @Test
    fun seedFollowsResetDayEdits() {
        val now = ZonedDateTime.parse("2026-12-10T12:00Z").toInstant().toEpochMilli()
        val plan = AllowancePlan(enabled = true, capBytes = 30 * gb, cycleAnchorDay = 1)
        val key = currentCycleKey(plan, now, utc)
        assertEquals("2026-12-01", key)
        val seeded = plan.copy(seedBytes = 4 * gb, seedCycleStart = key)
        assertEquals("4.0 GB (this cycle only)", seedLabel(seeded, now, utc))
        val moved = rekeySeed(seeded, seeded.copy(cycleAnchorDay = 5), now, utc)
        assertEquals("2026-12-05", moved.seedCycleStart)
        assertEquals(4 * gb, moved.seedFor("2026-12-05"))
        // No current seed: nothing to carry over.
        val stale = plan.copy(seedBytes = 4 * gb, seedCycleStart = "2026-11-01")
        assertEquals("None", seedLabel(stale, now, utc))
        assertEquals("2026-11-01", rekeySeed(stale, stale.copy(cycleAnchorDay = 5), now, utc).seedCycleStart)
    }

    @Test
    fun deviceCycleUsage() {
        val usage = listOf(
            DailyUsage("2026-11-30", "a", 100, 100),
            DailyUsage("2026-12-01", "a", 10, 5),
            DailyUsage("2026-12-09", "a", 1, 1),
            DailyUsage("2026-12-09", "b", 50, 50),
        )
        assertEquals(17L, deviceBytesSince(usage, "a", "2026-12-01"))
        assertEquals(0L, deviceBytesSince(usage, "a", ""))
    }
}
