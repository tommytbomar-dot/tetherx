package dev.tetherx.app.ui.activity

import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.ui.devices.isLoopback
import java.util.Locale

/** Period picker on the Activity tab. */
enum class ActivityPeriod(val label: String, val days: Int) {
    TODAY("Today", 1),
    WEEK("7 days", 7),
    MONTH("30 days", 30),
}

/** Totals for one day (zero-filled when nothing was recorded). */
data class DayTotal(val day: String, val rxBytes: Long, val txBytes: Long) {
    val total: Long get() = rxBytes + txBytes
}

/** One device's share of a period. [share] is relative to the top device (0..1). */
data class DeviceUsage(
    val address: String,
    val name: String,
    val rxBytes: Long,
    val txBytes: Long,
    val share: Float,
) {
    val total: Long get() = rxBytes + txBytes
}

/** Sums all devices per day for each of [days] (in that order). */
fun dailyTotals(usage: List<DailyUsage>, days: List<String>): List<DayTotal> {
    val wanted = days.toHashSet()
    val rx = HashMap<String, Long>()
    val tx = HashMap<String, Long>()
    for (u in usage) {
        if (u.day !in wanted || isLoopback(u.address)) continue
        rx[u.day] = (rx[u.day] ?: 0L) + u.rxBytes.coerceAtLeast(0)
        tx[u.day] = (tx[u.day] ?: 0L) + u.txBytes.coerceAtLeast(0)
    }
    return days.map { DayTotal(it, rx[it] ?: 0L, tx[it] ?: 0L) }
}

/** Per-device totals across [days], biggest first; devices with no traffic are dropped. */
fun deviceBreakdown(
    usage: List<DailyUsage>,
    days: List<String>,
    profiles: Map<String, DeviceProfile>,
): List<DeviceUsage> {
    val wanted = days.toHashSet()
    val rx = HashMap<String, Long>()
    val tx = HashMap<String, Long>()
    for (u in usage) {
        if (u.day !in wanted || isLoopback(u.address)) continue
        rx[u.address] = (rx[u.address] ?: 0L) + u.rxBytes.coerceAtLeast(0)
        tx[u.address] = (tx[u.address] ?: 0L) + u.txBytes.coerceAtLeast(0)
    }
    val rows = rx.keys.map { a ->
        val name = profiles[a]?.name?.trim().orEmpty().ifEmpty { a }
        DeviceUsage(a, name, rx[a] ?: 0L, tx[a] ?: 0L, 0f)
    }.filter { it.total > 0 }
        .sortedWith(compareByDescending<DeviceUsage> { it.total }.thenBy { it.name.lowercase(Locale.US) })
    val max = rows.firstOrNull()?.total ?: return emptyList()
    return rows.map { it.copy(share = (it.total.toDouble() / max).toFloat()) }
}
