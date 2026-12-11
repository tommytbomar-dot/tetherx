package dev.tetherx.app.allowance

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.LocalDate
import java.time.ZoneId
import java.time.ZonedDateTime

class CycleMathTest {

    private val utc = ZoneId.of("UTC")
    private fun d(s: String) = LocalDate.parse(s)
    private fun ms(iso: String, zone: ZoneId) = ZonedDateTime.of(java.time.LocalDateTime.parse(iso), zone).toInstant().toEpochMilli()

    @Test
    fun anchor31InFebruaryClampsToMonthEndAndRecovers() {
        // Non-leap 2027: Jan 31 -> Feb 28 -> Mar 31 -> Apr 30.
        assertEquals(d("2027-01-31"), CycleMath.cycleStartFor(d("2027-02-15"), 31))
        assertEquals(d("2027-02-28"), CycleMath.nextCycleStart(d("2027-01-31"), 31))
        assertEquals(d("2027-02-28"), CycleMath.cycleStartFor(d("2027-02-28"), 31))
        // A clamped start is followed by the real anchor, not by "start + 1 month" (Mar 28).
        assertEquals(d("2027-03-31"), CycleMath.nextCycleStart(d("2027-02-28"), 31))
        assertEquals(d("2027-02-28"), CycleMath.cycleStartFor(d("2027-03-30"), 31))
        assertEquals(d("2027-03-31"), CycleMath.cycleStartFor(d("2027-03-31"), 31))
        assertEquals(d("2027-04-30"), CycleMath.nextCycleStart(d("2027-03-31"), 31))
    }

    @Test
    fun leapYearFebruary() {
        // 2028 is a leap year: anchors 29..31 land on Feb 29.
        assertEquals(d("2028-02-29"), CycleMath.cycleStartFor(d("2028-02-29"), 31))
        assertEquals(d("2028-01-31"), CycleMath.cycleStartFor(d("2028-02-28"), 31))
        assertEquals(d("2028-02-29"), CycleMath.cycleStartFor(d("2028-03-01"), 29))
        assertEquals(d("2028-03-29"), CycleMath.nextCycleStart(d("2028-02-29"), 29))
        val c = CycleMath.cycleAt(ms("2028-03-10T12:00", utc), 30, utc)
        assertEquals(d("2028-02-29"), c.start)
        assertEquals(d("2028-03-30"), c.end)
        // Non-leap year: anchor 29 is clamped to Feb 28.
        assertEquals(d("2027-02-28"), CycleMath.cycleStartFor(d("2027-03-01"), 29))
    }

    @Test
    fun anchorBeforeTodayAndYearRollover() {
        val c = CycleMath.cycleAt(ms("2026-12-10T08:00", utc), 1, utc)
        assertEquals(d("2026-12-01"), c.start)
        assertEquals(d("2027-01-01"), c.end)
        assertEquals("2026-12-01", c.key)
        assertEquals(22, c.daysLeft(d("2026-12-10")))
        val jan = CycleMath.cycleAt(ms("2027-01-10T08:00", utc), 15, utc)
        assertEquals(d("2026-12-15"), jan.start)
        assertEquals(d("2027-01-15"), jan.end)
        assertEquals(1, jan.daysLeft(d("2027-01-14")))
        assertEquals(0, jan.daysLeft(d("2027-01-20")))
    }

    @Test
    fun boundariesAreLocalMidnightsAcrossDst() {
        val ny = ZoneId.of("America/New_York")
        // March 2027 contains the spring-forward (Mar 14): the cycle is 31 days minus 1 hour.
        val c = CycleMath.cycleAt(ms("2027-03-15T12:00", ny), 1, ny)
        assertEquals(ms("2027-03-01T00:00", ny), c.startMs)
        assertEquals(ms("2027-04-01T00:00", ny), c.endMs)
        assertEquals(31L * 24 * 3600 * 1000 - 3600 * 1000, c.endMs - c.startMs)
        assertTrue(c.contains(c.startMs))
        assertFalse(c.contains(c.endMs))
    }

    @Test
    fun missingMidnightResolvesToFirstValidInstant() {
        // Brazil's DST began at midnight on 2018-11-04: 00:00 did not exist, the day began at 01:00.
        val sp = ZoneId.of("America/Sao_Paulo")
        val c = CycleMath.cycleAt(ms("2018-11-10T12:00", sp), 4, sp)
        assertEquals(d("2018-11-04"), c.start)
        assertEquals(ZonedDateTime.parse("2018-11-04T01:00-02:00").toInstant().toEpochMilli(), c.startMs)
    }

    @Test
    fun sameInstantDiffersByZone() {
        val instant = ZonedDateTime.parse("2026-12-15T00:30+09:00[Asia/Tokyo]").toInstant().toEpochMilli()
        assertEquals(d("2026-12-15"), CycleMath.cycleAt(instant, 15, ZoneId.of("Asia/Tokyo")).start)
        assertEquals(d("2026-11-15"), CycleMath.cycleAt(instant, 15, ZoneId.of("America/Los_Angeles")).start)
    }

    @Test
    fun resolveNeverMovesBackwardsAfterTimeZoneChange() {
        val la = ZoneId.of("America/Los_Angeles")
        val instant = ZonedDateTime.parse("2026-12-15T00:30+09:00[Asia/Tokyo]").toInstant().toEpochMilli()
        val computed = CycleMath.cycleAt(instant, 15, la) // Nov 15 in LA
        val kept = CycleMath.resolve(d("2026-12-15"), 15, computed, 15, la)
        assertEquals(d("2026-12-15"), kept.cycle.start)
        assertEquals(d("2027-01-15"), kept.cycle.end)
        assertFalse(kept.reset)

        val later = CycleMath.cycleAt(ms("2027-01-15T00:01", la), 15, la)
        val rolled = CycleMath.resolve(d("2026-12-15"), 15, later, 15, la)
        assertEquals(d("2027-01-15"), rolled.cycle.start)
        assertTrue(rolled.reset)

        // The user changed the reset day: the new definition wins even if it starts earlier.
        val newAnchor = CycleMath.cycleAt(ms("2026-12-20T10:00", la), 1, la)
        val changed = CycleMath.resolve(d("2026-12-15"), 15, newAnchor, 1, la)
        assertEquals(d("2026-12-01"), changed.cycle.start)
        assertTrue(changed.reset)

        val first = CycleMath.resolve(null, 0, newAnchor, 1, la)
        assertEquals(d("2026-12-01"), first.cycle.start)
        assertFalse(first.reset)
    }

    @Test
    fun anchorIsClampedToValidRange() {
        assertEquals(d("2026-12-01"), CycleMath.cycleStartFor(d("2026-12-10"), 0))
        assertEquals(d("2026-11-30"), CycleMath.cycleStartFor(d("2026-12-10"), 99))
    }
}
