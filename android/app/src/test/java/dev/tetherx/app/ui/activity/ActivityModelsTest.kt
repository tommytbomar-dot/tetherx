package dev.tetherx.app.ui.activity

import dev.tetherx.app.data.DailyUsage
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.ui.devices.lastNDays
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ActivityModelsTest {
    private val today = "2027-01-15"
    private val usage = listOf(
        DailyUsage("2027-01-13", "10.0.0.2", 100, 10),
        DailyUsage("2027-01-15", "10.0.0.2", 50, 5),
        DailyUsage("2027-01-15", "10.0.0.3", 300, 30),
        DailyUsage("2027-01-15", "127.0.0.1", 9999, 9999),
        DailyUsage("2026-11-01", "10.0.0.3", 7, 7),
    )

    @Test
    fun dailyTotalsZeroFillAndSkipLoopback() {
        val t = dailyTotals(usage, lastNDays(today, 3))
        assertEquals(listOf("2027-01-13", "2027-01-14", "2027-01-15"), t.map { it.day })
        assertEquals(listOf(110L, 0L, 385L), t.map { it.total })
        assertEquals(350L, t[2].rxBytes)
    }

    @Test
    fun breakdownSortedWithNamesAndShares() {
        val profiles = mapOf("10.0.0.3" to DeviceProfile("10.0.0.3", name = "Xbox"))
        val b = deviceBreakdown(usage, lastNDays(today, 7), profiles)
        assertEquals(listOf("Xbox", "10.0.0.2"), b.map { it.name })
        assertEquals(330L, b[0].total)
        assertEquals(1f, b[0].share)
        assertEquals(165f / 330f, b[1].share, 1e-6f)
    }

    @Test
    fun todayOnlyAndEmptySafe() {
        val b = deviceBreakdown(usage, lastNDays(today, ActivityPeriod.TODAY.days), emptyMap())
        assertEquals(listOf("10.0.0.3", "10.0.0.2"), b.map { it.address })
        assertTrue(deviceBreakdown(emptyList(), lastNDays(today, 30), emptyMap()).isEmpty())
        assertTrue(dailyTotals(emptyList(), lastNDays(today, 30)).all { it.total == 0L })
        assertTrue(dailyTotals(usage, emptyList()).isEmpty())
    }
}
