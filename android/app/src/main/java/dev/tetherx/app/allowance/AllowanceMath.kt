package dev.tetherx.app.allowance

import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.temporal.ChronoUnit
import java.util.Locale
import kotlin.math.roundToLong

/**
 * How usage is measured: TetherX's own byte counters ("live", instant) and Android's per-UID
 * mobile accounting ("official", hours of lag, includes headers/retransmits). The larger one
 * is used so the app never under-reports, then the carrier calibration is applied.
 */
object Measurement {

    /** max(live, official); a negative/absent official count means "unavailable". */
    fun measured(liveBytes: Long, officialBytes: Long?): Long =
        maxOf(liveBytes.coerceAtLeast(0L), officialBytes?.coerceAtLeast(0L) ?: 0L)

    /** Estimated carrier figure: (max(live, official) + seed) x calibration. */
    fun estimated(liveBytes: Long, officialBytes: Long?, seedBytes: Long, ratio: Double): Long {
        val base = measured(liveBytes, officialBytes) + seedBytes.coerceAtLeast(0L)
        return (base * Calibration.sanitize(ratio)).roundToLong().coerceAtLeast(0L)
    }

    fun percent(usedBytes: Long, capBytes: Long): Double =
        if (capBytes <= 0L) 0.0 else usedBytes.coerceAtLeast(0L) * 100.0 / capBytes
}

/** The "carrier says X GB" calibration. */
object Calibration {
    /** Carriers typically count a few percent more than in-app counters (headers, retransmits). */
    const val MIN_RATIO = 0.95
    const val MAX_RATIO = 1.25

    /** Below this much measured data a ratio is mostly noise. */
    const val MIN_MEASURED_BYTES = 256L * 1024L * 1024L

    fun sanitize(ratio: Double): Double =
        if (!ratio.isFinite() || ratio <= 0.0) 1.0 else ratio.coerceIn(MIN_RATIO, MAX_RATIO)

    /**
     * Ratio that makes TetherX's figure ([measuredBytes], seed included) match [carrierBytes],
     * clamped to [MIN_RATIO]..[MAX_RATIO]. Null when there is too little data to calibrate.
     */
    fun ratioFor(carrierBytes: Long, measuredBytes: Long): Double? {
        if (carrierBytes <= 0L || measuredBytes < MIN_MEASURED_BYTES) return null
        return sanitize(carrierBytes.toDouble() / measuredBytes.toDouble())
    }

    /** True when the carrier figure was outside the clamp (other traffic, or billing lag). */
    fun wasClamped(carrierBytes: Long, measuredBytes: Long): Boolean {
        if (carrierBytes <= 0L || measuredBytes <= 0L) return false
        val raw = carrierBytes.toDouble() / measuredBytes.toDouble()
        return raw < MIN_RATIO || raw > MAX_RATIO
    }
}

/** Projection of when the allowance runs out at the current pace. */
data class Forecast(
    val kind: Kind,
    /** When 100% is projected (only for [Kind.HITS_CAP]). */
    val hitMs: Long = 0L,
    /** Whole days between the projected date and the reset day (only for [Kind.HITS_CAP]). */
    val daysBeforeReset: Int = 0,
) {
    enum class Kind { UNKNOWN, REACHED, HITS_CAP, SAFE }

    companion object {
        val UNKNOWN = Forecast(Kind.UNKNOWN)

        /** Too little history to extrapolate from (first hours of a cycle). */
        const val MIN_ELAPSED_MS = 6L * 60 * 60 * 1000

        /** A recent window shorter than this falls back to the whole-cycle average. */
        const val MIN_RECENT_MS = 2L * 24 * 60 * 60 * 1000

        /** Recent-pace window (the design notes suggest 3-7 days). */
        const val RECENT_WINDOW_DAYS = 7L

        /**
         * Bytes per ms: the recent window's pace when it is long enough, otherwise the cycle
         * average. The cycle average uses at least [MIN_ELAPSED_MS] so one busy first hour does
         * not project a wild date.
         */
        fun pace(usedBytes: Long, elapsedMs: Long, recentBytes: Long, recentMs: Long): Double {
            if (recentMs >= MIN_RECENT_MS && recentBytes >= 0L) return recentBytes.toDouble() / recentMs
            if (elapsedMs <= 0L) return 0.0
            return usedBytes.coerceAtLeast(0L).toDouble() / maxOf(elapsedMs, MIN_ELAPSED_MS)
        }

        fun of(
            usedBytes: Long,
            capBytes: Long,
            nowMs: Long,
            cycle: BillingCycle,
            zone: ZoneId,
            bytesPerMs: Double,
        ): Forecast {
            if (capBytes <= 0L) return UNKNOWN
            if (usedBytes >= capBytes) return Forecast(Kind.REACHED)
            if (!bytesPerMs.isFinite() || bytesPerMs <= 0.0) return UNKNOWN
            val remainingMs = (capBytes - usedBytes) / bytesPerMs
            if (nowMs + remainingMs >= cycle.endMs) return Forecast(Kind.SAFE)
            val hitMs = nowMs + remainingMs.toLong()
            val hitDate = CycleMath.localDate(hitMs, zone)
            val days = ChronoUnit.DAYS.between(hitDate, cycle.end).coerceAtLeast(0L).toInt()
            return Forecast(Kind.HITS_CAP, hitMs, days)
        }
    }
}

