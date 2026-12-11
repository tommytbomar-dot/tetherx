package dev.tetherx.app.allowance

import android.content.Context
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.ZoneId

/**
 * Process-wide allowance state shared by TetherXService (writer) and the UI (reader).
 *
 * Kept out of [dev.tetherx.app.service.ServiceState] on purpose: the UI collects only [plan] and
 * [status], which change at most every ~30 s, instead of the 1 s service stats tick.
 *
 * Threading: [loadBlocking] does disk I/O and is never called on the main thread (the service
 * calls it on its stats scheduler, the UI through [load] on Dispatchers.IO). [savePlan] updates
 * memory at once and writes on Dispatchers.IO (bounded pool; no new threads).
 */
object AllowanceHub {

    private val _plan = MutableStateFlow(AllowancePlan())
    val plan: StateFlow<AllowancePlan> = _plan.asStateFlow()

    private val _status = MutableStateFlow<AllowanceStatus?>(null)
    val status: StateFlow<AllowanceStatus?> = _status.asStateFlow()

    /** True once the persisted plan has been read (the Settings editor waits for it). */
    private val _loaded = MutableStateFlow(false)
    val loaded: StateFlow<Boolean> = _loaded.asStateFlow()

    private val lock = Any()
    private val ioScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    @Volatile private var store: AllowanceStore? = null
    @Volatile private var tracker: AllowanceTracker? = null
    /** The user saved a plan before the persisted one was read: keep theirs. */
    @Volatile private var planSetInMemory = false

    /** Set while TetherXService owns [status]; otherwise the UI shows a read-only preview. */
    @Volatile var serviceActive: Boolean = false
        internal set

    /** Loads plan + tracker state once. Disk I/O: never call on the main thread. */
    fun loadBlocking(context: Context): AllowanceTracker {
        tracker?.let { return it }
        synchronized(lock) {
            tracker?.let { return it }
            val s = AllowanceStore(context)
            val t = AllowanceTracker(runCatching { s.loadSnapshot() }.getOrDefault(AllowanceSnapshot()))
            val persisted = runCatching { s.loadPlan() }.getOrDefault(AllowancePlan())
            if (!planSetInMemory) _plan.value = persisted
            store = s
            tracker = t
            _loaded.value = true
            return t
        }
    }

    fun storeOrNull(): AllowanceStore? = store

    /** UI entry point: loads on Dispatchers.IO and publishes a preview if the service is not running. */
    suspend fun load(context: Context) {
        val app = context.applicationContext
        withContext(Dispatchers.IO) {
            runCatching { loadBlocking(app) }
            if (_status.value == null) refreshPreviewBlocking()
        }
    }

    /**
     * Updates the plan in memory immediately (the service reads [plan] on its next evaluation)
     * and persists the latest value in the background. Safe on the main thread.
     */
    fun savePlan(context: Context, plan: AllowancePlan) {
        planSetInMemory = true
        _plan.value = plan
        val app = context.applicationContext
        ioScope.launch {
            runCatching {
                loadBlocking(app)
                // Always the latest plan, so out-of-order writes cannot persist a stale one.
                (store ?: AllowanceStore(app)).savePlan(_plan.value)
                refreshPreviewBlocking()
            }
        }
    }

    internal fun publish(status: AllowanceStatus) {
        _status.value = status
    }

    /**
     * Without a running service nothing else computes [status]; evaluate a copy of the persisted
     * state (no alerts, no pause side effects) so the card still shows the plan and last usage.
     */
    private fun refreshPreviewBlocking() {
        if (serviceActive) return
        val t = tracker ?: return
        runCatching {
            // No service = no hotspot, so nothing is paused in a preview.
            AllowanceTracker(t.snapshot()).evaluate(_plan.value, System.currentTimeMillis(), ZoneId.systemDefault())
                .status.copy(guestsPaused = false)
        }.getOrNull()?.let { if (!serviceActive) _status.value = it }
    }
}
