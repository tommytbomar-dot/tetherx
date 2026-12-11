package dev.tetherx.app.diag

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

class SelfHealSupervisorTest {

    // --- Backoff ---

    @Test
    fun backoffDoublesAndCaps() {
        val b = Backoff(baseMs = 10_000L, maxMs = 300_000L, jitter = 0.0)
        assertEquals(listOf(10_000L, 20_000L, 40_000L, 80_000L, 160_000L, 300_000L, 300_000L), List(7) { b.next() })
        b.reset()
        assertEquals(10_000L, b.next())
    }

    @Test
    fun jitterStaysWithinBoundsAndNeverExceedsCap() {
        val low = Backoff(10_000L, 300_000L, jitter = 0.2, random = { 0.0 })
        val high = Backoff(10_000L, 300_000L, jitter = 0.2, random = { 0.999999 })
        assertEquals(8_000L, low.delayFor(0))
        assertTrue(high.delayFor(0) in 11_999L..12_000L)
        assertEquals(300_000L, high.delayFor(10)) // capped: jitter can't push above max
        assertEquals(240_000L, low.delayFor(10))
        assertEquals(300_000L, Backoff(10_000L, 300_000L, 0.0).delayFor(1_000)) // huge attempt, no overflow
    }

    // --- Budget ---

    @Test
    fun budgetIsASlidingWindow() {
        val b = RestartBudget(max = 5, windowMs = 600_000L)
        repeat(5) { assertTrue(b.tryAcquire(it * 1_000L)) }
        assertFalse(b.tryAcquire(10_000L))
        assertEquals(600_000L, b.nextFreeAtMs(10_000L))
        assertTrue("oldest stamp expired", b.tryAcquire(600_000L))
        assertFalse(b.tryAcquire(600_001L))
        assertEquals(5, b.used(600_001L))
    }

    // --- Debouncer ---

    @Test
    fun debouncerCoalescesBurstsButCapsHold() {
        val d = EventDebouncer(quietMs = 2_000L, maxHoldMs = 10_000L)
        assertTrue(d.settled(0L))
        d.onEvent(0L)
        d.onEvent(500L)
        d.onEvent(1_500L)
        assertEquals(1, d.bursts)
        assertFalse(d.settled(3_000L))
        assertTrue(d.settled(3_500L))
        // A network flapping every second never settles on its own, but the hold is capped.
        var t = 20_000L
        while (t < 40_000L) {
            d.onEvent(t)
            t += 1_000L
        }
        assertEquals(2, d.bursts)
        assertTrue("held at most 10 s after the burst began", d.settled(30_000L))
    }

    // --- Supervisor ---

    private class FakeTarget : SelfHealSupervisor.Target {
        var enabled = true
        var proxyOk = true
        var groupOk = true
        var proxyRestarts = 0
        var groupRecreates = 0
        var verifies = 0
        override fun hotspotEnabled() = enabled
        override fun proxyHealthy() = proxyOk
        override fun restartProxy() { proxyRestarts++ }
        override fun groupActive() = groupOk
        override fun recreateGroup() { groupRecreates++ }
        override fun verifyGroup() { verifies++ }
    }

    private fun supervisor(t: SelfHealSupervisor.Target, cfg: SelfHealSupervisor.Config = SelfHealSupervisor.Config(jitter = 0.0)) =
        SelfHealSupervisor(t, cfg, clock = { 0L }, random = { 0.5 }, log = {})

    @Test
    fun healthyHotspotIsLeftAlone() {
        val t = FakeTarget()
        val s = supervisor(t)
        repeat(10) { s.onTick(it * 10_000L) }
        assertEquals(0, t.proxyRestarts)
        assertEquals(0, t.groupRecreates)
        assertEquals(10, t.verifies)
        assertTrue(s.status(0L).watching)
    }

    @Test
    fun hotspotOffMeansNoActions() {
        val t = FakeTarget().apply { enabled = false; proxyOk = false; groupOk = false }
        val s = supervisor(t)
        repeat(10) { s.onTick(it * 10_000L) }
        assertEquals(0, t.proxyRestarts + t.groupRecreates)
        assertFalse(s.status(0L).watching)
    }

    @Test
    fun deadProxyRestartsImmediatelyThenBacksOff() {
        val t = FakeTarget().apply { proxyOk = false }
        val s = supervisor(t)
        s.onTick(0L)
        assertEquals(1, t.proxyRestarts)
        s.onTick(5_000L) // inside the 10 s backoff
        assertEquals(1, t.proxyRestarts)
        s.onTick(10_000L)
        assertEquals(2, t.proxyRestarts)
        s.onTick(20_000L) // next delay is 20 s -> not before 30 s
        assertEquals(2, t.proxyRestarts)
        s.onTick(30_000L)
        assertEquals(3, t.proxyRestarts)
    }