/** User-facing text shared by the notification and the UI card. */
object AllowanceText {
    fun shortDate(date: LocalDate, locale: Locale = Locale.getDefault()): String =
        date.format(DateTimeFormatter.ofPattern("MMM d", locale))

    fun forecast(f: Forecast, resetDate: LocalDate, zone: ZoneId, locale: Locale = Locale.getDefault()): String =
        when (f.kind) {
            Forecast.Kind.REACHED -> "Allowance used up. Resets ${shortDate(resetDate, locale)}."
            Forecast.Kind.SAFE -> "At this pace you'll stay within your allowance this cycle."
            Forecast.Kind.UNKNOWN -> "Not enough data for a forecast yet."
            Forecast.Kind.HITS_CAP -> {
                val hit = shortDate(CycleMath.localDate(f.hitMs, zone), locale)
                val before = when (f.daysBeforeReset) {
                    0 -> "on reset day"
                    1 -> "1 day before reset"
                    else -> "${f.daysBeforeReset} days before reset"
                }
                "At this pace you'll reach 100% on $hit, $before."
            }
        }

    /** "12.3 GB" with one decimal under 100 GB (binary GB, matching the rest of the app). */
    fun gb(bytes: Long, locale: Locale = Locale.US): String {
        val gb = bytes.coerceAtLeast(0L).toDouble() / AllowancePlan.BYTES_PER_GB
        return if (gb >= 100.0) String.format(locale, "%.0f GB", gb) else String.format(locale, "%.1f GB", gb)
    }
}

/** Threshold-crossing detection. Each threshold fires once per cycle. */
object AllowanceAlerts {

    /** [fire]: the threshold to notify about now (the highest newly crossed), or null. */
    data class Decision(val fire: Int?, val fired: Set<Int>)

    /**
     * Thresholds crossed at [percent] that have not fired this cycle. When several are crossed
     * at once (seed entered, cap lowered) only the highest is announced; all are marked fired.
     */
    fun evaluate(thresholds: List<Int>, alreadyFired: Set<Int>, percent: Double): Decision {
        val crossed = thresholds.filter { percent >= it }
        val newly = crossed.filter { it !in alreadyFired }
        return Decision(newly.maxOrNull(), alreadyFired + crossed)
    }

    /** After a plan edit, thresholds no longer crossed are armed again; crossed ones stay fired. */
    fun rearm(alreadyFired: Set<Int>, percent: Double): Set<Int> = alreadyFired.filterTo(HashSet()) { percent >= it }
}

/** Whether guest traffic should be paused for the allowance. Pure. */
object AllowancePause {
    fun shouldPause(
        plan: AllowancePlan,
        percent: Double,
        cycleKey: String,
        resumedCycleKey: String,
        resumeUntilMs: Long,
        nowMs: Long,
    ): Boolean =
        plan.isTracking &&
            plan.autoPause == AutoPauseMode.GUESTS &&
            percent >= 100.0 &&
            resumedCycleKey != cycleKey &&
            nowMs >= resumeUntilMs

    const val RESUME_HOUR_MS: Long = 60L * 60 * 1000
}
