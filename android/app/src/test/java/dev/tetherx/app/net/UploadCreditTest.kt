package dev.tetherx.app.net

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class UploadCreditTest {
    private val ms = 1_000_000L

    @Test
    fun targetIsHundredMsOfDrainClamped() {
        assertEquals(UploadCredit.INITIAL_BYTES, UploadCredit.targetFor(0.0))
        // Pixel uplink 4.7 Mbit/s -> 59 KB per 100 ms -> floor 64 KiB.
        assertEquals(UploadCredit.MIN_BYTES, UploadCredit.targetFor(4.7e6 / 8))
        // T-Mobile median 14 Mbit/s -> 175 KB.
        assertEquals(175_000L, UploadCredit.targetFor(14e6 / 8))
        assertEquals(UploadCredit.MAX_BYTES, UploadCredit.targetFor(500e6 / 8))
    }

    @Test
    fun measuresDrainOnlyWhileBacklogged() {
        val c = UploadCredit()
        // App-limited: a lone write then idle; no sample.
        c.onWritten(1000, 0, 50 * ms, backlogged = false)
        assertEquals(0.0, c.rateBytesPerSec, 0.0)
        // Backlogged writes blocking on the socket at ~587 KB/s (4.7 Mbit/s).
        var t = 1_000 * ms
        repeat(30) {
            c.onWritten(8192, t, t + 8192L * 1_000_000_000L / 587_500, backlogged = true)
            t += 8192L * 1_000_000_000L / 587_500
        }
        assertTrue("rate ${c.rateBytesPerSec}", c.rateBytesPerSec in 500_000.0..700_000.0)
        assertEquals(UploadCredit.MIN_BYTES, c.targetBytes())
    }

    @Test
    fun grantsOnlyAsTheSocketDrainsAndNeverAboveTarget() {
        val c = UploadCredit(UploadCredit.INITIAL_BYTES)
        // Nothing consumed: the laptop already holds a full target of credit.
        assertEquals(0L, c.grantDue(force = true))
        // Small drain: below the quarter-target step, held unless the queue ran dry.
        c.consume(8 * 1024)
        assertEquals(0L, c.grantDue(force = false))
        assertEquals(8L * 1024, c.grantDue(force = true))
        // Big drain: tops back up to exactly the target.
        c.consume(100 * 1024)
        val g = c.grantDue(force = false)
        assertEquals(108L * 1024, g)
        c.onGranted(g)
        assertEquals(UploadCredit.INITIAL_BYTES, c.outstanding)
    }

    @Test
    fun slowLinkShrinksOutstandingCredit() {
        val c = UploadCredit(UploadCredit.INITIAL_BYTES)
        var t = 0L
        repeat(40) {
            val dt = 8192L * 1_000_000_000L / 587_500
            c.onWritten(8192, t, t + dt, backlogged = true)
            t += dt
            c.consume(8192)
            val g = c.grantDue(force = false)
            if (g > 0) c.onGranted(g)
        }
        assertTrue("outstanding ${c.outstanding}", c.outstanding <= UploadCredit.INITIAL_BYTES)
        // Once drained below the 64 KiB target, grants resume, capped at the target.
        repeat(40) { c.consume(8192); val g = c.grantDue(force = true); if (g > 0) c.onGranted(g) }
        assertEquals(UploadCredit.MIN_BYTES, c.outstanding)
    }
}
