package dev.tetherx.app.ui.devices

import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.ui.DeviceKind
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale

/**
 * Pure data shaping for the Devices and Activity tabs. No Compose here so it can be unit tested.
 */

/** Kind of client device, as stored in [DeviceProfile.kind] (by [key]). */
enum class ClientKind(val key: String, val label: String, val guideKind: DeviceKind) {
    TV("tv", "TV", DeviceKind.TV),
    CONSOLE("console", "Console", DeviceKind.CONSOLE),
    LAPTOP("laptop", "Laptop", DeviceKind.COMPUTER),
    PHONE("phone", "Phone", DeviceKind.PHONE),
    TABLET("tablet", "Tablet", DeviceKind.PHONE),
    ROUTER("router", "Router", DeviceKind.ROUTER),
    OTHER("other", "Other", DeviceKind.OTHER),
    ;

    companion object {
        /** Parses a stored kind; also accepts [DeviceKind] names ("COMPUTER"). Blank/unknown -> null. */
        fun parse(raw: String?): ClientKind? {
            val k = raw?.trim()?.lowercase(Locale.US).orEmpty()
            if (k.isEmpty()) return null
            entries.firstOrNull { it.key == k || it.name.lowercase(Locale.US) == k }?.let { return it }
            return when (k) {
                "computer", "pc", "desktop", "mac" -> LAPTOP
                "streaming", "stick" -> TV
                else -> null
            }
        }

        /** Best guess from a device name; [OTHER] when nothing matches. */
        fun guess(name: String): ClientKind {
            val n = name.lowercase(Locale.US)
            fun has(vararg words: String) = words.any { n.contains(it) }
            return when {
                has("tv", "roku", "chromecast", "firestick", "fire stick", "shield", "bravia") -> TV
                has("xbox", "playstation", "ps4", "ps5", "switch", "nintendo", "steam deck", "steamdeck") -> CONSOLE
                has("ipad", "tablet", "tab ", "galaxy tab", "kindle") -> TABLET
                has("iphone", "pixel", "galaxy", "android", "phone", "oneplus", "moto") -> PHONE
                has("laptop", "macbook", "desktop", "-pc", "pc-", "windows", "thinkpad", "imac", "linux") -> LAPTOP
                has("router", "gl.inet", "gl-", "openwrt", "travel") -> ROUTER
                else -> OTHER
            }
        }
    }
}

/** One row of the Devices list: live stats merged with the saved profile. */
data class DeviceItem(
    val address: String,
    val profile: DeviceProfile,
    val displayName: String,
    val kind: ClientKind,
    val online: Boolean,
    val activeConnections: Int,
    val todayRx: Long,
    val todayTx: Long,
    /** Wall-clock ms of the last proxy activity this session, or null if not seen this session. */
    val lastSeenMs: Long?,
    /** Latest `yyyy-MM-dd` with recorded usage, or null. */
    val lastActiveDay: String?,
) {
    val todayTotal: Long get() = todayRx + todayTx
}

/** A device counts as online with open connections or proxy activity within this window. */
const val ONLINE_WINDOW_MS: Long = 2 * 60 * 1000L

private val DAY_FORMAT: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd", Locale.US)

fun isLoopback(address: String): Boolean =
    address == "::1" || address.startsWith("127.") || address.equals("localhost", ignoreCase = true)

/** Local calendar day for [nowMs] in [zone], `yyyy-MM-dd` (same format as [DailyUsage.day]). */
fun todayKey(nowMs: Long, zone: ZoneId): String =
    Instant.ofEpochMilli(nowMs).atZone(zone).toLocalDate().format(DAY_FORMAT)

/** The [n] day keys ending at [today], oldest first. Empty for n <= 0 or an unparseable key. */
fun lastNDays(today: String, n: Int): List<String> {
    if (n <= 0) return emptyList()
    val end = runCatching { LocalDate.parse(today, DAY_FORMAT) }.getOrNull() ?: return emptyList()
    return (n - 1 downTo 0).map { end.minusDays(it.toLong()).format(DAY_FORMAT) }
}

/**
 * Usage history with today's live session bytes filled in for devices that have no history row for
 * [today] yet (e.g. before the history store records anything). Devices that already have a today
 * row keep it as is, so nothing is counted twice. Loopback is dropped.
 */
fun withLiveUsage(usage: List<DailyUsage>, live: List<ProxyClientStats>, today: String): List<DailyUsage> {
    val haveToday = usage.asSequence().filter { it.day == today }.map { it.address }.toHashSet()
    val extra = live.filter { !isLoopback(it.address) && it.address !in haveToday && (it.rxBytes > 0 || it.txBytes > 0) }
        .map { DailyUsage(today, it.address, it.rxBytes, it.txBytes) }
    val base = usage.filter { !isLoopback(it.address) }
    return if (extra.isEmpty()) base else base + extra
}

/**
 * Merges live proxy stats with saved profiles so known-but-offline devices also appear.
 * [usage] should already include live bytes (see [withLiveUsage]).
 * Sorted: online first, then most data today, then name.
 */
