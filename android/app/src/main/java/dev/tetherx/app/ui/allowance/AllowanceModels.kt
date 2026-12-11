package dev.tetherx.app.ui.allowance

import dev.tetherx.app.allowance.AllowancePlan
import dev.tetherx.app.allowance.AllowanceStatus
import dev.tetherx.app.allowance.AllowanceText
import dev.tetherx.app.allowance.Calibration
import dev.tetherx.app.allowance.CycleMath
import java.time.LocalDate
import java.time.ZoneId
import java.util.Locale

/**
 * Pure text/number shaping for the allowance card and settings (no Compose, unit tested).
 */

enum class AllowanceLevel { OK, WARN, CRITICAL }

fun allowanceLevel(percent: Double): AllowanceLevel = when {
    percent >= 90.0 -> AllowanceLevel.CRITICAL
    percent >= 75.0 -> AllowanceLevel.WARN
    else -> AllowanceLevel.OK
}

fun progressFraction(percent: Double): Float =
    if (!percent.isFinite()) 0f else (percent / 100.0).toFloat().coerceIn(0f, 1f)

/** "12.3 GB of 30.0 GB". */
fun usageLabel(s: AllowanceStatus): String = "${AllowanceText.gb(s.usedBytes)} of ${AllowanceText.gb(s.capBytes)}"

/** "41%" (no decimals; "99%" until it really is 100). */
fun percentLabel(percent: Double): String {
    if (!percent.isFinite() || percent <= 0.0) return "0%"
    val floored = kotlin.math.floor(percent).toInt()
    return "$floored%"
}

/** "Resets Jan 1 · 21 days left" / "Resets tomorrow" / "Resets today". */
fun resetLabel(s: AllowanceStatus, locale: Locale = Locale.getDefault()): String {
    val reset = runCatching { LocalDate.parse(s.resetDate) }.getOrNull() ?: return ""
    val date = AllowanceText.shortDate(reset, locale)
    return when (s.daysLeft) {
        0 -> "Resets today"
        1 -> "Resets tomorrow ($date)"
        else -> "Resets $date · ${s.daysLeft} days left"
    }
}

/** Where the number comes from, so a gap with the carrier's figure is explainable. */
fun sourceLabel(s: AllowanceStatus): String = buildString {
    if (s.officialAvailable) {
        append("Android counted ").append(AllowanceText.gb(s.officialBytes))
        append(" · TetherX counted ").append(AllowanceText.gb(s.liveBytes))
    } else {
        append("TetherX counted ").append(AllowanceText.gb(s.liveBytes))
        append(" (Android's count not available yet)")
    }
    if (s.seedBytes > 0L) append(" · +").append(AllowanceText.gb(s.seedBytes)).append(" entered")
    calibrationLabel(s.ratio)?.let { append(" · ").append(it) }
}

/** "carrier calibration ×1.06", or null when uncalibrated. */
fun calibrationLabel(ratio: Double): String? {
    val r = Calibration.sanitize(ratio)
    if (kotlin.math.abs(r - 1.0) < 0.005) return null
    return String.format(Locale.US, "carrier calibration ×%.2f", r)
}

fun thresholdsLabel(thresholds: List<Int>): String {
    val t = AllowancePlan.normalizeThresholds(thresholds)
    return if (t.isEmpty()) "No alerts" else t.joinToString(", ") { "$it%" }
}

fun anchorLabel(day: Int): String {
    val d = day.coerceIn(1, 31)
    val base = "Day $d of each month"
    return if (d >= 29) "$base (or the month's last day)" else base
}

fun capLabel(capBytes: Long): String = if (capBytes <= 0L) "Not set" else AllowanceText.gb(capBytes)

/** Parses a GB amount typed by the user ("30", "30.5", "30,5"); null if not a positive number. */
fun parseGb(text: String): Double? {
    val t = text.trim().replace(',', '.')
    if (t.isEmpty()) return null
    val v = t.toDoubleOrNull() ?: return null
    return if (v.isFinite() && v > 0.0 && v <= MAX_GB) v else null
}

/** Text field value for a byte count ("30", "12.5"). */
fun gbFieldText(bytes: Long): String {
    if (bytes <= 0L) return ""
    val gb = bytes.toDouble() / AllowancePlan.BYTES_PER_GB
    return if (gb == kotlin.math.floor(gb)) gb.toLong().toString() else String.format(Locale.US, "%.1f", gb)
}

const val MAX_GB = 100_000.0

/** Key of the cycle containing [nowMs] under [plan] (what a seed entered now applies to). */
fun currentCycleKey(plan: AllowancePlan, nowMs: Long, systemZone: ZoneId): String =
    CycleMath.cycleAt(nowMs, plan.anchorDay, plan.zone(systemZone)).key

/**
 * Editing the reset day or time zone changes the current cycle's key; keep an "already used"
 * seed that applied to the current cycle attached to the (re-computed) current cycle.
 */
fun rekeySeed(old: AllowancePlan, new: AllowancePlan, nowMs: Long, systemZone: ZoneId): AllowancePlan {
    val oldKey = currentCycleKey(old, nowMs, systemZone)
    if (old.seedFor(oldKey) <= 0L) return new
    return new.copy(seedCycleStart = currentCycleKey(new, nowMs, systemZone))
}

/** "4.0 GB (this cycle only)" or "None". */
fun seedLabel(plan: AllowancePlan, nowMs: Long, systemZone: ZoneId): String {
    val seed = plan.seedFor(currentCycleKey(plan, nowMs, systemZone))
    return if (seed <= 0L) "None" else "${AllowanceText.gb(seed)} (this cycle only)"
}

/**
 * Hotspot buckets of common US plans, as reported by third-party plan guides in Dec 2026 and NOT
 * verified with the carriers (their own pages could not be checked). Shown only under
 * [PRESETS_NOTE] so users confirm against their plan.
 */
data class CarrierPreset(val carrier: String, val plan: String, val hotspotGb: Int) {
    val label: String get() = "$carrier $plan · $hotspotGb GB"
}

val CARRIER_PRESETS: List<CarrierPreset> = listOf(
    CarrierPreset("Verizon", "Unlimited Plus", 30),
    CarrierPreset("Verizon", "Unlimited Ultimate", 200),
    CarrierPreset("AT&T", "Unlimited Extra 2.0", 50),
    CarrierPreset("AT&T", "Unlimited Premium 2.0", 100),
    CarrierPreset("T-Mobile", "Experience More", 60),
    CarrierPreset("T-Mobile", "Experience Beyond", 250),
)

const val PRESETS_NOTE = "Check your plan: these amounts come from third-party plan guides (Dec 2026) " +
    "and are not verified with the carriers. Plans change often."
