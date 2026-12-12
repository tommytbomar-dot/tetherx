package dev.tetherx.app.net

/**
 * Upload credit (laptop -> phone -> cellular) for one TCP stream.
 *
 * The laptop may only send what the phone granted, so credit not yet written to the
 * cellular socket ([outstanding]) bounds the phone-side queue. Instead of a fixed window,
 * the phone keeps that bound near [TARGET_DELAY_MS] of the socket's measured drain rate
 * (clamped to [MIN_BYTES]..[MAX_BYTES]); the rest waits in the laptop's netstack, where
 * its fair queue is. Credit only grows back as the socket drains (no wire change: it is
 * the same TCP_WINDOW delta, just sized differently).
 *
 * [onWritten] runs on the stream's writer thread; [grantDue]/[onGranted]/[consume] under
 * the stream's window lock.
 */
class UploadCredit(initialWindow: Long = INITIAL_BYTES) {
    companion object {
        /** OPEN_ACK window, before any drain sample: ~150 ms at 14 Mbit/s. */
        const val INITIAL_BYTES = 256L * 1024
        const val MIN_BYTES = 64L * 1024
        const val MAX_BYTES = 1024L * 1024
        const val TARGET_DELAY_MS = 100L
        /** Smallest TCP_WINDOW worth a frame unless the queue ran dry. */
        const val MIN_GRANT_BYTES = 16L * 1024
        private const val SAMPLE_MIN_NS = 20_000_000L
        private const val SAMPLE_MAX_NS = 100_000_000L
        private const val SAMPLE_MIN_BYTES = 16L * 1024
        private const val EWMA_ALPHA = 0.25

        /** Phone queue bound for a drain rate (bytes/s; <= 0 = unknown). */
        fun targetFor(rateBytesPerSec: Double): Long {
            if (rateBytesPerSec <= 0.0) return INITIAL_BYTES
            val t = (rateBytesPerSec * TARGET_DELAY_MS / 1000.0).toLong()
            return t.coerceIn(MIN_BYTES, MAX_BYTES)
        }
    }

    /** Credit granted to the laptop and not yet written to the socket. */
    var outstanding: Long = initialWindow.coerceAtLeast(0L)
        private set

    /** EWMA socket drain rate while backlogged, bytes/s (0 = no sample yet). */
    @Volatile
    var rateBytesPerSec: Double = 0.0
        private set

    private var busyStartNs = -1L
    private var busyBytes = 0L

    fun targetBytes(): Long = targetFor(rateBytesPerSec)

    /**
     * One socket write of [n] bytes spanning [startNs]..[endNs]. Only time with a backlog
     * counts, so an idle or app-limited stream does not read as a slow socket.
     */
    fun onWritten(n: Long, startNs: Long, endNs: Long, backlogged: Boolean) {
        if (busyStartNs < 0L) busyStartNs = startNs
        busyBytes += n
        val elapsed = endNs - busyStartNs
        if (!backlogged) {
            if (elapsed >= SAMPLE_MIN_NS && busyBytes >= SAMPLE_MIN_BYTES) sample(busyBytes, elapsed)
            busyStartNs = -1L
            busyBytes = 0L
        } else if (elapsed >= SAMPLE_MAX_NS) {
            sample(busyBytes, elapsed)
            busyStartNs = endNs
            busyBytes = 0L
        }
    }

    private fun sample(bytes: Long, elapsedNs: Long) {
        val r = bytes * 1e9 / elapsedNs
        val prev = rateBytesPerSec
        rateBytesPerSec = if (prev <= 0.0) r else prev + EWMA_ALPHA * (r - prev)
    }

    /** [n] bytes left the phone queue into the socket. */
    fun consume(n: Long) {
        outstanding -= n
    }

    /**
     * Credit to grant now (0 = none): tops [outstanding] back up to the target, in steps of
     * at least a quarter target, or whatever is missing when [force] (queue ran dry).
     */
    fun grantDue(force: Boolean): Long {
        val target = targetBytes()
        val pending = target - outstanding
        if (pending <= 0L) return 0L
        val threshold = maxOf(target / 4, MIN_GRANT_BYTES)
        return if (pending >= threshold || force) pending else 0L
    }

    fun onGranted(delta: Long) {
        outstanding += delta
    }
}