fun mergeDevices(
    live: List<ProxyClientStats>,
    profiles: Map<String, DeviceProfile>,
    usage: List<DailyUsage>,
    today: String,
    nowMs: Long,
): List<DeviceItem> {
    val liveBy = live.filter { !isLoopback(it.address) }.associateBy { it.address }
    val todayBy = HashMap<String, Pair<Long, Long>>()
    val lastDay = HashMap<String, String>()
    for (u in usage) {
        if (u.day == today) {
            val (r, t) = todayBy[u.address] ?: (0L to 0L)
            todayBy[u.address] = (r + u.rxBytes) to (t + u.txBytes)
        }
        if (u.rxBytes + u.txBytes > 0) {
            val prev = lastDay[u.address]
            if (prev == null || u.day > prev) lastDay[u.address] = u.day
        }
    }
    val addresses = LinkedHashSet<String>().apply {
        addAll(liveBy.keys)
        profiles.keys.filterTo(this) { !isLoopback(it) }
    }
    return addresses.map { addr ->
        val stats = liveBy[addr]
        val profile = profiles[addr] ?: DeviceProfile(address = addr)
        val name = profile.name.trim()
        val online = stats != null &&
            (stats.activeConnections > 0 || nowMs - stats.lastSeenMs in 0..ONLINE_WINDOW_MS)
        val (rx, tx) = todayBy[addr] ?: (0L to 0L)
        DeviceItem(
            address = addr,
            profile = profile,
            displayName = name.ifEmpty { addr },
            kind = ClientKind.parse(profile.kind) ?: ClientKind.guess(name),
            online = online,
            activeConnections = stats?.activeConnections ?: 0,
            todayRx = rx,
            todayTx = tx,
            lastSeenMs = stats?.lastSeenMs,
            lastActiveDay = lastDay[addr],
        )
    }.sortedWith(
        compareByDescending<DeviceItem> { it.online }
            .thenByDescending { it.todayTotal }
            .thenBy { it.displayName.lowercase(Locale.US) },
    )
}

/** Total bytes (rx + tx) per day for one device, aligned with [days]. */
fun deviceDailySeries(usage: List<DailyUsage>, address: String, days: List<String>): List<Long> {
    val byDay = HashMap<String, Long>()
    for (u in usage) if (u.address == address) byDay[u.day] = (byDay[u.day] ?: 0L) + u.rxBytes + u.txBytes
    return days.map { byDay[it] ?: 0L }
}

/** "Last seen …" text for an offline device. */
fun lastSeenLabel(item: DeviceItem, nowMs: Long, today: String): String {
    item.lastSeenMs?.let { return "Last seen ${formatAgo(nowMs - it)}" }
    val day = item.lastActiveDay ?: return "Not seen yet"
    val yesterday = lastNDays(today, 2).firstOrNull()
    return when (day) {
        today -> "Last seen today"
        yesterday -> "Last seen yesterday"
        else -> "Last seen $day"
    }
}

fun formatAgo(ms: Long): String {
    val s = (ms / 1000).coerceAtLeast(0)
    return when {
        s < 60 -> "just now"
        s < 3600 -> "${s / 60} min ago"
        s < 86_400 -> "${s / 3600} h ago"
        else -> "${s / 86_400} d ago"
    }
}

/** Speed-limit choices in kbps (0 = off). */
val SPEED_LIMIT_OPTIONS_KBPS: List<Int> = listOf(0, 1_000, 5_000, 10_000, 25_000)

/** Daily-cap choices in MB (0 = off). */
val DAILY_CAP_OPTIONS_MB: List<Int> = listOf(0, 500, 1_024, 2_048, 5_120)

/** Billing-cycle cap choices in MB (0 = off). Labels use [dailyCapLabel]. */
val CYCLE_CAP_OPTIONS_MB: List<Int> = listOf(0, 1_024, 5_120, 10_240, 20_480, 51_200)

/** rx+tx bytes for [address] on days >= [fromDay] (`yyyy-MM-dd`), e.g. since the cycle started. */
fun deviceBytesSince(usage: List<DailyUsage>, address: String, fromDay: String): Long {
    if (fromDay.isEmpty()) return 0L
    var total = 0L
    for (u in usage) if (u.address == address && u.day >= fromDay) total += u.rxBytes + u.txBytes
    return total
}

fun speedLimitLabel(kbps: Int): String = when {
    kbps <= 0 -> "Off"
    kbps % 1000 == 0 -> "${kbps / 1000} Mbps"
    kbps >= 1000 -> String.format(Locale.US, "%.1f Mbps", kbps / 1000.0)
    else -> "$kbps kbps"
}

fun dailyCapLabel(mb: Int): String = when {
    mb <= 0 -> "Off"
    mb % 1024 == 0 -> "${mb / 1024} GB"
    mb > 1024 -> String.format(Locale.US, "%.1f GB", mb / 1024.0)
    else -> "$mb MB"
}

/** Short weekday label ("Mon") for a day key; the key itself if unparseable. */
fun shortDayLabel(day: String): String = runCatching {
    LocalDate.parse(day, DAY_FORMAT).dayOfWeek.getDisplayName(java.time.format.TextStyle.SHORT, Locale.getDefault())
}.getOrDefault(day)

/** Each value as a fraction of the largest (all 0 when max is 0). */
fun barFractions(values: List<Long>): List<Float> {
    val max = values.maxOrNull() ?: 0L
    if (max <= 0L) return values.map { 0f }
    return values.map { (it.toDouble() / max).toFloat().coerceIn(0f, 1f) }
}
