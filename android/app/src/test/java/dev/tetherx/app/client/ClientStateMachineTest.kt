package dev.tetherx.app.client

import dev.tetherx.app.client.ClientStateMachine.Effect
import dev.tetherx.app.client.ClientStateMachine.Event
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ClientStateMachineTest {

    private val healthy = ClientStateMachine.HEALTHY_PROBE_INTERVAL_MS
    private fun machine() = ClientStateMachine(ClientBackoff(baseMs = 1_000L, maxMs = 30_000L))

    /** Drives a fresh machine to CONNECTED with the tunnel up. */
    private fun connected(): ClientStateMachine = machine().apply {
        handle(Event.Start(HostEndpoint.DEFAULT))
        handle(Event.ProbeSucceeded)
        handle(Event.TunnelStarted)
    }

    @Test
    fun startsStoppedWithNoEndpoint() {
        val m = machine()
        assertEquals(ClientPhase.STOPPED, m.snapshot.phase)
        assertNull(m.endpoint)
        assertFalse(m.snapshot.tunnelUp)
    }

    @Test
    fun happyPathProbesThenStartsTunnelThenMonitors() {
        val m = machine()
        assertEquals(listOf(Effect.Probe(0L)), m.handle(Event.Start(HostEndpoint.DEFAULT)))
        assertEquals(ClientPhase.CONNECTING, m.snapshot.phase)
        assertEquals("192.168.49.1:1081", m.snapshot.host)
        assertEquals(HostEndpoint.DEFAULT, m.endpoint)

        assertEquals(listOf(Effect.StartTunnel), m.handle(Event.ProbeSucceeded))
        assertEquals(ClientPhase.CONNECTING, m.snapshot.phase)
        assertFalse(m.snapshot.tunnelUp)

        assertEquals(listOf(Effect.Probe(healthy)), m.handle(Event.TunnelStarted))
        assertEquals(ClientPhase.CONNECTED, m.snapshot.phase)
        assertTrue(m.snapshot.tunnelUp)

        assertEquals(listOf(Effect.Probe(healthy)), m.handle(Event.ProbeSucceeded))
        assertEquals(ClientPhase.CONNECTED, m.snapshot.phase)
    }

    @Test
    fun unreachableHostBacksOffWithoutTakingTheVpn() {
        val m = machine()
        m.handle(Event.Start(HostEndpoint.DEFAULT))
        val delays = (1..8).map { (m.handle(Event.ProbeFailed("no answer")).single() as Effect.Probe).delayMs }
        assertEquals(listOf(1_000L, 2_000L, 4_000L, 8_000L, 16_000L, 30_000L, 30_000L, 30_000L), delays)
        assertEquals(ClientPhase.HOST_UNREACHABLE, m.snapshot.phase)
        assertEquals(8, m.snapshot.attempt)
        assertEquals(30_000L, m.snapshot.retryInMs)
        assertEquals("no answer", m.snapshot.detail)
        assertFalse(m.snapshot.tunnelUp)

        // Host comes back: now the tunnel is started, and the counters reset.
        assertEquals(listOf(Effect.StartTunnel), m.handle(Event.ProbeSucceeded))
        assertEquals(ClientPhase.CONNECTING, m.snapshot.phase)
        assertEquals(0, m.snapshot.attempt)
        assertNull(m.snapshot.detail)
    }

    @Test
    fun hostLossWhileConnectedKeepsTheTunnelAndRecovers() {
        val m = connected()
        assertEquals(listOf(Effect.Probe(1_000L)), m.handle(Event.ProbeFailed("no answer")))
        assertEquals(ClientPhase.HOST_UNREACHABLE, m.snapshot.phase)
        assertTrue("tunnel stays up so apps fail closed", m.snapshot.tunnelUp)
        assertEquals(listOf(Effect.Probe(2_000L)), m.handle(Event.ProbeFailed("no answer")))

        // Recovery does not restart hev; it just resumes healthy probing.
        assertEquals(listOf(Effect.Probe(healthy)), m.handle(Event.ProbeSucceeded))
        assertEquals(ClientPhase.CONNECTED, m.snapshot.phase)
        assertEquals(0, m.snapshot.attempt)
    }

    @Test
    fun stopTearsDownAndEndsStopped() {
        val m = connected()
        assertEquals(listOf(Effect.Teardown), m.handle(Event.StopRequested))
        assertEquals(ClientPhase.STOPPING, m.snapshot.phase)
        assertEquals(emptyList<Effect>(), m.handle(Event.StopRequested))
        assertEquals(emptyList<Effect>(), m.handle(Event.TeardownComplete))
        assertEquals(ClientPhase.STOPPED, m.snapshot.phase)
        assertFalse(m.snapshot.tunnelUp)
        assertNull(m.snapshot.detail)
    }

    @Test
    fun failureTearsDownAndEndsFailedWithReason() {
        val m = connected()
        assertEquals(listOf(Effect.Teardown), m.handle(Event.Fail("The tunnel engine stopped unexpectedly.")))
        assertEquals(ClientPhase.STOPPING, m.snapshot.phase)
        // A second failure during teardown (e.g. revoke after hev died) changes nothing.
        assertEquals(emptyList<Effect>(), m.handle(Event.Fail("revoked")))
        m.handle(Event.TeardownComplete)
        assertEquals(ClientPhase.FAILED, m.snapshot.phase)
        assertEquals("The tunnel engine stopped unexpectedly.", m.snapshot.detail)
        assertFalse(m.snapshot.tunnelUp)
    }

    @Test
    fun failureBeforeAnySessionStillStopsTheService() {
        val m = machine()
        assertEquals(listOf(Effect.Teardown), m.handle(Event.Fail("Not a valid IPv4 address")))
        m.handle(Event.TeardownComplete)
        assertEquals(ClientPhase.FAILED, m.snapshot.phase)
        assertEquals("Not a valid IPv4 address", m.snapshot.detail)
    }

    @Test
    fun stopWhileIdleStillRunsTeardownSoTheServiceStops() {
        val m = machine()
        assertEquals(listOf(Effect.Teardown), m.handle(Event.StopRequested))
        m.handle(Event.TeardownComplete)
        assertEquals(ClientPhase.STOPPED, m.snapshot.phase)
    }

    @Test
    fun duplicateStartIsIgnoredWhileActiveOrStopping() {
        val m = connected()
        val other = HostEndpoint("10.0.0.2", 1081)
        assertEquals(emptyList<Effect>(), m.handle(Event.Start(other)))
        assertEquals(HostEndpoint.DEFAULT, m.endpoint)
        m.handle(Event.StopRequested)
        assertEquals(emptyList<Effect>(), m.handle(Event.Start(other)))
        assertEquals(ClientPhase.STOPPING, m.snapshot.phase)
    }

    @Test
    fun restartAfterFailureUsesTheNewHost() {
        val m = machine()
        m.handle(Event.Fail("bad"))
        m.handle(Event.TeardownComplete)
        val other = HostEndpoint("10.0.0.2", 2080)
        assertEquals(listOf(Effect.Probe(0L)), m.handle(Event.Start(other)))
        assertEquals(ClientPhase.CONNECTING, m.snapshot.phase)
        assertEquals("10.0.0.2:2080", m.snapshot.host)
        assertNull(m.snapshot.detail)
    }

    @Test
    fun lateEventsAfterStopAreIgnored() {
        val m = connected()
        m.handle(Event.StopRequested)
        m.handle(Event.TeardownComplete)
        val before = m.snapshot
        assertEquals(emptyList<Effect>(), m.handle(Event.ProbeSucceeded))
        assertEquals(emptyList<Effect>(), m.handle(Event.ProbeFailed("late")))
        assertEquals(emptyList<Effect>(), m.handle(Event.TunnelStarted))
        assertEquals(emptyList<Effect>(), m.handle(Event.TeardownComplete))
        assertEquals(before, m.snapshot)
    }

    @Test
    fun tunnelStartedOnlyCountsWhileConnecting() {
        val m = machine()
        m.handle(Event.Start(HostEndpoint.DEFAULT))
        m.handle(Event.ProbeFailed("no answer"))
        assertEquals(emptyList<Effect>(), m.handle(Event.TunnelStarted))
        assertEquals(ClientPhase.HOST_UNREACHABLE, m.snapshot.phase)
        assertFalse(m.snapshot.tunnelUp)
    }

    @Test
    fun phaseHelpers() {
        assertTrue(ClientPhase.CONNECTING.active)
        assertTrue(ClientPhase.CONNECTED.active)
        assertTrue(ClientPhase.HOST_UNREACHABLE.active)
        assertFalse(ClientPhase.STOPPING.active)
        assertFalse(ClientPhase.STOPPED.active)
        assertFalse(ClientPhase.FAILED.active)
        assertEquals(ClientPhase.CONNECTED, ClientPhase.fromName("CONNECTED"))
        assertEquals(ClientPhase.STOPPED, ClientPhase.fromName("bogus"))
        assertEquals(ClientPhase.STOPPED, ClientPhase.fromName(null))
    }
}
