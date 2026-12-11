package dev.tetherx.app.allowance

import kotlinx.serialization.Serializable
import java.time.ZoneId

/**
 * What happens to guest (Wi-Fi Direct proxy) traffic when the allowance reaches 100%.
 * The USB / ADB session to the user's computer is never paused by the allowance tracker.
 */
@Serializable
enum class AutoPauseMode { OFF, GUESTS }

/**
 * The user's hotspot plan, entered by hand (carrier plans are only readable by carrier apps).
 * Persisted as JSON in SharedPreferences by [AllowanceStore]. Every field has a safe default so
 * older/partial JSON always decodes; read the sanitized accessors ([anchorDay], [ratio],
 * [activeThresholds]) rather than the raw fields.
 */
@Serializable
data class AllowancePlan(
    /** Tracking switched on in Settings. Off by default. */
    val enabled: Boolean = false,
    /** Day of month the billing cycle resets (1..31; clamped to the month's last day). */
    val cycleAnchorDay: Int = 1,
    /** IANA zone the cycle is computed in; blank = follow the phone's time zone. */
    val timeZoneId: String = "",
    /** Hotspot allowance in bytes (binary GB, like the rest of the UI). 0 = not set. */
    val capBytes: Long = 0L,
    /** "Already used this cycle" before TetherX counted it. Applies only to [seedCycleStart]. */
    val seedBytes: Long = 0L,
    /** Cycle key (start date, `yyyy-MM-dd`) the seed belongs to; the seed expires at reset. */
    val seedCycleStart: String = "",
    /** carrier count / TetherX count, from the "carrier says X GB" entry. 1.0 = uncalibrated. */
    val calibrationRatio: Double = 1.0,
    /** Alert thresholds in percent of [capBytes]. */
    val thresholds: List<Int> = DEFAULT_THRESHOLDS,
    /** Pause guest devices at 100%. Off by default. */
    val autoPause: AutoPauseMode = AutoPauseMode.OFF,
) {
    val anchorDay: Int get() = cycleAnchorDay.coerceIn(1, 31)

    val ratio: Double get() = Calibration.sanitize(calibrationRatio)

    val activeThresholds: List<Int> get() = normalizeThresholds(thresholds)

    /** True when there is something to track against. */
    val isTracking: Boolean get() = enabled && capBytes > 0L

    /** The plan's zone, or [systemZone] when blank/invalid. */
    fun zone(systemZone: ZoneId): ZoneId =
        timeZoneId.takeIf { it.isNotBlank() }?.let { runCatching { ZoneId.of(it) }.getOrNull() } ?: systemZone

    /** The seed counts only in the cycle it was entered for. */
    fun seedFor(cycleKey: String): Long =
        if (seedCycleStart.isNotEmpty() && seedCycleStart == cycleKey) seedBytes.coerceAtLeast(0L) else 0L

    /**
     * Fields that change how usage is measured or alerted. When this changes mid-cycle, alerts
     * that are no longer crossed are re-armed (see [AllowanceAlerts.rearm]).
     */
    fun measureFingerprint(): String =
        "$capBytes|$seedBytes|$seedCycleStart|$ratio|${activeThresholds.joinToString(",")}|$anchorDay|$timeZoneId"

    companion object {
        val DEFAULT_THRESHOLDS: List<Int> = listOf(50, 75, 90, 100)

        /** Choices offered in Settings. */
        val THRESHOLD_CHOICES: List<Int> = listOf(25, 50, 75, 80, 90, 95, 100)

        const val BYTES_PER_GB: Long = 1024L * 1024L * 1024L

        fun normalizeThresholds(list: List<Int>): List<Int> = list.filter { it in 1..100 }.distinct().sorted()

        fun gbToBytes(gb: Double): Long =
            if (gb.isFinite() && gb > 0.0) (gb * BYTES_PER_GB).toLong() else 0L
    }
}
