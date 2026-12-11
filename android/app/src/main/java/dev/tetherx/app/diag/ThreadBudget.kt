package dev.tetherx.app.diag

import java.io.File

/** Latest thread-count sample plus what happened while it was over the threshold. */
data class ThreadBudgetStatus(
    val current: Int = 0,
    val peak: Int = 0,
    val threshold: Int = ThreadBudget.DEFAULT_THRESHOLD,
    val sampledAtMs: Long = 0L,
    /** Times the count crossed above [threshold]. */
    val overCount: Int = 0,
    val lastOverAtMs: Long = 0L,
) {
    val over: Boolean get() = current > threshold
}

/**
 * Thread-explosion tripwire (the December ANRs followed a climb to ~6,400 threads). Sampled
 * every 30 s on the service's existing stats ticker. [record] returns a warning line when the
 * count is over the threshold: on the upward crossing, then at most every [repeatWarnMs].
 */
class ThreadBudget(
    val threshold: Int = DEFAULT_THRESHOLD,
    private val repeatWarnMs: Long = 5 * 60_000L,
) {
    @Volatile var status: ThreadBudgetStatus = ThreadBudgetStatus(threshold = threshold)
        private set
    private var lastWarnMs = Long.MIN_VALUE / 2

    @Synchronized
    fun record(count: Int, nowMs: Long): String? {
        val prev = status
        val over = count > threshold
        val crossed = over && !prev.over
        status = prev.copy(
            current = count,
            peak = maxOf(prev.peak, count),
            sampledAtMs = nowMs,
            overCount = prev.overCount + if (crossed) 1 else 0,
            lastOverAtMs = if (over) nowMs else prev.lastOverAtMs,
        )
        if (!over) return null
        if (!crossed && nowMs - lastWarnMs < repeatWarnMs) return null
        lastWarnMs = nowMs
        return "thread count $count is over the budget of $threshold (peak ${status.peak})"
    }

    companion object {
        const val DEFAULT_THRESHOLD = 1_200
    }
}

/** Counts this process's threads: /proc/self/task sees native threads too; falls back to the JVM view. */
object ThreadCounter {
    fun count(taskDir: File = File("/proc/self/task")): Int =
        runCatching { taskDir.list()?.size }.getOrNull()?.takeIf { it > 0 } ?: Thread.activeCount()
}

/** A main-thread stall reported by [dev.tetherx.app.ui.MainThreadWatchdog]. */
data class StallEvent(val atMs: Long, val durationMs: Long, val stack: String)

/**
 * The few bytes Android keeps with the next process-exit record (setProcessStateSummary), so
 * an ANR or kill shows the state just before it. Android caps the blob at 128 bytes.
 */
object ProcessSummary {
    const val MAX_BYTES = 128

    fun build(
        threads: Int,
        connections: Int,
        session: Boolean,
        hotspot: Boolean,
        upstream: String,
        heals: Int,
    ): String {
        val up = upstream.filter { it.isLetterOrDigit() }.take(10).ifBlank { "none" }
        val s = "thr=$threads conn=$connections usb=${if (session) 1 else 0} hs=${if (hotspot) 1 else 0} up=$up heal=$heals"
        return sanitize(s)
    }

    /** Printable ASCII only, at most [MAX_BYTES] bytes. Also used when reading old summaries back. */
    fun sanitize(raw: String): String =
        raw.map { if (it.code in 0x20..0x7E) it else '?' }.joinToString("").take(MAX_BYTES)

    fun decode(bytes: ByteArray?): String =
        if (bytes == null || bytes.isEmpty()) "" else sanitize(String(bytes, Charsets.US_ASCII))
}
