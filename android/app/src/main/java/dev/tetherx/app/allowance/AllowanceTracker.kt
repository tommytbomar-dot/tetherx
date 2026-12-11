package dev.tetherx.app.allowance

import androidx.compose.runtime.Immutable
import kotlinx.serialization.Serializable
import java.time.LocalDate
import java.time.ZoneId
import java.util.TreeMap

/** Live bytes TetherX moved over cellular on one local day of the plan's zone. */
@Serializable
data class LedgerRow(val day: String, val usb: Long = 0L, val guests: Long = 0L)

/**
 * Persisted tracker state (`allowance_state.json`). Every field has a default so older files
 * decode; unknown fields are ignored.
 */
@Serializable
data class AllowanceSnapshot(
    val version: Int = 1,
    /** Current cycle key (start date). Blank until the first evaluation. */
    val cycleStart: String = "",
    /** Anchor day [cycleStart] was computed with (a changed anchor recomputes the cycle). */
    val cycleAnchor: Int = 0,
    /** Thresholds already announced in [cycleStart]. */
    val fired: List<Int> = emptyList(),
    /** [AllowancePlan.measureFingerprint] the fired set was computed under. */
    val fingerprint: String = "",
    /** "Resume for 1 hour": no auto-pause before this instant. */
    val resumeUntilMs: Long = 0L,
    /** "Resume for this cycle": no auto-pause while the cycle key equals this. */
    val resumedCycle: String = "",
    /** Cycle the official (NetworkStatsManager) figure belongs to. */
    val officialCycle: String = "",
    /** Official own-UID mobile bytes for [officialCycle]; -1 = unavailable. */
    val officialBytes: Long = -1L,
    val officialAtMs: Long = 0L,
    /** Last query attempt (success or not); throttles queries across restarts. */
    val officialAttemptMs: Long = 0L,
    val days: List<LedgerRow> = emptyList(),
)

/** Everything the UI card and the notification show. Equality-comparable for Compose skipping. */
@Immutable
data class AllowanceStatus(
    val tracking: Boolean,
    val cycleStart: String,
    /** Reset day (`yyyy-MM-dd`), i.e. the next cycle's start. */
    val resetDate: String,
    val resetMs: Long,
    val daysLeft: Int,
    val capBytes: Long,
    /** Displayed usage: (max(live, official) + seed) x calibration. */
    val usedBytes: Long,
    /** max(live, official), before seed and calibration. */
    val measuredBytes: Long,
    val liveBytes: Long,
    val usbBytes: Long,
    val guestBytes: Long,
    /** -1 when Android's count is unavailable (SecurityException, no data yet). */
    val officialBytes: Long,
    val officialAtMs: Long,
    val seedBytes: Long,
    val ratio: Double,
    val percent: Double,
    val forecast: Forecast,
    val guestsPaused: Boolean,
    val autoPause: AutoPauseMode,
    val resumeUntilMs: Long,
    val resumedForCycle: Boolean,
    val zoneId: String,
) {
    val officialAvailable: Boolean get() = officialBytes >= 0L
}

/** Result of one [AllowanceTracker.evaluate]. */
data class AllowanceEvaluation(
    val status: AllowanceStatus,
    /** Threshold to announce now (once per cycle), or null. */
    val alertThreshold: Int?,
    /** Guest traffic should be paused (auto-pause on, at 100%, not resumed). */
    val pauseGuests: Boolean,
    /** The cycle rolled over in this evaluation (alerts re-armed, cycle resumes cleared). */
    val cycleReset: Boolean,
)

/**
 * Stateful core of the allowance tracker: a per-day ledger of live cellular bytes (USB session +
 * guests), the latest official count, fired alerts and resume state, all for the current cycle.
 * Pure Kotlin (no Android types) and thread-safe; every method is cheap and never blocks on I/O.
 */
class AllowanceTracker(initial: AllowanceSnapshot = AllowanceSnapshot()) {

    private val lock = Any()
    /** day -> [usb, guests] */
    private val days = TreeMap<String, LongArray>()
    private var cycleStart: LocalDate? = null
    private var cycleAnchor = 0
    private var fired = HashSet<Int>()
    private var fingerprint = ""
    private var resumeUntilMs = 0L
    private var resumedCycle = ""
    private var officialCycle = ""
    private var officialBytes = -1L
    private var officialAtMs = 0L
    private var officialAttemptMs = 0L

    /** Changed since the last [markClean] (persist when true). */
    @Volatile
    var dirty: Boolean = false
        private set

    init {
        restore(initial)
    }

