package dev.tetherx.app.net

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.concurrent.thread

class RateLimiterTest {
    @Test
    fun unlimitedNeverWaits() {
        val rl = RateLimiter()
        assertEquals(0L, rl.reserveNanos("a", true, 1_000_000, 0L))
        assertTrue(rl.tryAcquire("a", true, 1_000_000, 0L))
    }

    @Test
    fun simulatedClockMatchesRate() {
        var now = 0L
        val rl = RateLimiter { now }
        val rate = 100_000L
        var sent = 0L
        // Send as fast as the bucket allows for 10 simulated seconds.
        while (now < 10_000_000_000L) {
            val wait = rl.reserveNanos("dev", false, 4096, rate)
            now += wait
            sent += 4096
        }
        val expected = rate * 10 + RateLimiter.burstFor(rate)
        assertTrue("sent=$sent expected~$expected", kotlin.math.abs(sent - expected) < expected * 0.05)
    }

    @Test
    fun realTimeAccuracyWithinTwentyPercentAcrossParallelStreams() {
        val rl = RateLimiter()
        val rate = 200_000L
        val total = 400_000
        val streams = 4
        val chunk = RateLimiter.chunkFor(rate, 64 * 1024)
        val t0 = System.nanoTime()
        (1..streams).map {
            thread {
                var left = total / streams
                while (left > 0) {
                    val n = minOf(chunk, left)
                    rl.acquire("dev", true, n, rate)
                    left -= n
                }
            }
        }.forEach { it.join() }
        val secs = (System.nanoTime() - t0) / 1e9
        val expected = (total - RateLimiter.burstFor(rate)).toDouble() / rate
        assertTrue("took $secs s, expected ~$expected s", secs > expected * 0.8 && secs < expected * 1.2)
    }

    @Test
    fun directionsAndDevicesAreIndependent() {
        var now = 0L
        val rl = RateLimiter { now }
        val rate = 10_000L
        assertTrue(rl.reserveNanos("a", true, 50_000, rate) > 0)
        assertEquals(0L, rl.reserveNanos("a", false, 1_000, rate))
        assertEquals(0L, rl.reserveNanos("b", true, 1_000, rate))
    }

    @Test
    fun udpDropsAboveRate() {
        var now = 0L
        val rl = RateLimiter { now }
        val rate = 10_000L
        var passed = 0
        repeat(100) { if (rl.tryAcquire("a", true, 1_000, rate)) passed++ }
        assertTrue("passed=$passed", passed in 4..6) // burst of 4 KB plus one into debt
        now += 1_000_000_000L
        var later = 0
        repeat(100) { if (rl.tryAcquire("a", true, 1_000, rate)) later++ }
        assertTrue("later=$later", later in 4..11)
    }

    @Test
    fun acquireStopsWhenToldTo() {
        val rl = RateLimiter()
        rl.reserveNanos("a", true, 10_000_000, 1_000L) // deep debt
        val t0 = System.nanoTime()
        assertFalse(rl.acquire("a", true, 1, 1_000L) { false })
        assertTrue(System.nanoTime() - t0 < 500_000_000L)
    }
}