    @Test
    fun globalBudgetStopsARestartStorm() {
        val t = FakeTarget().apply { proxyOk = false; groupOk = false }
        val cfg = SelfHealSupervisor.Config(proxyBaseMs = 1L, proxyMaxMs = 1L, groupBaseMs = 1L, groupMaxMs = 1L, jitter = 0.0)
        val s = supervisor(t, cfg)
        // A tick every 10 s for 10 minutes would be ~120 restarts without the budget.
        var now = 0L
        while (now < 9 * 60_000L) {
            s.onTick(now)
            now += 10_000L
        }
        assertEquals(5, t.proxyRestarts + t.groupRecreates)
        val st = s.status(now)
        assertEquals(5, st.budgetUsed)
        assertTrue("paused until the window frees a slot", st.pausedUntilMs > now)
        // After the window passes, repairs resume.
        s.onTick(20 * 60_000L)
        assertTrue(t.proxyRestarts + t.groupRecreates > 5)
    }

    @Test
    fun missingGroupNeedsTwoTicksThenBacksOff() {
        val t = FakeTarget().apply { groupOk = false }
        val s = supervisor(t)
        s.onTick(0L)
        assertEquals("fresh group gets one tick to report", 0, t.groupRecreates)
        s.onTick(10_000L)
        assertEquals(1, t.groupRecreates)
        s.onTick(15_000L)
        assertEquals(1, t.groupRecreates)
        s.onTick(20_000L)
        assertEquals(2, t.groupRecreates)
        t.groupOk = true
        s.onTick(30_000L)
        t.groupOk = false
        s.onTick(40_000L)
        assertEquals("missing counter restarts after the group came back", 2, t.groupRecreates)
    }

    @Test
    fun backoffResetsOnlyAfterStablePeriod() {
        val t = FakeTarget().apply { proxyOk = false }
        val s = supervisor(t)
        s.onTick(0L) // restart #1, next >= 10 s
        s.onTick(10_000L) // restart #2, next >= 30 s
        t.proxyOk = true
        s.onTick(20_000L) // healthy, but not for long
        t.proxyOk = false
        s.onTick(25_000L)
        assertEquals("flapping proxy keeps its backoff", 2, t.proxyRestarts)
        t.proxyOk = true
        s.onTick(40_000L)
        s.onTick(40_000L + 120_000L) // healthy for 2 min -> backoff reset
        t.proxyOk = false
        s.onTick(170_000L)
        assertEquals(3, t.proxyRestarts)
        s.onTick(180_000L)
        assertEquals("reset backoff starts again at the base delay", 4, t.proxyRestarts)
    }

    @Test
    fun networkEventsDeferRepairsUntilSettled() {
        val t = FakeTarget().apply { proxyOk = false }
        val s = supervisor(t)
        s.onNetworkEvent(0L)
        s.onTick(1_000L)
        assertEquals(0, t.proxyRestarts)
        assertTrue(s.status(1_000L).waitingForNetwork)
        s.onTick(2_000L)
        assertEquals(1, t.proxyRestarts)
    }

    @Test
    fun resetKeepsBudget() {
        val t = FakeTarget().apply { proxyOk = false }
        val cfg = SelfHealSupervisor.Config(proxyBaseMs = 1L, proxyMaxMs = 1L, jitter = 0.0, budgetMax = 2)
        val s = supervisor(t, cfg)
        s.onTick(0L)
        s.onTick(10L)
        s.reset()
        s.onTick(20L)
        assertEquals("user toggles can't be used to bypass the automatic budget", 2, t.proxyRestarts)
    }

    @Test
    fun manualRepairBypassesBudgetButNotHotspotOff() {
        val t = FakeTarget().apply { proxyOk = false }
        val cfg = SelfHealSupervisor.Config(proxyBaseMs = 1L, proxyMaxMs = 1L, jitter = 0.0, budgetMax = 1)
        val s = supervisor(t, cfg)
        s.onTick(0L)
        s.onTick(10L)
        assertEquals(1, t.proxyRestarts)
        assertTrue(s.manual(SelfHealSupervisor.Action.RESTART_PROXY, 20L))
        assertTrue(s.manual(SelfHealSupervisor.Action.RECREATE_GROUP, 30L))
        assertEquals(2, t.proxyRestarts)
        assertEquals(1, t.groupRecreates)
        assertEquals(2, s.status(30L).manualRepairs)
        t.enabled = false
        assertFalse(s.manual(SelfHealSupervisor.Action.RESTART_PROXY, 40L))
    }

    @Test
    fun singleFlightWhileARepairIsRunning() {
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        val t = object : SelfHealSupervisor.Target {
            var restarts = 0
            override fun hotspotEnabled() = true
            override fun proxyHealthy(): Boolean {
                entered.countDown()
                release.await(5, TimeUnit.SECONDS)
                return false
            }
            override fun restartProxy() { restarts++ }
            override fun groupActive() = true
            override fun recreateGroup() {}
        }
        val s = supervisor(t)
        val worker = Thread { s.onTick(0L) }.apply { start() }
        assertTrue(entered.await(5, TimeUnit.SECONDS))
        // While the tick is probing: other ticks and manual repairs return immediately.
        s.onTick(1L)
        assertFalse(s.manual(SelfHealSupervisor.Action.RESTART_PROXY, 1L))
        // reset() from the main thread must not wait on the probe.
        val resetDone = CountDownLatch(1)
        Thread { s.reset(); resetDone.countDown() }.start()
        assertTrue("reset never blocks on a probe", resetDone.await(1, TimeUnit.SECONDS))
        release.countDown()
        worker.join(5_000L)
        assertEquals(1, t.restarts)
    }
}
