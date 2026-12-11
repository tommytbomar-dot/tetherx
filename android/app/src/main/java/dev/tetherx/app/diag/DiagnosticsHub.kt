package dev.tetherx.app.diag

import android.content.Context
import android.net.ConnectivityManager
import android.os.Process
import android.os.SystemClock
import dev.tetherx.app.service.TetherXService
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import java.io.File
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ExecutorService
import java.util.concurrent.ThreadFactory
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

/**
 * Process-wide diagnostics wiring: exit-record harvest, the upstream monitor, the service
 * heartbeat and 30 s thread/state-summary check, stall records, the diagnostics log and the
 * Doctor controller. Everything heavy runs on two small bounded pools (never the main thread,
 * never a new thread per event). [init] is idempotent and cheap enough for onCreate.
 */
object DiagnosticsHub {
    private const val TAG = "TxDiag"
    private const val THREAD_CHECK_TICKS = 30L
    private const val MAX_STALLS = 5

    private val initialized = AtomicBoolean(false)
    @Volatile private var appContext: Context? = null
    @Volatile private var monitor: UpstreamMonitor? = null
    @Volatile private var exitStore: ExitStore? = null
    @Volatile private var events: EventFile? = null

    @Volatile private var lastServiceTickElapsed = 0L
    private val serviceTicks = AtomicInteger(0)
    @Volatile var supervisor: SelfHealSupervisor? = null
        private set

    val threads = ThreadBudget()
    private val stalls = ArrayDeque<StallEvent>()

    private val _exitRecords = MutableStateFlow<List<ExitRecord>>(emptyList())
    /** Persisted ANR / crash / memory-kill records, newest first. */
    val exitRecords: StateFlow<List<ExitRecord>> = _exitRecords.asStateFlow()

    /**
     * Doctor probes: 4 threads max, bounded queue (rejections become "busy"). 1 MiB stacks: these
     * threads run TLS handshakes, and a native stack overflow would kill the whole service process
     * (and with it the USB session).
     */
    val probePool: ExecutorService by lazy {
        boundedPool("tx-doctor", threads = 4, queue = 32, discardOldest = false, stackBytes = 1024 * 1024L)
    }

