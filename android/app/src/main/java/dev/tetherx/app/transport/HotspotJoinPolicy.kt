package dev.tetherx.app.transport

/**
 * Pure (no Android) state machine for keeping the phone on the laptop's hotspot while the PC
 * wireless bridge is on. [HotspotJoiner] feeds it events and carries out each [Step].
 *
 * Retry pacing after a failed attempt or a lost network: 2 s, 5 s, 10 s, then every 30 s,
 * forever while enabled. A successful join resets the pacing.
 */
class HotspotJoinPolicy {

    enum class Phase {
        /** Bridge off or no laptop hotspot configured: holds no request, never touches Wi-Fi. */
        IDLE,
        /** A network request is filed and waiting for the platform. */
        REQUESTING,
        /** On the laptop's hotspot. */
        JOINED,
        /** Waiting for the next attempt. */
        BACKOFF,
        /** Wi-Fi radio off (an app can't turn it on); re-checked on Wi-Fi state change or the slow tick. */
        WIFI_OFF,
        /** The user is on another Wi-Fi with internet and the radio can't do both: don't steal it. */
        YIELDED,
    }

    /**
     * What the caller must do. [release]: drop the current request (if any) first.
     * [request]: file a new request. [retryAfterMs]: arm the retry timer (null = cancel it).
     */
    data class Step(
        val phase: Phase,
        val release: Boolean = false,
        val request: Boolean = false,
        val retryAfterMs: Long? = null,
    )

    var phase: Phase = Phase.IDLE
        private set

    /** Consecutive failed attempts / losses since the last successful join. */
    var failures: Int = 0
        private set

    val enabled: Boolean get() = phase != Phase.IDLE

    /** Bridge on and a hotspot configured. [conditions] reflects the radio right now. */
    fun start(conditions: Conditions): Step {
        if (enabled) return Step(phase)
        failures = 0
        return attempt(conditions)
    }

    /** Bridge off, config cleared or service stopping: release everything. */
    fun stop(): Step {
        val wasEnabled = enabled
        phase = Phase.IDLE
        failures = 0
        return Step(Phase.IDLE, release = wasEnabled, retryAfterMs = null)
    }

    fun onJoined(): Step {
        if (!enabled) return Step(Phase.IDLE, release = true)
        phase = Phase.JOINED
        failures = 0
        return Step(Phase.JOINED)
    }

    /** The joined network went away, the request timed out / was rejected, or filing it failed. */
    fun onFailed(): Step {
        if (!enabled) return Step(Phase.IDLE, release = true)
        failures++
        phase = Phase.BACKOFF
        return Step(Phase.BACKOFF, release = true, retryAfterMs = backoffDelayMs(failures))
    }

    /** Retry timer fired. */
    fun onRetry(conditions: Conditions): Step {
        if (!enabled) return Step(Phase.IDLE)
        if (phase == Phase.JOINED || phase == Phase.REQUESTING) return Step(phase)
        return attempt(conditions)
    }

    /** Wi-Fi radio switched on/off, or another Wi-Fi network came or went. */
    fun onConditionsChanged(conditions: Conditions): Step {
        if (!enabled) return Step(Phase.IDLE)
        return when (phase) {
            // A filed request survives these; the platform reports loss / timeout itself.
            Phase.JOINED, Phase.REQUESTING, Phase.BACKOFF -> Step(phase)
            Phase.WIFI_OFF, Phase.YIELDED, Phase.IDLE -> attempt(conditions)
        }
    }

    private fun attempt(c: Conditions): Step {
        return when {
            !c.wifiEnabled -> {
                phase = Phase.WIFI_OFF
                Step(Phase.WIFI_OFF, release = true, retryAfterMs = SLOW_RETRY_MS)
            }
            c.userOnOtherInternetWifi && !c.staConcurrencySupported -> {
                phase = Phase.YIELDED
                Step(Phase.YIELDED, release = true, retryAfterMs = SLOW_RETRY_MS)
            }
            else -> {
                phase = Phase.REQUESTING
                Step(Phase.REQUESTING, release = true, request = true)
            }
        }
    }

    /**
     * [wifiEnabled]: Wi-Fi radio on. [userOnOtherInternetWifi]: the primary Wi-Fi is a validated
     * internet network that is not the laptop's hotspot. [staConcurrencySupported]: the device
     * can hold a local-only connection next to the primary one (API 31+).
     */
    data class Conditions(
        val wifiEnabled: Boolean,
        val userOnOtherInternetWifi: Boolean = false,
        val staConcurrencySupported: Boolean = false,
    )

    companion object {
        val FAST_RETRY_MS = longArrayOf(2_000L, 5_000L, 10_000L)
        const val SLOW_RETRY_MS = 30_000L

        /** Delay before the next attempt after [failures] consecutive failures (>= 1). */
        fun backoffDelayMs(failures: Int): Long =
            if (failures in 1..FAST_RETRY_MS.size) FAST_RETRY_MS[failures - 1] else SLOW_RETRY_MS
    }
}
