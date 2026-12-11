package dev.tetherx.app.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.time.LocalDate
import java.time.ZoneId
import java.time.ZoneOffset

class FileUsageHistoryStoreTest {
    @get:Rule val tmp = TemporaryFolder()

    private val zone: ZoneId = ZoneOffset.UTC
    private var now = LocalDate.of(2026, 12, 10).atTime(12, 0).toInstant(ZoneOffset.UTC).toEpochMilli()
    private val day = 86_400_000L

    private fun file() = File(tmp.root, "usage.json")
    private fun store() = FileUsageHistoryStore(file(), zoneProvider = { zone }, nowMs = { now })

    @Test
    fun accumulatesPerDayAndDevice() {
        val s = store()
        s.record("192.168.49.10", 100, 10, now)
        s.record("192.168.49.10", 50, 5, now)
        s.record("192.168.49.11", 7, 3, now)
        s.record("192.168.49.10", -20, -1, now) // negative ignored
        s.record("192.168.49.10", 1000, 0, now - day) // yesterday

        val rows = s.days(2)
        assertEquals(listOf("2026-12-10", "2026-12-10", "2026-12-09"), rows.map { it.day })
        val today10 = rows.first { it.day == "2026-12-10" && it.address == "192.168.49.10" }
        assertEquals(150L, today10.rxBytes)
        assertEquals(15L, today10.txBytes)
        assertEquals(165L, s.dayBytes("192.168.49.10", now))
        assertEquals(1000L, s.dayBytes("192.168.49.10", now - day))
        assertEquals(0L, s.dayBytes("192.168.49.99", now))
        assertEquals(2, s.days(1).size)
    }

    @Test
    fun writesAtMostEvery30sAndOnFlush() {
        val s = store()
        s.record("a", 1, 1, now) // first write (lastWrite=0)
        assertTrue(file().exists())
        val firstLen = file().length()

        s.record("a", 1000, 1000, now + 5_000)
        assertEquals("throttled", firstLen, file().length())
        assertEquals("flow refreshes on write only", 2L, s.flow.value.single().rxBytes + s.flow.value.single().txBytes)

        s.record("a", 1, 1, now + 31_000)
        assertTrue(file().length() > firstLen)
        assertEquals(1002L, s.flow.value.single().rxBytes)

        s.record("a", 5, 0, now + 32_000)
        s.flush()
        assertEquals(1007L, store().days(1).single().rxBytes)
    }

    @Test
    fun reloadsAndPrunesOlderThan90Days() {
        val s = store()
        s.record("a", 1, 0, now - 89 * day)
        s.record("a", 1, 0, now - 90 * day)
        s.record("a", 1, 0, now)
        s.flush()

        val reloaded = store()
        val days = reloaded.days(365).map { it.day }
        assertEquals(listOf("2026-12-10", LocalDate.of(2026, 12, 10).minusDays(89).toString()), days)
        assertFalse(days.contains(LocalDate.of(2026, 12, 10).minusDays(90).toString()))
    }

    @Test
    fun corruptFileStartsEmpty() {
        file().writeText("garbage")
        val s = store()
        assertTrue(s.days(30).isEmpty())
        s.record("a", 3, 4, now)
        s.flush()
        assertEquals(7L, store().dayBytes("a", now))
    }
}
