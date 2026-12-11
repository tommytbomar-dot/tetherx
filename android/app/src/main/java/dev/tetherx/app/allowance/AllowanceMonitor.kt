package dev.tetherx.app.allowance

import java.time.ZoneId

/** Where threshold / pause alerts go (the Android notifier in production). */
interface AllowanceAlertSink {
    /** [threshold] null = guests were paused again without a new threshold. */
    fun post(threshold: Int?, status: AllowanceStatus, paused: Boolean)
    fun cancel()
}

/**
 * Drives the allowance tracker from TetherXService's existing 1 s stats scheduler.
 *
 * Threading contract: [tick], [requestEvaluation] and [resume] run ONLY on that scheduler thread
 * (the service enqueues them; the main thread never calls in), so the blocking official query
 * never touches the main thread and no lock is held while it runs. [flush] may also be called
 * from onDestroy; it only snapshots the thread-safe tracker and writes a small file.
 *
 * Cadence: record every tick (in-memory), evaluate every [EVAL_INTERVAL_MS] or on request,
 * query Android's count at most every [OFFICIAL_POLL_MS] (persisted, so restarts don't re-query),
 * persist at most every [SAVE_INTERVAL_MS].
 */
class AllowanceMonitor(
    private val loadTracker: () -> AllowanceTracker,
    private val planProvider: () -> AllowancePlan,
    private val official: OfficialUsageSource,
    private val alerts: AllowanceAlertSink,
    private val publish: (AllowanceStatus) -> Unit,
    private val saveSnapshot: (AllowanceSnapshot) -> Boolean,
    /** Called when the guest auto-pause decision changes (and once after the first evaluation). */
    private val onGuestPause: (Boolean) -> Unit,
    /** Current cycle key, for per-device cycle caps. */
    private val onCycleStart: (String) -> Unit = {},
    private val systemZone: () -> ZoneId = { ZoneId.systemDefault() },
    private val log: (String) -> Unit = {},
) {
    @Volatile private var tracker: AllowanceTracker? = null
    private var recordZone: ZoneId? = null
    private var lastEvalMs = 0L
    private var lastSaveMs = 0L
    private var pendingEval = true
    private var guestsPaused: Boolean? = null

    /** Latest decision (for the service's pause state). */
    val pausingGuests: Boolean get() = guestsPaused == true

    private fun tracker(): AllowanceTracker = tracker ?: loadTracker().also { tracker = it }

    /** Every stats tick. Byte counts are cellular bytes moved since the previous tick. */
    fun tick(usbBytes: Long, guestBytes: Long, nowMs: Long) {
        val t = tracker()
        if (usbBytes > 0L || guestBytes > 0L) {
            t.record(usbBytes, guestBytes, nowMs, recordZone ?: planProvider().zone(systemZone()))
        }
        if (pendingEval || nowMs - lastEvalMs >= EVAL_INTERVAL_MS || nowMs < lastEvalMs) evaluate(nowMs)
        if (t.dirty && (nowMs - lastSaveMs >= SAVE_INTERVAL_MS || nowMs < lastSaveMs)) flush(nowMs)
    }

    /** Plan edited, time zone / clock changed: evaluate on the next tick. */
    fun requestEvaluation() {
        pendingEval = true
    }

    /** "Resume for 1 hour" / "Resume for this cycle" from the notification or the app. */
    fun resume(forCycle: Boolean, nowMs: Long) {
        tracker().resume(forCycle, nowMs)
        alerts.cancel()
        evaluate(nowMs)
        flush(nowMs)
    }

    fun flush(nowMs: Long = System.currentTimeMillis()) {
        val t = tracker ?: return
        t.markClean()
        if (!saveSnapshot(t.snapshot())) log("allowance state not saved")
        lastSaveMs = nowMs
    }

    private fun evaluate(nowMs: Long) {
        pendingEval = false
        lastEvalMs = nowMs
        val t = tracker()
        val plan = planProvider()
        val zone = systemZone()
        val queried = plan.isTracking && maybeQueryOfficial(t, plan, nowMs, zone)
        val e = t.evaluate(plan, nowMs, zone)
        recordZone = plan.zone(zone)
        onCycleStart(e.status.cycleStart)
        publish(e.status)
        if (queried && e.status.officialAvailable && e.status.liveBytes > 0L &&
            e.status.officialBytes > e.status.liveBytes + e.status.liveBytes / 10
        ) {
            log("official count ${e.status.officialBytes} B is >10% above live ${e.status.liveBytes} B")
        }

        if (e.cycleReset) alerts.cancel()
        val wasPaused = guestsPaused
        if (e.alertThreshold != null) {
            alerts.post(e.alertThreshold, e.status, e.pauseGuests)
        } else if (e.pauseGuests && wasPaused == false) {
            // Paused again (e.g. the 1-hour resume ran out) without a new threshold.
            alerts.post(null, e.status, true)
        }
        if (wasPaused != e.pauseGuests) {
            guestsPaused = e.pauseGuests
            onGuestPause(e.pauseGuests)
        }
    }

    /** Queries Android's count if due. Returns true when a query was made. BLOCKING. */
    private fun maybeQueryOfficial(t: AllowanceTracker, plan: AllowancePlan, nowMs: Long, zone: ZoneId): Boolean {
        val last = t.lastOfficialAttemptMs()
        if (last != 0L && nowMs >= last && nowMs - last < OFFICIAL_POLL_MS) return false
        val cycle = t.currentCycle(plan, nowMs, zone)
        // Buckets are only returned when they lie entirely inside the range, so extend the end
        // past "now" to include the bucket in progress.
        val bytes = runCatching { official.queryBytes(cycle.startMs, nowMs + OFFICIAL_END_SLACK_MS) }.getOrNull()
        t.recordOfficial(cycle.key, bytes, nowMs)
        if (bytes == null) log("official usage unavailable; using TetherX's own counters")
        return true
    }

    companion object {
        const val EVAL_INTERVAL_MS = 30_000L
        const val SAVE_INTERVAL_MS = 60_000L
        const val OFFICIAL_POLL_MS = 15L * 60 * 1000
        const val OFFICIAL_END_SLACK_MS = 2L * 60 * 60 * 1000
    }
}
