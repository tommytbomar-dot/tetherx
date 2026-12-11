package dev.tetherx.app.diag

import dev.tetherx.app.service.ServiceState
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import java.util.concurrent.ExecutorService
import java.util.concurrent.Future
import java.util.concurrent.RejectedExecutionException

/** Everything a Doctor run reads. Android implements it in [AndroidDoctorEnv]; tests fake it. */
interface DoctorEnv {
    fun nowMs(): Long
    suspend fun phoneData(): PhoneDataInputs
    fun serviceState(): ServiceState
    fun heartbeatAgeMs(): Long?
    fun batteryExempt(): Boolean
    fun context(): DoctorContext
    suspend fun httpsProbe(): HttpsOutcome
    suspend fun listenerProbe(httpPort: Int, socksPort: Int): ListenerOutcome
    suspend fun dnsProbe(): List<DnsOutcome>
    suspend fun ipProbe(): Pair<FamilyOutcome, FamilyOutcome>
}

/**
 * Runs the seven checks. Instant rows (from state the app already has) are published first;
 * the three network probes run concurrently and each row is published as it completes, so the
 * UI fills in live. Cross-row rules ([DoctorChecks.reconcile]) are applied to the final report.
 */
class DoctorRunner(private val env: DoctorEnv) {

    suspend fun run(onUpdate: (DoctorReport) -> Unit): DoctorReport = coroutineScope {
        val ctx = env.context()
        val gate = Any()
        var report = DoctorReport.initial(env.nowMs(), ctx)
        fun publish(row: DoctorRow) {
            val snapshot = synchronized(gate) {
                report = report.with(row)
                report
            }
            onUpdate(snapshot)
        }
        onUpdate(report)

        val phone = env.phoneData()
        publish(DoctorChecks.evaluatePhoneData(phone))

        val state = env.serviceState()
        publish(
            DoctorChecks.evaluateService(
                running = state.running,
                heartbeatAgeMs = env.heartbeatAgeMs(),
                batteryExempt = env.batteryExempt(),
                threads = ctx.threads,
                lastStall = ctx.lastStall,
                nowMs = env.nowMs(),
            ),
        )
        publish(DoctorChecks.evaluateLink(state))

        publish(DoctorRow.running(CheckId.PROXY))
        publish(DoctorRow.running(CheckId.DNS))
        publish(DoctorRow.running(CheckId.IP_FAMILIES))
        publish(DoctorChecks.evaluateClients(state, env.nowMs()))

        val link = phone.upstream()?.link
        listOf(
            launch {
                val https = env.httpsProbe()
                val listeners = if (state.running && state.wifiDirectHotspotEnabled) {
                    env.listenerProbe(state.wifiDirectHttpProxyPort, state.wifiDirectSocksPort)
                } else {
                    null
                }
                publish(DoctorChecks.evaluateProxy(https, listeners, ctx.selfHeal))
            },
            launch { publish(DoctorChecks.evaluateDns(env.dnsProbe(), link?.privateDnsStrict == true)) },
            launch {
                val (v4, v6) = env.ipProbe()
                publish(DoctorChecks.evaluateIpFamilies(v4, v6, link))
            },
        ).joinAll()

        val final = synchronized(gate) {
            report = report.copy(rows = DoctorChecks.reconcile(report.rows), finishedAtMs = env.nowMs().coerceAtLeast(1L))
            report
        }
        onUpdate(final)
        final
    }
}

/**
 * Runs [block] on [executor] with a hard deadline. A blocking call that ignores interrupts
 * (getaddrinfo) can't hold the caller past [timeoutMs]; it only keeps its own pool thread busy,
 * and the pool is bounded. Returns null on timeout; a rejected submit fails with
 * [RejectedExecutionException] (callers map it to [ProbeError.BUSY]).
 */
suspend fun <T> runWithDeadline(executor: ExecutorService, timeoutMs: Long, block: () -> T): Result<T>? {
    val result = CompletableDeferred<T>()
    val future: Future<*> = try {
        executor.submit {
            try {
                result.complete(block())
            } catch (t: Throwable) {
                result.completeExceptionally(t)
            }
        }
    } catch (e: RejectedExecutionException) {
        return Result.failure(e)
    }
    val outcome = withTimeoutOrNull(timeoutMs) { runCatching { result.await() } }
    if (outcome == null) future.cancel(true)
    return outcome
}

/**
 * Process-wide owner of Doctor runs: single-flight, results as a StateFlow the screen collects
 * (so a run survives rotation and the screen never blocks on it).
 */
class DoctorController(private val scope: CoroutineScope, private val envFactory: () -> DoctorEnv) {
    private val _report = MutableStateFlow<DoctorReport?>(null)
    val report: StateFlow<DoctorReport?> = _report.asStateFlow()
    private var job: Job? = null

    /** Starts a run unless one is in progress. */
    @Synchronized
    fun run() {
        if (job?.isActive == true) return
        job = scope.launch {
            val final = runCatching { DoctorRunner(envFactory()).run { _report.value = it } }
                .onFailure { DiagLog.w("Doctor", "run failed", it) }
                .getOrNull() ?: return@launch
            val root = final.rootCause
            DiagLog.i(
                "Doctor",
                "run: " + final.rows.joinToString(" ") { "${it.id.ordinal + 1}=${it.status.name.first()}" } +
                    (root?.let { " root=${it.id.name}/${it.code}" } ?: ""),
            )
        }
    }

    /** Runs if there is no result yet or the last one is older than [maxAgeMs]. */
    fun runIfStale(nowMs: Long, maxAgeMs: Long) {
        val r = _report.value
        if (r == null || (!r.running && nowMs - r.finishedAtMs > maxAgeMs)) run()
    }
}
