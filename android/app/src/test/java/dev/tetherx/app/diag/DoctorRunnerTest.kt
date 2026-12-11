package dev.tetherx.app.diag

import dev.tetherx.app.service.ServiceState
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit

class DoctorRunnerTest {

    private val healthyCell = UpstreamSnapshot(
        transport = UpstreamSnapshot.TRANSPORT_CELL, hasInternet = true, validated = true, captivePortal = false,
        notSuspended = true, roaming = false, metered = true, link = LinkInfo(hasIpv4 = true, hasGlobalIpv6 = true),
    )

    private open class FakeEnv(
        val phone: PhoneDataInputs,
        val state: ServiceState = ServiceState(running = true, connected = true, transport = "adb"),
        val https: HttpsOutcome = HttpsOutcome(true, 204, 80L),
        val dns: List<DnsOutcome> = listOf(DnsOutcome("a", true, 1, 1, 20L), DnsOutcome("b", true, 1, 1, 25L)),
        val ip: Pair<FamilyOutcome, FamilyOutcome> = FamilyOutcome(true, 30L) to FamilyOutcome(true, 35L),
    ) : DoctorEnv {
        var listenerCalls = 0
        override fun nowMs() = 1_000L
        override suspend fun phoneData() = phone
        override fun serviceState() = state
        override fun heartbeatAgeMs(): Long? = 500L
        override fun batteryExempt() = true
        override fun context() = DoctorContext()
        override suspend fun httpsProbe(): HttpsOutcome = https
        override suspend fun listenerProbe(httpPort: Int, socksPort: Int): ListenerOutcome {
            listenerCalls++
            return ListenerOutcome(true, true, httpPort, socksPort)
        }
        override suspend fun dnsProbe() = dns
        override suspend fun ipProbe() = ip
    }

    @Test
    fun healthyRunIsAllGreenAndPublishesProgressively() = runTest {
        val env = FakeEnv(PhoneDataInputs(healthyCell, null, cellularRequired = false))
        val updates = mutableListOf<DoctorReport>()
        val final = DoctorRunner(env).run { updates.add(it) }
        assertFalse(final.running)
        assertNull(final.rootCause)
        assertEquals(CheckStatus.SKIPPED, final.row(CheckId.CLIENTS)?.status) // hotspot off
        assertTrue(final.rows.filter { it.id != CheckId.CLIENTS }.all { it.status == CheckStatus.OK })
        // First update is all pending; the network rows show RUNNING before they finish.
        assertTrue(updates.first().rows.all { it.status == CheckStatus.PENDING })
        assertTrue(updates.any { it.row(CheckId.PROXY)?.status == CheckStatus.RUNNING })
        assertTrue(updates.dropLast(1).all { it.running })
        assertEquals(0, env.listenerCalls)
    }

    @Test
    fun rowsFillInAsProbesComplete() = runTest {
        val env = object : FakeEnv(PhoneDataInputs(healthyCell, null, false)) {}
        val gate = CompletableDeferred<Unit>()
        val slowEnv = object : DoctorEnv by env {
            override suspend fun httpsProbe(): HttpsOutcome {
                gate.await()
                return env.https
            }
        }
        val updates = mutableListOf<DoctorReport>()
        val job = async { DoctorRunner(slowEnv).run { updates.add(it) } }
        // Let everything but the gated HTTPS probe finish.
        repeat(20) { yield() }
        val mid = updates.last()
        assertEquals(CheckStatus.RUNNING, mid.row(CheckId.PROXY)?.status)
        assertEquals(CheckStatus.OK, mid.row(CheckId.DNS)?.status)
        assertTrue(mid.running)
        gate.complete(Unit)
        val final = job.await()
        assertEquals(CheckStatus.OK, final.row(CheckId.PROXY)?.status)
    }

    @Test
    fun deadDataPicksPhoneDataAsRootCause() = runTest {
        val unvalidated = healthyCell.copy(validated = false)
        val env = FakeEnv(
            PhoneDataInputs(unvalidated, null, cellularRequired = true),
            https = HttpsOutcome(false, error = ProbeError.TIMEOUT),
            dns = listOf(DnsOutcome("a", false, error = ProbeError.TIMEOUT), DnsOutcome("b", false, error = ProbeError.TIMEOUT)),
            ip = FamilyOutcome(false, error = ProbeError.TIMEOUT) to FamilyOutcome(false, error = ProbeError.TIMEOUT),
        )
        val final = DoctorRunner(env).run {}
        // Row 1 was only yellow on its own; the failed fetch confirms it, so it becomes the root.
        assertEquals(CheckId.PHONE_DATA, final.rootCause?.id)
        assertEquals(CheckStatus.FAIL, final.row(CheckId.PROXY)?.status)
    }

    @Test
    fun hotspotRunProbesListenersAndUsesTheirPorts() = runTest {
        val state = ServiceState(
            running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = true, wifiDirectClientCount = 1,
            wifiDirectHttpProxyPort = 18282, wifiDirectSocksPort = 11081,
        )
        val env = FakeEnv(PhoneDataInputs(healthyCell, null, true), state = state)
        val final = DoctorRunner(env).run {}
        assertEquals(1, env.listenerCalls)
        assertTrue(final.row(CheckId.PROXY)!!.detail.contains(":18282 / :11081"))
    }

    @Test
    fun serviceDownIsRootWhenPhoneDataIsFine() = runTest {
        val env = FakeEnv(PhoneDataInputs(healthyCell, null, false), state = ServiceState(running = false))
        val final = DoctorRunner(env).run {}
        assertEquals(CheckId.SERVICE, final.rootCause?.id)
        assertEquals(FixAction.START_SHARING, final.rootCause?.fix)
        assertEquals(CheckStatus.SKIPPED, final.row(CheckId.LINK)?.status)
    }

    // --- hard deadline helper ---

    @Test
    fun deadlineReturnsNullForAHungCallAndValueOtherwise() = runBlocking {
        val pool = Executors.newFixedThreadPool(2)
        try {
            val release = CountDownLatch(1)
            val hung = runWithDeadline(pool, 100L) { release.await(10, TimeUnit.SECONDS); 1 }
            assertNull(hung)
            release.countDown()
            assertEquals(42, runWithDeadline(pool, 1_000L) { 42 }?.getOrNull())
            val failed = runWithDeadline(pool, 1_000L) { error("x") }
            assertTrue(failed!!.isFailure)
        } finally {
            pool.shutdownNow()
        }
    }

    @Test
    fun deadlineReportsRejectionAsFailure() = runBlocking {
        val pool = ThreadPoolExecutor(1, 1, 1L, TimeUnit.SECONDS, ArrayBlockingQueue(1))
        val block = CountDownLatch(1)
        try {
            pool.execute { block.await() }
            pool.execute { }
            val r = runWithDeadline(pool, 100L) { 1 }
            assertTrue(r!!.exceptionOrNull() is RejectedExecutionException)
        } finally {
            block.countDown()
            pool.shutdownNow()
        }
    }
}