    /** Diagnostics file I/O, one thread, drops the oldest task if flooded. */
    private val ioPool: ExecutorService by lazy { boundedPool("tx-diag-io", threads = 1, queue = 64, discardOldest = true) }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default.limitedParallelism(2))

    /** For UI-side diagnostics file work (report building, trace reads): one thread at a time. */
    val ioDispatcher: CoroutineDispatcher = Dispatchers.IO.limitedParallelism(1)

    val doctor: DoctorController by lazy {
        DoctorController(scope) { AndroidDoctorEnv(appContext!!, monitor, probePool) }
    }

    /** Call from Activity/Service onCreate. Main-thread safe: only registration + async work. */
    fun init(context: Context) {
        if (!initialized.compareAndSet(false, true)) return
        val app = context.applicationContext
        appContext = app
        val dir = File(app.filesDir, "diag")
        val salt = runCatching {
            val prefs = app.getSharedPreferences("tetherx_diag", Context.MODE_PRIVATE)
            prefs.getString("salt", null) ?: DiagLog.randomSalt().also { prefs.edit().putString("salt", it).apply() }
        }.getOrDefault(DiagLog.randomSalt())
        DiagLog.redactor = Redactor(salt)
        val ev = EventFile(File(dir, "events.log"))
        events = ev
        DiagLog.persist = { line -> runCatching { ioPool.execute { ev.append(line) } } }
        val store = ExitStore(File(dir, "exits"))
        exitStore = store
        CrashCapture.install(store.dir, Process.myPid())

        monitor = runCatching {
            UpstreamMonitor(app.getSystemService(ConnectivityManager::class.java)) { msg ->
                DiagLog.i(TAG, msg)
                supervisor?.onNetworkEvent()
            }.also { it.start() }
        }.getOrNull()

        runCatching {
            ioPool.execute {
                val added = ExitHarvester(AndroidExitSource(app), store).harvest()
                added.forEach { r ->
                    DiagLog.w(TAG, "previous run ${r.kind?.verb ?: "exited"} at ${DiagLog.formatTime(r.timestampMs)} (${r.reasonLabel}); state: ${r.stateSummary.ifBlank { "n/a" }}")
                }
                _exitRecords.value = store.load().records
            }
        }
    }

    /** TetherXService.onCreate: registers the supervisor so Doctor's Fix buttons can reach it. */
    fun attachService(context: Context, healer: SelfHealSupervisor) {
        init(context)
        supervisor = healer
        lastServiceTickElapsed = 0L
    }

    fun detachService(healer: SelfHealSupervisor) {
        if (supervisor === healer) supervisor = null
        lastServiceTickElapsed = 0L
    }

    /**
     * Called by the service's 1 s stats ticker (its own thread). Cheap: a heartbeat write, and
     * every 30 ticks a /proc/self/task count plus the 128-byte process-state summary.
     */
    fun onServiceTick() {
        lastServiceTickElapsed = SystemClock.elapsedRealtime()
        if (serviceTicks.incrementAndGet() % THREAD_CHECK_TICKS != 0L) return
        val count = ThreadCounter.count()
        threads.record(count, System.currentTimeMillis())?.let { DiagLog.w(TAG, it) }
        val app = appContext ?: return
        val s = TetherXService.stateFlow.value
        val heal = supervisor?.status()
        AndroidExitSource.setProcessStateSummary(
            app,
            ProcessSummary.build(
                threads = count,
                connections = s.wifiDirectActiveConnections,
                session = s.connected,
                hotspot = s.wifiDirectHotspotEnabled,
                upstream = s.physicalNetworkType,
                heals = (heal?.proxyRestarts ?: 0) + (heal?.groupRecreates ?: 0),
            ),
        )
    }

    /** Null until the service has ticked at least once since it started. */
    fun heartbeatAgeMs(): Long? {
        val last = lastServiceTickElapsed
        if (last == 0L) return null
        return (SystemClock.elapsedRealtime() - last).coerceAtLeast(0L)
    }

    /**
     * From MainThreadWatchdog (its own thread), about once a second while the main thread is
     * stuck. The first report of an episode keeps the stack; repeats only extend the duration.
     */
    fun recordStall(stalledMs: Long, stack: String) {
        val now = System.currentTimeMillis()
        val first = synchronized(stalls) {
            val last = stalls.lastOrNull()
            val sameEpisode = last != null && now - (last.atMs + last.durationMs) < 2_000L && stalledMs > last.durationMs
            if (sameEpisode) {
                stalls[stalls.size - 1] = last!!.copy(durationMs = stalledMs)
            } else {
                if (stalls.size >= MAX_STALLS) stalls.removeFirst()
                stalls.addLast(StallEvent(now - stalledMs, stalledMs, stack.lineSequence().take(25).joinToString("\n")))
            }
            !sameEpisode
        }
        if (first) {
            DiagLog.record('W', "TxStall", stack.lineSequence().take(25).joinToString("\n"))
        } else {
            DiagLog.record('W', "TxStall", "main thread still stalled ${stalledMs} ms")
        }
    }

    fun lastStall(): StallEvent? = synchronized(stalls) { stalls.lastOrNull() }

    fun doctorContext(): DoctorContext = DoctorContext(supervisor?.status(), threads.status, lastStall())

    /** Fix button for the two repairs the supervisor owns. Runs off the main thread. */
    fun manualRepair(action: SelfHealSupervisor.Action, onDone: (Boolean) -> Unit = {}) {
        val healer = supervisor
        if (healer == null) {
            onDone(false)
            return
        }
        runCatching { probePool.execute { onDone(healer.manual(action)) } }.onFailure { onDone(false) }
    }

    fun acknowledgeExit(key: String?) {
        val store = exitStore ?: return
        _exitRecords.value = _exitRecords.value.map { if (key == null || it.key == key) it.copy(acknowledged = true) else it }
        runCatching { ioPool.execute { store.acknowledge(key) } }
    }

    /** Blocking: trace text for a record (call off the main thread). */
    fun readTrace(record: ExitRecord, maxChars: Int): String? = exitStore?.readTrace(record, maxChars)

    /** Blocking: persisted warnings from earlier runs (call off the main thread). */
    fun persistedEvents(n: Int): List<String> = events?.tail(n).orEmpty()

    private fun boundedPool(
        name: String,
        threads: Int,
        queue: Int,
        discardOldest: Boolean,
        stackBytes: Long = 256 * 1024L,
    ): ExecutorService {
        val seq = AtomicInteger(0)
        val factory = ThreadFactory { r ->
            Thread(null, r, "$name-${seq.incrementAndGet()}", stackBytes).apply { isDaemon = true }
        }
        return ThreadPoolExecutor(
            threads, threads, 20L, TimeUnit.SECONDS, ArrayBlockingQueue(queue), factory,
            if (discardOldest) ThreadPoolExecutor.DiscardOldestPolicy() else ThreadPoolExecutor.AbortPolicy(),
        ).apply { allowCoreThreadTimeOut(true) }
    }
}