    private fun restore(s: AllowanceSnapshot) {
        cycleStart = s.cycleStart.takeIf { it.isNotBlank() }?.let { runCatching { LocalDate.parse(it) }.getOrNull() }
        cycleAnchor = s.cycleAnchor
        fired = s.fired.filterTo(HashSet()) { it in 1..100 }
        fingerprint = s.fingerprint
        resumeUntilMs = s.resumeUntilMs.coerceAtLeast(0L)
        resumedCycle = s.resumedCycle
        officialCycle = s.officialCycle
        officialBytes = s.officialBytes
        officialAtMs = s.officialAtMs
        officialAttemptMs = s.officialAttemptMs
        for (r in s.days) {
            if (!DAY_RE.matches(r.day)) continue
            val row = days.getOrPut(r.day) { LongArray(2) }
            row[0] += r.usb.coerceAtLeast(0L)
            row[1] += r.guests.coerceAtLeast(0L)
        }
    }

    /**
     * Adds live cellular bytes. [zone] is the plan's zone. Bytes recorded on a local day before
     * the current cycle (clock/zone moved backwards) stay in the current cycle.
     */
    fun record(usbBytes: Long, guestBytes: Long, atMs: Long, zone: ZoneId) {
        val usb = usbBytes.coerceAtLeast(0L)
        val guests = guestBytes.coerceAtLeast(0L)
        if (usb == 0L && guests == 0L) return
        synchronized(lock) {
            var day = CycleMath.localDate(atMs, zone)
            cycleStart?.let { if (day.isBefore(it)) day = it }
            val row = days.getOrPut(day.toString()) { LongArray(2) }
            row[0] += usb
            row[1] += guests
            dirty = true
        }
    }

    /** Stores an official count for [cycleKey]; null = query failed/unavailable. */
    fun recordOfficial(cycleKey: String, bytes: Long?, atMs: Long) {
        synchronized(lock) {
            officialAttemptMs = atMs
            if (bytes != null && bytes >= 0L) {
                officialCycle = cycleKey
                officialBytes = bytes
                officialAtMs = atMs
            } else if (officialCycle != cycleKey) {
                officialBytes = -1L
            }
            dirty = true
        }
    }

    fun lastOfficialAttemptMs(): Long = synchronized(lock) { officialAttemptMs }

    /** "Resume for 1 hour" ([forCycle] false) or "Resume for this cycle" ([forCycle] true). */
    fun resume(forCycle: Boolean, nowMs: Long) {
        synchronized(lock) {
            val key = cycleStart?.toString()
            if (forCycle && key != null) {
                resumedCycle = key
            } else {
                resumeUntilMs = nowMs + AllowancePause.RESUME_HOUR_MS
            }
            dirty = true
        }
    }

    /** The cycle [evaluate] would use now, without changing any state. */
    fun currentCycle(plan: AllowancePlan, nowMs: Long, systemZone: ZoneId): BillingCycle = synchronized(lock) {
        val zone = plan.zone(systemZone)
        val anchor = plan.anchorDay
        CycleMath.resolve(cycleStart, cycleAnchor, CycleMath.cycleAt(nowMs, anchor, zone), anchor, zone).cycle
    }

    /** Live bytes (usb, guests) recorded on days in [fromDay, toDayExclusive). */
    fun liveBytes(fromDay: String, toDayExclusive: String): Pair<Long, Long> = synchronized(lock) {
        var usb = 0L
        var guests = 0L
        for ((_, row) in days.subMap(fromDay, true, toDayExclusive, false)) {
            usb += row[0]
            guests += row[1]
        }
        usb to guests
    }

