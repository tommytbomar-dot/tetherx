package dev.tetherx.app.net

import java.util.concurrent.ConcurrentHashMap

/**
 * Per-device token buckets, one for upload and one for download, shared by every TCP
 * stream and UDP flow of that device. The rate is passed on each call, so a changed
 * limit applies to live connections at once.
 *
 * TCP uses [acquire]: it reserves the bytes (the bucket may go into debt) and sleeps in
 * short slices until the debt is repaid, so N parallel streams share the rate fairly.
 * UDP uses [tryAcquire], which never waits: datagrams over the rate are dropped, which
 * games and calls handle better than added latency.
 */
class RateLimiter(private val nanoTime: () -> Long = System::nanoTime) {

    internal class Bucket(now: Long) {
        private var tokens = Double.NaN // NaN = start full on first use
        private var lastNs = now

        private fun refill(rate: Long, now: Long) {
            val burst = burstFor(rate).toDouble()
            tokens = if (tokens.isNaN()) burst else {
                val dt = (now - lastNs).coerceAtLeast(0L)
                minOf(burst, tokens + dt * rate / 1e9)
            }
            lastNs = now
        }

        /** Takes [bytes] (possibly into debt); returns nanos to wait before using them. */
        @Synchronized
        fun reserve(bytes: Int, rate: Long, now: Long): Long {
            refill(rate, now)
            tokens -= bytes
            return if (tokens >= 0) 0L else (-tokens * 1e9 / rate).toLong()
        }

        @Synchronized
        fun tryTake(bytes: Int, rate: Long, now: Long): Boolean {
            refill(rate, now)
            if (tokens <= 0) return false
            tokens -= bytes
            return true
        }
    }

    private val up = ConcurrentHashMap<String, Bucket>()
    private val down = ConcurrentHashMap<String, Bucket>()

    private fun bucket(key: String, upload: Boolean): Bucket =
        (if (upload) up else down).computeIfAbsent(key) { Bucket(nanoTime()) }

    /** Nanos the caller must wait before sending [bytes]; 0 when unlimited. */
    fun reserveNanos(key: String, upload: Boolean, bytes: Int, bytesPerSecond: Long): Long {
        if (bytesPerSecond <= 0L || bytes <= 0) return 0L
        return bucket(key, upload).reserve(bytes, bytesPerSecond, nanoTime())
    }

    /**
     * Blocks the calling (connection) thread until [bytes] fit the budget, sleeping in
     * slices of at most [SLICE_MS] and stopping early when [keepGoing] turns false.
     * Returns false if interrupted or told to stop.
     */
    fun acquire(
        key: String,
        upload: Boolean,
        bytes: Int,
        bytesPerSecond: Long,
        keepGoing: () -> Boolean = { true },
    ): Boolean {
        var waitNs = reserveNanos(key, upload, bytes, bytesPerSecond)
        if (waitNs <= 0L) return true
        val deadline = System.nanoTime() + waitNs
        while (waitNs > 0L) {
            if (!keepGoing()) return false
            val sliceMs = minOf(SLICE_MS, (waitNs + 999_999L) / 1_000_000L).coerceAtLeast(1L)
            try {
                Thread.sleep(sliceMs)
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                return false
            }
            waitNs = deadline - System.nanoTime()
        }
        return true
    }

    /** Non-blocking: true if [bytes] may be sent now (UDP). Always true when unlimited. */
    fun tryAcquire(key: String, upload: Boolean, bytes: Int, bytesPerSecond: Long): Boolean {
        if (bytesPerSecond <= 0L) return true
        return bucket(key, upload).tryTake(bytes, bytesPerSecond, nanoTime())
    }

    fun clear() {
        up.clear(); down.clear()
    }

    companion object {
        internal const val SLICE_MS = 50L
        private const val MIN_BURST = 4L * 1024
        private const val MAX_BURST = 256L * 1024

        /** Bucket depth: about 1/8 s of traffic, between 4 KB and 256 KB. */
        internal fun burstFor(rate: Long): Long = (rate / 8).coerceIn(MIN_BURST, MAX_BURST)

        /** Read size for a limited stream, so one read never covers more than ~1/20 s. */
        internal fun chunkFor(rate: Long, max: Int): Int =
            (rate / 20).coerceIn(1024L, max.toLong()).toInt()
    }
}
