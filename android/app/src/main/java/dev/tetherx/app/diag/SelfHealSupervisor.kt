package dev.tetherx.app.diag

import java.util.concurrent.atomic.AtomicBoolean
import kotlin.random.Random

/**
 * Capped exponential backoff with symmetric jitter: delay(n) = min(max, base * 2^n) * (1 ± jitter),
 * never above [maxMs]. [random] returns a value in [0, 1).
 */
class Backoff(
    private val baseMs: Long,
    private val maxMs: Long,
    private val jitter: Double = 0.2,
    private val random: () -> Double = { Random.nextDouble() },
) {
    var attempts: Int = 0
        private set

    fun delayFor(attempt: Int): Long {
        val shift = attempt.coerceIn(0, 62)
        val raw = if (baseMs > (Long.MAX_VALUE shr shift)) maxMs else minOf(maxMs, baseMs shl shift)
        val factor = 1.0 + jitter * (2.0 * random() - 1.0)
        return (raw * factor).toLong().coerceIn(1L, maxMs)
    }

    /** Delay before the next attempt; advances the attempt counter. */
    fun next(): Long = delayFor(attempts).also { attempts++ }

    fun reset() {
        attempts = 0
    }
}

/** Sliding-window limit on automatic restarts across all components (like systemd StartLimitBurst). */
class RestartBudget(val max: Int = 5, val windowMs: Long = 10 * 60_000L) {
    private val stamps = ArrayDeque<Long>()

    @Synchronized
    fun tryAcquire(nowMs: Long): Boolean {
        prune(nowMs)
        if (stamps.size >= max) return false
        stamps.addLast(nowMs)
        return true
    }

    @Synchronized
    fun used(nowMs: Long): Int {
        prune(nowMs)
        return stamps.size
    }

    /** When the next slot frees up, or 0 if one is free now. */
    @Synchronized
    fun nextFreeAtMs(nowMs: Long): Long {
        prune(nowMs)
        return if (stamps.size < max) 0L else stamps.first() + windowMs
    }

    private fun prune(nowMs: Long) {
        while (stamps.isNotEmpty() && nowMs - stamps.first() >= windowMs) stamps.removeFirst()
    }
}

/**
 * Coalesces bursts of network callbacks (handover fires available/capabilities/link/blocked in
 * a row). Unsettled until [quietMs] after the last event, but never longer than [maxHoldMs]
 * after the burst began, so a flapping network can't block repairs forever.
 */
class EventDebouncer(private val quietMs: Long = 2_000L, private val maxHoldMs: Long = 10_000L) {
    private var lastEventMs = Long.MIN_VALUE / 2
    private var burstStartMs = Long.MIN_VALUE / 2
    private var settleAtMs = Long.MIN_VALUE / 2
    var bursts: Int = 0
        private set

    @Synchronized
    fun onEvent(nowMs: Long) {
        if (nowMs - lastEventMs > quietMs) {
            burstStartMs = nowMs
            bursts++
        }
        lastEventMs = nowMs
        settleAtMs = minOf(nowMs + quietMs, burstStartMs + maxHoldMs)
    }

    @Synchronized
    fun settled(nowMs: Long): Boolean = nowMs >= settleAtMs
}

/** What the supervisor has done, for the Doctor screen and reports. */
data class SelfHealStatus(
    val watching: Boolean = false,
    val proxyRestarts: Int = 0,
    val groupRecreates: Int = 0,
    val manualRepairs: Int = 0,
    val budgetUsed: Int = 0,
    val budgetMax: Int = 0,
    /** Non-zero while the restart budget is exhausted: automatic repairs resume at this time. */
    val pausedUntilMs: Long = 0L,
    val waitingForNetwork: Boolean = false,
    val lastAction: String = "",
    val lastActionAtMs: Long = 0L,
)