    /**
     * Rolls the cycle over if needed, updates fired alerts and decides the auto-pause.
     * [systemZone] is used when the plan has no fixed zone.
     */
    fun evaluate(plan: AllowancePlan, nowMs: Long, systemZone: ZoneId): AllowanceEvaluation = synchronized(lock) {
        val zone = plan.zone(systemZone)
        val anchor = plan.anchorDay
        val computed = CycleMath.cycleAt(nowMs, anchor, zone)
        val roll = CycleMath.resolve(cycleStart, cycleAnchor, computed, anchor, zone)
        val cycle = roll.cycle
        val key = cycle.key
        if (roll.reset) {
            fired.clear()
            resumeUntilMs = 0L
            resumedCycle = ""
        }
        if (cycleStart != cycle.start || cycleAnchor != anchor) {
            cycleStart = cycle.start
            cycleAnchor = anchor
            dirty = true
        }
        pruneLocked(CycleMath.localDate(nowMs, zone))

        var usb = 0L
        var guests = 0L
        for ((_, row) in days.subMap(key, true, cycle.end.toString(), false)) {
            usb += row[0]
            guests += row[1]
        }
        val live = usb + guests
        val official = if (officialCycle == key && officialBytes >= 0L) officialBytes else null
        val seed = plan.seedFor(key)
        val ratio = plan.ratio
        val measured = Measurement.measured(live, official)
        val used = Measurement.estimated(live, official, seed, ratio)
        val cap = plan.capBytes.coerceAtLeast(0L)
        val pct = Measurement.percent(used, cap)

        val fp = plan.measureFingerprint()
        if (fp != fingerprint) {
            if (fingerprint.isNotEmpty()) fired = HashSet(AllowanceAlerts.rearm(fired, pct))
            fingerprint = fp
            dirty = true
        }
        var alert: Int? = null
        if (plan.isTracking) {
            val d = AllowanceAlerts.evaluate(plan.activeThresholds, fired, pct)
            if (d.fired != fired) {
                fired = HashSet(d.fired)
                dirty = true
            }
            alert = d.fire
        }

        val pause = AllowancePause.shouldPause(plan, pct, key, resumedCycle, resumeUntilMs, nowMs)

        val forecast = if (plan.isTracking) {
            val elapsed = nowMs - cycle.startMs
            val today = CycleMath.localDate(nowMs, zone)
            val windowStart = today.minusDays(Forecast.RECENT_WINDOW_DAYS - 1)
            val (recentBytes, recentMs) = if (elapsed >= Forecast.RECENT_WINDOW_DAYS * DAY_MS && windowStart.isAfter(cycle.start)) {
                var recentLive = 0L
                for ((_, row) in days.subMap(windowStart.toString(), true, cycle.end.toString(), false)) {
                    recentLive += row[0] + row[1]
                }
                // Scale the live pace the same way the total is scaled (official surplus, calibration).
                val k = ratio * (if (live > 0L && measured > live) measured.toDouble() / live else 1.0)
                (recentLive * k).toLong() to (nowMs - CycleMath.startOfDayMs(windowStart, zone))
            } else {
                0L to 0L
            }
            Forecast.of(used, cap, nowMs, cycle, zone, Forecast.pace(used, elapsed, recentBytes, recentMs))
        } else {
            Forecast.UNKNOWN
        }

        val status = AllowanceStatus(
            tracking = plan.isTracking,
            cycleStart = key,
            resetDate = cycle.end.toString(),
            resetMs = cycle.endMs,
            daysLeft = cycle.daysLeft(CycleMath.localDate(nowMs, zone)),
            capBytes = cap,
            usedBytes = used,
            measuredBytes = measured,
            liveBytes = live,
            usbBytes = usb,
            guestBytes = guests,
            officialBytes = official ?: -1L,
            officialAtMs = if (official != null) officialAtMs else 0L,
            seedBytes = seed,
            ratio = ratio,
            percent = pct,
            forecast = forecast,
            guestsPaused = pause,
            autoPause = plan.autoPause,
            resumeUntilMs = if (resumeUntilMs > nowMs) resumeUntilMs else 0L,
            resumedForCycle = resumedCycle == key,
            zoneId = zone.id,
        )
        AllowanceEvaluation(status, alert, pause, roll.reset)
    }

    fun snapshot(): AllowanceSnapshot = synchronized(lock) {
        AllowanceSnapshot(
            cycleStart = cycleStart?.toString().orEmpty(),
            cycleAnchor = cycleAnchor,
            fired = fired.sorted(),
            fingerprint = fingerprint,
            resumeUntilMs = resumeUntilMs,
            resumedCycle = resumedCycle,
            officialCycle = officialCycle,
            officialBytes = officialBytes,
            officialAtMs = officialAtMs,
            officialAttemptMs = officialAttemptMs,
            days = days.map { (d, r) -> LedgerRow(d, r[0], r[1]) },
        )
    }

    fun markClean() {
        dirty = false
    }

    private fun pruneLocked(today: LocalDate) {
        val cutoff = today.minusDays(RETAIN_DAYS - 1).toString()
        val old = days.headMap(cutoff, false)
        if (old.isNotEmpty()) {
            old.clear()
            dirty = true
        }
    }

    companion object {
        /** Two cycles of daily rows (current + previous). */
        const val RETAIN_DAYS = 62L
        private const val DAY_MS = 24L * 60 * 60 * 1000
        private val DAY_RE = Regex("""\d{4}-\d{2}-\d{2}""")
    }
}
