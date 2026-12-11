package dev.tetherx.app.allowance

import java.time.Instant
import java.time.LocalDate
import java.time.YearMonth
import java.time.ZoneId
import java.time.temporal.ChronoUnit

/**
 * One billing cycle: from local midnight of [start] (inclusive) to local midnight of [end]
 * (exclusive; the reset day) in the zone it was computed for. [key] identifies the cycle in
 * persisted state; it is a local date, so it does not move when the zone's offset changes.
 */
data class BillingCycle(
    val start: LocalDate,
    val end: LocalDate,
    val startMs: Long,
    val endMs: Long,
) {
    val key: String get() = start.toString()

    /** Whole local days from [today] to the reset day (0 on/after the reset day). */
    fun daysLeft(today: LocalDate): Int = ChronoUnit.DAYS.between(today, end).coerceAtLeast(0L).toInt()

    fun contains(ms: Long): Boolean = ms in startMs until endMs
}

/**
 * Pure monthly-cycle math, modeled on `SubscriptionPlan.cycleIterator`: the cycle starts on
 * [anchorDay] each month, clamped to the last day of shorter months (anchor 31 -> Feb 28/29,
 * Apr 30), at local midnight in the plan's zone. Midnights that do not exist because of a DST
 * gap resolve to the first valid instant of that day (java.time `atStartOfDay`).
 */
object CycleMath {

    /** The anchor date inside [ym], clamped to the month's length. */
    fun anchorDateIn(ym: YearMonth, anchorDay: Int): LocalDate =
        ym.atDay(minOf(anchorDay.coerceIn(1, 31), ym.lengthOfMonth()))

    /** Start date of the cycle containing [today]. */
    fun cycleStartFor(today: LocalDate, anchorDay: Int): LocalDate {
        val ym = YearMonth.from(today)
        val thisMonth = anchorDateIn(ym, anchorDay)
        return if (!thisMonth.isAfter(today)) thisMonth else anchorDateIn(ym.minusMonths(1), anchorDay)
    }

    /**
     * Start of the cycle after the one starting on [start]. Computed from the month, not by
     * adding a month to [start], so a clamped start (Feb 28 for anchor 31) is followed by Mar 31.
     */
    fun nextCycleStart(start: LocalDate, anchorDay: Int): LocalDate =
        anchorDateIn(YearMonth.from(start).plusMonths(1), anchorDay)

    /** The cycle that begins on [start] (which should itself be an anchor date). */
    fun cycleStartingOn(start: LocalDate, anchorDay: Int, zone: ZoneId): BillingCycle {
        val end = nextCycleStart(start, anchorDay)
        return BillingCycle(start, end, startOfDayMs(start, zone), startOfDayMs(end, zone))
    }

    /** The cycle containing the instant [nowMs] in [zone]. */
    fun cycleAt(nowMs: Long, anchorDay: Int, zone: ZoneId): BillingCycle =
        cycleStartingOn(cycleStartFor(localDate(nowMs, zone), anchorDay), anchorDay, zone)

    fun localDate(ms: Long, zone: ZoneId): LocalDate = Instant.ofEpochMilli(ms).atZone(zone).toLocalDate()

    fun startOfDayMs(date: LocalDate, zone: ZoneId): Long = date.atStartOfDay(zone).toInstant().toEpochMilli()

    /**
     * Which cycle to use given the one already in persisted state ([storedStart], with the anchor
     * it was computed for) and the one computed from the clock now ([computed]).
     *
     * - Nothing stored, or the anchor day changed: use [computed].
     * - [computed] starts later: the cycle rolled over (reset).
     * - [computed] starts earlier: the clock or time zone moved backwards across the reset
     *   (e.g. flying west on reset day). Keep the stored cycle so usage and fired alerts are not
     *   resurrected from the previous cycle; it ends at its own end date.
     */
    fun resolve(
        storedStart: LocalDate?,
        storedAnchor: Int,
        computed: BillingCycle,
        anchorDay: Int,
        zone: ZoneId,
    ): Rollover {
        if (storedStart == null || storedAnchor != anchorDay) {
            return Rollover(computed, reset = storedStart != null && storedStart != computed.start)
        }
        return when {
            computed.start.isAfter(storedStart) -> Rollover(computed, reset = true)
            computed.start.isBefore(storedStart) -> Rollover(cycleStartingOn(storedStart, anchorDay, zone), reset = false)
            else -> Rollover(computed, reset = false)
        }
    }

    data class Rollover(val cycle: BillingCycle, val reset: Boolean)
}
