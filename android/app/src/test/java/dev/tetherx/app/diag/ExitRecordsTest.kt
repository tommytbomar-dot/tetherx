package dev.tetherx.app.diag

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.ByteArrayInputStream
import java.io.File

class ExitRecordsTest {

    @get:Rule val tmp = TemporaryFolder()

    private fun anr(pid: Int, ts: Long, trace: String? = "\"main\" prio=5 tid=1 Blocked\n  - waiting to lock <0x1> held by thread 42\n") =
        RawExit(pid, ts, ExitReasons.ANR, "Input dispatching timed out", 100, 200_000L, 300_000L,
            "thr=812 conn=34".toByteArray(), openTrace = { trace?.let { ByteArrayInputStream(it.toByteArray()) } })

    private fun raw(pid: Int, ts: Long, reason: Int, desc: String? = null) = RawExit(pid, ts, reason, desc)

    @Test
    fun classifiesOnlyInterestingDeaths() {
        assertEquals(ExitKind.FREEZE, ExitReasons.classify(ExitReasons.ANR, null))
        assertEquals(ExitKind.CRASH, ExitReasons.classify(ExitReasons.CRASH, null))
        assertEquals(ExitKind.NATIVE_CRASH, ExitReasons.classify(ExitReasons.CRASH_NATIVE, null))
        assertEquals(ExitKind.MEMORY, ExitReasons.classify(ExitReasons.LOW_MEMORY, null))
        assertEquals(ExitKind.MEMORY, ExitReasons.classify(ExitReasons.MEMORY_LIMITER, null))
        assertEquals(ExitKind.MEMORY, ExitReasons.classify(ExitReasons.OTHER, "MemoryLimiter:AnonSwap"))
        assertNull(ExitReasons.classify(ExitReasons.OTHER, "something else"))
        assertNull("user swipe", ExitReasons.classify(10, null))
        assertNull("app update", ExitReasons.classify(16, null))
    }

    @Test
    fun harvestPersistsNewRecordsWithTrace() {
        val store = ExitStore(tmp.newFolder("exits"))
        val source = ExitInfoSource { listOf(anr(100, 5_000L), raw(101, 6_000L, 10), raw(102, 7_000L, ExitReasons.LOW_MEMORY)) }
        val added = ExitHarvester(source, store).harvest()
        assertEquals(listOf(102, 100), added.map { it.pid }) // newest first, user-requested skipped

        val reloaded = ExitStore(store.dir).load()
        assertEquals(2, reloaded.records.size)
        assertEquals(7_000L, reloaded.highWaterMs)
        val a = reloaded.records.first { it.pid == 100 }
        assertEquals("ANR (app not responding)", a.reasonLabel)
        assertEquals("thr=812 conn=34", a.stateSummary)
        assertNotNull(a.traceFile)
        assertTrue(store.readTrace(a)!!.contains("held by thread 42"))
        assertFalse(a.acknowledged)
    }

    @Test
    fun harvestIsIdempotentAndHighWaterBlocksReimport() {
        val store = ExitStore(tmp.newFolder("exits"))
        val list = mutableListOf(anr(100, 5_000L))
        val h = ExitHarvester({ list.toList() }, store)
        assertEquals(1, h.harvest().size)
        assertEquals(0, h.harvest().size)
        // Even if the index loses the record, it isn't imported again.
        store.save(store.load().copy(records = emptyList()))
        assertEquals(0, h.harvest().size)
        list.add(anr(200, 9_000L))
        assertEquals(listOf(200), h.harvest().map { it.pid })
    }

    @Test
    fun traceIsTruncatedAtTheCap() {
        val store = ExitStore(tmp.newFolder("exits"))
        val big = "x".repeat(5_000)
        val added = ExitHarvester({ listOf(anr(1, 1L, big)) }, store, maxTraceBytes = 1_024).harvest()
        val r = added.single()
        assertTrue(r.traceTruncated)
        assertEquals(1_024, r.traceBytes)
        val text = store.readTrace(r)!!
        assertTrue(text.startsWith("x".repeat(1_024)))
        assertTrue(text.contains("truncated"))
        // Exactly at the cap is not "truncated".
        val exact = ExitHarvester({ listOf(anr(2, 2L, "y".repeat(1_024))) }, store, maxTraceBytes = 1_024).harvest().single()
        assertFalse(exact.traceTruncated)
    }

    @Test
    fun missingTraceStillRecordsTheEvent() {
        val store = ExitStore(tmp.newFolder("exits"))
        val r = ExitHarvester({ listOf(anr(1, 1L, trace = null)) }, store).harvest().single()
        assertNull(r.traceFile)
        assertNull(store.readTrace(r))
    }

    @Test
    fun javaCrashClaimsTheStackWrittenByTheHandler() {
        val dir = tmp.newFolder("exits")
        CrashCapture.write(dir, 77, Thread.currentThread(), IllegalStateException("boom"), 1_000L)
        assertTrue(File(dir, ExitStore.pendingCrashName(77)).isFile)
        val store = ExitStore(dir)
        val r = ExitHarvester({ listOf(raw(77, 2_000L, ExitReasons.CRASH)) }, store).harvest().single()
        assertNotNull(r.traceFile)
        assertTrue(store.readTrace(r)!!.contains("IllegalStateException: boom"))
        assertFalse("pending file was claimed", File(dir, ExitStore.pendingCrashName(77)).exists())
    }

    @Test
    fun keepsOnlyTheNewestRecordsAndDeletesOldTraces() {
        val store = ExitStore(tmp.newFolder("exits"))
        val raws = (1..5).map { anr(it, it * 1_000L) }
        ExitHarvester({ raws }, store, maxRecords = 3).harvest()
        val idx = store.load()
        assertEquals(listOf(5, 4, 3), idx.records.map { it.pid })
        val traces = store.dir.listFiles { f -> f.name.startsWith("trace-") }!!.size
        assertEquals(3, traces)
    }

    @Test
    fun acknowledgeSurvivesReload() {
        val store = ExitStore(tmp.newFolder("exits"))
        ExitHarvester({ listOf(anr(1, 1L), anr(2, 2L)) }, store).harvest()
        store.acknowledge("1-1")
        val idx = ExitStore(store.dir).load()
        assertTrue(idx.records.first { it.pid == 1 }.acknowledged)
        assertFalse(idx.records.first { it.pid == 2 }.acknowledged)
        store.acknowledge(null)
        assertTrue(store.load().records.all { it.acknowledged })
    }

    @Test
    fun corruptIndexIsTreatedAsEmpty() {
        val dir = tmp.newFolder("exits")
        File(dir, "index.json").writeText("{not json")
        assertEquals(ExitIndex(), ExitStore(dir).load())
    }

    @Test
    fun throwingSourceNeverThrows() {
        val store = ExitStore(tmp.newFolder("exits"))
        assertTrue(ExitHarvester({ error("binder died") }, store).harvest().isEmpty())
    }

    @Test
    fun processSummaryIsCappedPrintableAscii() {
        val s = ProcessSummary.build(threads = 1_234, connections = 56, session = true, hotspot = false, upstream = "cellular", heals = 2)
        assertEquals("thr=1234 conn=56 usb=1 hs=0 up=cellular heal=2", s)
        assertTrue(s.toByteArray(Charsets.US_ASCII).size <= ProcessSummary.MAX_BYTES)
        val long = ProcessSummary.sanitize("é".repeat(300) + "\n")
        assertEquals(ProcessSummary.MAX_BYTES, long.length)
        assertTrue(long.all { it.code in 0x20..0x7E })
        assertEquals("", ProcessSummary.decode(null))
    }
}
