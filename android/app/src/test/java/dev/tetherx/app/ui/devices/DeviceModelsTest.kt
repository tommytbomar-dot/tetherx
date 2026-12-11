package dev.tetherx.app.ui.devices

import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.ui.DeviceKind
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.ZoneId
import java.time.ZonedDateTime

class DeviceModelsTest {
    private val now = 1_800_000_000_000L
    private val today = "2027-01-15"

    private fun stats(addr: String, rx: Long = 0, tx: Long = 0, active: Int = 0, seenAgoMs: Long = 0) =
        ProxyClientStats(addr, rx, tx, active, now - seenAgoMs)

    @Test
    fun todayKeyUsesZone() {
        val ms = ZonedDateTime.of(2026, 12, 10, 23, 30, 0, 0, ZoneId.of("America/Chicago")).toInstant().toEpochMilli()
        assertEquals("2026-12-10", todayKey(ms, ZoneId.of("America/Chicago")))
        assertEquals("2026-12-11", todayKey(ms, ZoneId.of("UTC")))
    }

    @Test
    fun lastNDaysOldestFirstAcrossMonth() {
        assertEquals(listOf("2026-12-30", "2026-12-31", "2027-01-01"), lastNDays("2027-01-01", 3))
        assertEquals(emptyList<String>(), lastNDays("2027-01-01", 0))
        assertEquals(emptyList<String>(), lastNDays("bogus", 3))
        assertEquals(30, lastNDays(today, 30).size)
    }

    @Test
    fun mergeIncludesOfflineProfilesAndExcludesLoopback() {
        val live = listOf(stats("127.0.0.1", rx = 9), stats("192.168.49.20", rx = 100, active = 2))
        val profiles = mapOf(
            "192.168.49.30" to DeviceProfile("192.168.49.30", name = "Living room TV", kind = "tv", blocked = true),
            "127.0.0.1" to DeviceProfile("127.0.0.1", name = "lo"),
        )
        val usage = withLiveUsage(emptyList(), live, today)
        val items = mergeDevices(live, profiles, usage, today, now)
        assertEquals(listOf("192.168.49.20", "192.168.49.30"), items.map { it.address })
        val first = items[0]
        assertTrue(first.online)
        assertEquals(100L, first.todayRx)
        assertEquals("192.168.49.20", first.displayName)
        assertEquals(2, first.activeConnections)
        val tv = items[1]
        assertFalse(tv.online)
        assertEquals("Living room TV", tv.displayName)
        assertEquals(ClientKind.TV, tv.kind)
        assertTrue(tv.profile.blocked)
        assertNull(tv.lastSeenMs)
    }

    @Test
    fun staleLiveEntryIsOffline() {
        val live = listOf(stats("10.0.0.2", seenAgoMs = ONLINE_WINDOW_MS + 1))
        val item = mergeDevices(live, emptyMap(), emptyList(), today, now).single()
        assertFalse(item.online)
        assertEquals("Last seen 2 min ago", lastSeenLabel(item, now, today))
    }

    @Test
    fun historyTodayIsNotDoubleCountedWithLive() {
        val live = listOf(stats("10.0.0.2", rx = 500, tx = 50, active = 1))
        val history = listOf(
            DailyUsage(today, "10.0.0.2", 400, 40),
            DailyUsage("2027-01-14", "10.0.0.2", 1000, 0),
        )
        val usage = withLiveUsage(history, live, today)
        assertEquals(2, usage.size)
        val item = mergeDevices(live, emptyMap(), usage, today, now).single()
        assertEquals(440L, item.todayTotal)
        assertEquals(today, item.lastActiveDay)
    }

    @Test
    fun sortOnlineThenUsageThenName() {
        val live = listOf(stats("a", rx = 10, active = 1), stats("b", rx = 99, active = 1))
        val profiles = mapOf("c" to DeviceProfile("c", name = "Zed"), "d" to DeviceProfile("d", name = "Amy"))
        val items = mergeDevices(live, profiles, withLiveUsage(emptyList(), live, today), today, now)
        assertEquals(listOf("b", "a", "d", "c"), items.map { it.address })
    }

    @Test
    fun lastSeenFromHistoryDays() {
        val profiles = mapOf("x" to DeviceProfile("x"))
        val y = mergeDevices(emptyList(), profiles, listOf(DailyUsage("2027-01-14", "x", 1, 0)), today, now).single()
        assertEquals("Last seen yesterday", lastSeenLabel(y, now, today))
        val old = mergeDevices(emptyList(), profiles, listOf(DailyUsage("2027-01-02", "x", 1, 0)), today, now).single()
        assertEquals("Last seen 2027-01-02", lastSeenLabel(old, now, today))
        val never = mergeDevices(emptyList(), profiles, emptyList(), today, now).single()
        assertEquals("Not seen yet", lastSeenLabel(never, now, today))
    }

    @Test
    fun kindParseAndGuess() {
        assertEquals(ClientKind.LAPTOP, ClientKind.parse("COMPUTER"))
        assertEquals(ClientKind.TABLET, ClientKind.parse("tablet"))
        assertEquals(ClientKind.CONSOLE, ClientKind.parse("Console"))
        assertNull(ClientKind.parse(""))
        assertNull(ClientKind.parse("toaster"))
        assertEquals(ClientKind.CONSOLE, ClientKind.guess("Tommy's PS5"))
        assertEquals(ClientKind.TABLET, ClientKind.guess("iPad"))
        assertEquals(ClientKind.PHONE, ClientKind.guess("Pixel 8"))
        assertEquals(ClientKind.LAPTOP, ClientKind.guess("MacBook Air"))
        assertEquals(ClientKind.OTHER, ClientKind.guess(""))
        assertEquals(DeviceKind.COMPUTER, ClientKind.LAPTOP.guideKind)
    }

    @Test
    fun dailySeriesZeroFilled() {
        val usage = listOf(
            DailyUsage("2027-01-13", "a", 5, 5),
            DailyUsage("2027-01-15", "a", 1, 2),
            DailyUsage("2027-01-15", "b", 100, 0),
        )
        assertEquals(listOf(10L, 0L, 3L), deviceDailySeries(usage, "a", lastNDays(today, 3)))
    }

    @Test
    fun labelsAndFractions() {
        assertEquals("Off", speedLimitLabel(0))
        assertEquals("5 Mbps", speedLimitLabel(5_000))
        assertEquals("Off", dailyCapLabel(0))
        assertEquals("500 MB", dailyCapLabel(500))
        assertEquals("2 GB", dailyCapLabel(2_048))
        assertEquals(listOf(0, 1_000, 5_000, 10_000, 25_000), SPEED_LIMIT_OPTIONS_KBPS)
        assertEquals(listOf(0, 500, 1_024, 2_048, 5_120), DAILY_CAP_OPTIONS_MB)
        assertEquals(listOf(0f, 0f), barFractions(listOf(0L, 0L)))
        assertEquals(listOf(0.5f, 1f), barFractions(listOf(5L, 10L)))
        assertEquals(emptyList<Float>(), barFractions(emptyList()))
    }
}
