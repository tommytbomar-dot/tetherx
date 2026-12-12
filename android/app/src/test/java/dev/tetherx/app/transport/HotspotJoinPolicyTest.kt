package dev.tetherx.app.transport

import dev.tetherx.app.transport.HotspotJoinPolicy.Conditions
import dev.tetherx.app.transport.HotspotJoinPolicy.Phase
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class HotspotJoinPolicyTest {
    private val wifiOn = Conditions(wifiEnabled = true)

    @Test
    fun backoffIsFastFirstThenEvery30sForever() {
        val delays = (1..8).map { HotspotJoinPolicy.backoffDelayMs(it) }
        assertEquals(listOf(2_000L, 5_000L, 10_000L, 30_000L, 30_000L, 30_000L, 30_000L, 30_000L), delays)
        assertEquals(30_000L, HotspotJoinPolicy.backoffDelayMs(10_000))
    }

    @Test
    fun startRequestsAtOnceWhenWifiOn() {
        val p = HotspotJoinPolicy()
        val step = p.start(wifiOn)
        assertEquals(Phase.REQUESTING, step.phase)
        assertTrue(step.request)
        assertNull(step.retryAfterMs)
    }

    @Test
    fun failuresFollowBackoffAndRetryRequestsAgain() {
        val p = HotspotJoinPolicy()
        p.start(wifiOn)
        val expected = listOf(2_000L, 5_000L, 10_000L, 30_000L, 30_000L)
        for (delay in expected) {
            val fail = p.onFailed()
            assertEquals(Phase.BACKOFF, fail.phase)
            assertTrue(fail.release)
            assertFalse(fail.request)
            assertEquals(delay, fail.retryAfterMs)
            val retry = p.onRetry(wifiOn)
            assertEquals(Phase.REQUESTING, retry.phase)
            assertTrue(retry.request)
        }
        assertEquals(5, p.failures)
    }

    @Test
    fun joinResetsBackoffAndLossRetriesFastAgain() {
        val p = HotspotJoinPolicy()
        p.start(wifiOn)
        repeat(4) { p.onFailed(); p.onRetry(wifiOn) }
        val joined = p.onJoined()
        assertEquals(Phase.JOINED, joined.phase)
        assertFalse(joined.request)
        assertEquals(0, p.failures)
        // Laptop died: first retry is the fast one again.
        assertEquals(2_000L, p.onFailed().retryAfterMs)
    }

    @Test
    fun wifiOffWaitsWithoutRequestingAndResumesWhenWifiReturns() {
        val p = HotspotJoinPolicy()
        val off = p.start(Conditions(wifiEnabled = false))
        assertEquals(Phase.WIFI_OFF, off.phase)
        assertFalse(off.request)
        assertEquals(HotspotJoinPolicy.SLOW_RETRY_MS, off.retryAfterMs)
        assertEquals(Phase.WIFI_OFF, p.onRetry(Conditions(wifiEnabled = false)).phase)
        val on = p.onConditionsChanged(wifiOn)
        assertEquals(Phase.REQUESTING, on.phase)
        assertTrue(on.request)
    }

    @Test
    fun yieldsToUsersInternetWifiOnSingleStaOnly() {
        val busy = Conditions(wifiEnabled = true, userOnOtherInternetWifi = true)
        val p = HotspotJoinPolicy()
        val yielded = p.start(busy)
        assertEquals(Phase.YIELDED, yielded.phase)
        assertFalse(yielded.request)
        assertEquals(HotspotJoinPolicy.SLOW_RETRY_MS, yielded.retryAfterMs)
        // User left their Wi-Fi: join now.
        assertTrue(p.onConditionsChanged(wifiOn).request)

        val dual = HotspotJoinPolicy()
        assertTrue(dual.start(busy.copy(staConcurrencySupported = true)).request)
    }

    @Test
    fun conditionChangesDoNotDisturbAFiledOrJoinedRequest() {
        val p = HotspotJoinPolicy()
        p.start(wifiOn)
        assertFalse(p.onConditionsChanged(wifiOn).request)
        p.onJoined()
        val step = p.onConditionsChanged(Conditions(wifiEnabled = true, userOnOtherInternetWifi = true))
        assertEquals(Phase.JOINED, step.phase)
        assertFalse(step.release)
        assertFalse(p.onRetry(wifiOn).request)
    }

    @Test
    fun stopReleasesAndIgnoresLateEvents() {
        val p = HotspotJoinPolicy()
        p.start(wifiOn)
        val stop = p.stop()
        assertEquals(Phase.IDLE, stop.phase)
        assertTrue(stop.release)
        assertNull(stop.retryAfterMs)
        assertFalse(p.enabled)
        // Late platform callbacks / timers after stop never re-request.
        assertFalse(p.onRetry(wifiOn).request)
        assertFalse(p.onFailed().request)
        assertEquals(Phase.IDLE, p.onFailed().phase)
        assertEquals(Phase.IDLE, p.onJoined().phase)
        assertFalse(p.onConditionsChanged(wifiOn).request)
        // Stopping twice holds nothing to release.
        assertFalse(p.stop().release)
    }

    @Test
    fun startTwiceIsANoOp() {
        val p = HotspotJoinPolicy()
        p.start(wifiOn)
        p.onJoined()
        val again = p.start(wifiOn)
        assertEquals(Phase.JOINED, again.phase)
        assertFalse(again.request)
        assertFalse(again.release)
    }

    @Test
    fun configValidation() {
        assertTrue(LaptopHotspotConfig.isValid("LaptopTV", "password1"))
        assertTrue(LaptopHotspotConfig.isValid("Open", ""))
        assertFalse(LaptopHotspotConfig.isValid("", "password1"))
        assertFalse(LaptopHotspotConfig.isValid("LaptopTV", "short"))
        assertFalse(LaptopHotspotConfig.isValid("x".repeat(33), "password1"))
        assertFalse(LaptopHotspotConfig().configured)
    }

    @Test
    fun bssidNormalization() {
        assertEquals("c8:b2:9b:61:d8:2f", LaptopHotspotConfig.normalizeBssid(" C8:B2:9B:61:D8:2F "))
        assertEquals("", LaptopHotspotConfig.normalizeBssid("00:00:00:00:00:00"))
        assertEquals("", LaptopHotspotConfig.normalizeBssid("ff:ff:ff:ff:ff:ff"))
        assertEquals("", LaptopHotspotConfig.normalizeBssid("c8-b2-9b-61-d8-2f"))
        assertEquals("", LaptopHotspotConfig.normalizeBssid(null))
    }
}