/**
 * The ONE owner of automatic repairs. It may only (a) restart the hotspot proxy listeners if
 * they stopped accepting and (b) re-create the Wi-Fi Direct group if it disappeared while the
 * hotspot is on. It never touches the foreground service, the USB/ADB session or transports:
 * [Target] simply has no way to reach them.
 *
 * Storm guards: per-component capped exponential backoff with jitter, a global budget
 * (default 5 restarts / 10 min), debounced network events, and single-flight (a tick or manual
 * repair already in progress makes others return immediately). Probes and actions run without
 * holding the internal lock, so [reset] from the main thread never waits on a probe.
 */
class SelfHealSupervisor(
    private val target: Target,
    private val config: Config = Config(),
    private val clock: () -> Long = System::currentTimeMillis,
    random: () -> Double = { Random.nextDouble() },
    private val log: (String) -> Unit = { DiagLog.w(TAG, it) },
) {
    interface Target {
        fun hotspotEnabled(): Boolean
        /** Blocking (≤ ~2 s): do the proxy's listeners accept on loopback? */
        fun proxyHealthy(): Boolean
        fun restartProxy()
        fun groupActive(): Boolean
        /** Must not block: post the re-request to wherever Wi-Fi Direct calls belong. */
        fun recreateGroup()
        /** Optional cheap confirmation that a reported-active group still exists. */
        fun verifyGroup() {}
    }

    data class Config(
        val proxyBaseMs: Long = 10_000L,
        val proxyMaxMs: Long = 5 * 60_000L,
        val groupBaseMs: Long = 10_000L,
        val groupMaxMs: Long = 5 * 60_000L,
        val jitter: Double = 0.2,
        val budgetMax: Int = 5,
        val budgetWindowMs: Long = 10 * 60_000L,
        /** Consecutive "group missing" ticks before acting (a fresh createGroup needs time to report). */
        val groupMissingTicks: Int = 2,
        /** Healthy this long resets a component's backoff. */
        val stableResetMs: Long = 2 * 60_000L,
        val debounceMs: Long = 2_000L,
        val debounceMaxHoldMs: Long = 10_000L,
    )

    enum class Action { RESTART_PROXY, RECREATE_GROUP }

    private class Component(val backoff: Backoff) {
        var nextAttemptAtMs = 0L
        var healthySinceMs = -1L
        var missingTicks = 0
        var count = 0

        fun onHealthy(nowMs: Long, stableResetMs: Long) {
            missingTicks = 0
            if (healthySinceMs < 0) healthySinceMs = nowMs
            if (nowMs - healthySinceMs >= stableResetMs) {
                backoff.reset()
                nextAttemptAtMs = 0L
            }
        }

        fun clear() {
            backoff.reset()
            nextAttemptAtMs = 0L
            healthySinceMs = -1L
            missingTicks = 0
        }
    }

    private val lock = Any()
    private val busy = AtomicBoolean(false)
    private val proxy = Component(Backoff(config.proxyBaseMs, config.proxyMaxMs, config.jitter, random))
    private val group = Component(Backoff(config.groupBaseMs, config.groupMaxMs, config.jitter, random))
    private val budget = RestartBudget(config.budgetMax, config.budgetWindowMs)
    private val debouncer = EventDebouncer(config.debounceMs, config.debounceMaxHoldMs)
    private var watching = false
    private var manualCount = 0
    private var lastAction = ""
    private var lastActionAtMs = 0L
    private var budgetPausedLogged = false

    /** Periodic check (the service calls it every hotspot-watchdog tick, off the main thread). */
    fun onTick(nowMs: Long = clock()) {
        if (!busy.compareAndSet(false, true)) return
        try {
            if (!target.hotspotEnabled()) {
                synchronized(lock) {
                    watching = false
                    proxy.clear()
                    group.clear()
                }
                return
            }
            synchronized(lock) { watching = true }
            if (!debouncer.settled(nowMs)) return

            val proxyOk = runCatching { target.proxyHealthy() }.getOrDefault(false)
            if (synchronized(lock) { decide(proxy, proxyOk, nowMs, Action.RESTART_PROXY) }) {
                log("hotspot proxy not accepting; restarting (auto #${proxy.count})")
                runCatching { target.restartProxy() }.onFailure { log("proxy restart failed: ${it.javaClass.simpleName}") }
            }

            val groupOk = runCatching { target.groupActive() }.getOrDefault(false)
            if (groupOk) runCatching { target.verifyGroup() }
            if (synchronized(lock) { decide(group, groupOk, nowMs, Action.RECREATE_GROUP) }) {
                log("Wi-Fi Direct group missing; re-creating (auto #${group.count})")
                runCatching { target.recreateGroup() }.onFailure { log("group re-create failed: ${it.javaClass.simpleName}") }
            }
        } finally {
            busy.set(false)
        }
    }

    /** Called for every meaningful connectivity transition; repairs wait until it settles. */
    fun onNetworkEvent(nowMs: Long = clock()) = debouncer.onEvent(nowMs)

    /** The user (re)started the hotspot: fresh backoff. The global budget is deliberately kept. */
    fun reset() = synchronized(lock) {
        proxy.clear()
        group.clear()
    }

    /**
     * User-tapped Fix. Not limited by backoff or the automatic budget (the user asked), but
     * still single-flight. Blocking (the proxy restart binds sockets): call off the main thread.
     * Returns false if another repair is running or the hotspot is off.
     */
    fun manual(action: Action, nowMs: Long = clock()): Boolean {
        if (!busy.compareAndSet(false, true)) return false
        try {
            if (!target.hotspotEnabled()) return false
            synchronized(lock) {
                manualCount++
                lastAction = "manual ${label(action)}"
                lastActionAtMs = nowMs
                (if (action == Action.RESTART_PROXY) proxy else group).clear()
            }
            log("user requested ${label(action)}")
            runCatching {
                when (action) {
                    Action.RESTART_PROXY -> target.restartProxy()
                    Action.RECREATE_GROUP -> target.recreateGroup()
                }
            }.onFailure { log("${label(action)} failed: ${it.javaClass.simpleName}") }
            return true
        } finally {
            busy.set(false)
        }
    }

    fun status(nowMs: Long = clock()): SelfHealStatus = synchronized(lock) {
        SelfHealStatus(
            watching = watching,
            proxyRestarts = proxy.count,
            groupRecreates = group.count,
            manualRepairs = manualCount,
            budgetUsed = budget.used(nowMs),
            budgetMax = config.budgetMax,
            pausedUntilMs = budget.nextFreeAtMs(nowMs),
            waitingForNetwork = !debouncer.settled(nowMs),
            lastAction = lastAction,
            lastActionAtMs = lastActionAtMs,
        )
    }

    /** Under [lock]. True when [c] should be repaired now; books the attempt if so. */
    private fun decide(c: Component, healthy: Boolean, nowMs: Long, action: Action): Boolean {
        if (healthy) {
            c.onHealthy(nowMs, config.stableResetMs)
            return false
        }
        c.healthySinceMs = -1L
        c.missingTicks++
        if (action == Action.RECREATE_GROUP && c.missingTicks < config.groupMissingTicks) return false
        if (nowMs < c.nextAttemptAtMs) return false
        if (!budget.tryAcquire(nowMs)) {
            if (!budgetPausedLogged) {
                budgetPausedLogged = true
                log("auto-repair paused: ${config.budgetMax} repairs in ${config.budgetWindowMs / 60_000} min")
            }
            return false
        }
        budgetPausedLogged = false
        c.count++
        c.nextAttemptAtMs = nowMs + c.backoff.next()
        lastAction = label(action)
        lastActionAtMs = nowMs
        return true
    }

    private fun label(a: Action) = when (a) {
        Action.RESTART_PROXY -> "proxy restart"
        Action.RECREATE_GROUP -> "Wi-Fi Direct restart"
    }

    companion object {
        const val TAG = "TxSelfHeal"
    }
}
