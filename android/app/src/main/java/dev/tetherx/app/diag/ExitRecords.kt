package dev.tetherx.app.diag

import dev.tetherx.app.data.AtomicJsonFile
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.io.File
import java.io.InputStream

/** What kind of death an exit record describes, phrased for the "TetherX ___ at 14:02" card. */
enum class ExitKind(val verb: String) {
    FREEZE("froze"),
    CRASH("crashed"),
    NATIVE_CRASH("crashed"),
    MEMORY("was closed by Android to free memory"),
}

/** ApplicationExitInfo reason codes (frozen public API values), mirrored for the JVM. */
object ExitReasons {
    const val LOW_MEMORY = 3
    const val CRASH = 4
    const val CRASH_NATIVE = 5
    const val ANR = 6
    const val OTHER = 13
    const val MEMORY_LIMITER = 17

    /** Only the deaths worth a card; user swipes, updates and normal exits return null. */
    fun classify(reason: Int, description: String?): ExitKind? = when (reason) {
        ANR -> ExitKind.FREEZE
        CRASH -> ExitKind.CRASH
        CRASH_NATIVE -> ExitKind.NATIVE_CRASH
        LOW_MEMORY, MEMORY_LIMITER -> ExitKind.MEMORY
        // Android 17 builds before 37.2 report the memory limiter as OTHER + "MemoryLimiter:…".
        OTHER -> if (description?.contains("MemoryLimiter", ignoreCase = true) == true) ExitKind.MEMORY else null
        else -> null
    }

    fun label(reason: Int, description: String? = null): String = when (reason) {
        ANR -> "ANR (app not responding)"
        CRASH -> "crash"
        CRASH_NATIVE -> "native crash"
        LOW_MEMORY -> "low memory kill"
        MEMORY_LIMITER -> "memory limit kill"
        OTHER -> if (description?.contains("MemoryLimiter", ignoreCase = true) == true) "memory limit kill" else "other"
        else -> "reason $reason"
    }
}

/** One harvested process death, persisted under files/diag/exits. */
@Serializable
data class ExitRecord(
    val key: String,
    val pid: Int,
    val timestampMs: Long,
    val reason: Int,
    val reasonLabel: String,
    val description: String = "",
    val importance: Int = 0,
    val pssKb: Long = 0L,
    val rssKb: Long = 0L,
    /** Our setProcessStateSummary blob from just before the death. */
    val stateSummary: String = "",
    /** File name (inside the exits dir) of the copied ANR trace / Java stack, if any. */
    val traceFile: String? = null,
    val traceBytes: Int = 0,
    val traceTruncated: Boolean = false,
    val acknowledged: Boolean = false,
) {
    val kind: ExitKind? get() = ExitReasons.classify(reason, description)
}

@Serializable
data class ExitIndex(
    val records: List<ExitRecord> = emptyList(),
    /** Newest exit timestamp ever examined; older records are never re-imported. */
    val highWaterMs: Long = 0L,
)

/** Raw data from ActivityManager.getHistoricalProcessExitReasons (faked in tests). */
class RawExit(
    val pid: Int,
    val timestampMs: Long,
    val reason: Int,
    val description: String?,
    val importance: Int = 0,
    val pssKb: Long = 0L,
    val rssKb: Long = 0L,
    val stateSummary: ByteArray? = null,
    val openTrace: () -> InputStream? = { null },
)

fun interface ExitInfoSource {
    fun read(max: Int): List<RawExit>
}

/** Index + trace files in [dir]. All methods are blocking file I/O: call off the main thread. */
class ExitStore(val dir: File) {
    private val indexFile = AtomicJsonFile(File(dir, "index.json"))

    @Synchronized
    fun load(): ExitIndex {
        val text = indexFile.read() ?: return ExitIndex()
        return runCatching { JSON.decodeFromString(ExitIndex.serializer(), text) }.getOrDefault(ExitIndex())
    }

    @Synchronized
    fun save(index: ExitIndex): Boolean = indexFile.write(JSON.encodeToString(ExitIndex.serializer(), index))

    fun traceFile(name: String): File = File(dir, name)

    /** First [maxChars] of a record's trace, or null. */
    fun readTrace(record: ExitRecord, maxChars: Int = Int.MAX_VALUE): String? {
        val name = record.traceFile ?: return null
        return runCatching {
            traceFile(name).bufferedReader(Charsets.UTF_8).use { r ->
                val sb = StringBuilder()
                val buf = CharArray(8 * 1024)
                while (sb.length < maxChars) {
                    val n = r.read(buf, 0, minOf(buf.size, maxChars - sb.length))
                    if (n < 0) break
                    sb.append(buf, 0, n)
                }
                sb.toString()
            }
        }.getOrNull()
    }

    @Synchronized
    fun acknowledge(key: String?) {
        val idx = load()
        save(idx.copy(records = idx.records.map { if (key == null || it.key == key) it.copy(acknowledged = true) else it }))
    }

    companion object {
        internal val JSON = Json { ignoreUnknownKeys = true; encodeDefaults = true }
        /** Written by [CrashCapture] for a Java crash; claimed by the next harvest. */
        fun pendingCrashName(pid: Int) = "crash-$pid.txt"
    }
}

/**
 * On each app start: read new exit records, keep ANRs / crashes / memory kills, copy the ANR
 * trace immediately (the system buffer is global and gets overwritten), and persist.
 */
class ExitHarvester(
    private val source: ExitInfoSource,
    private val store: ExitStore,
    private val maxTraceBytes: Int = MAX_TRACE_BYTES,
    private val maxRecords: Int = 20,
) {
    /** Returns the records added by this call (newest first). Never throws. */
    fun harvest(): List<ExitRecord> {
        val raws = runCatching { source.read(16) }.getOrDefault(emptyList())
        val index = store.load()
        if (raws.isEmpty()) return emptyList()
        val known = index.records.mapTo(HashSet()) { it.key }
        val added = ArrayList<ExitRecord>()
        for (raw in raws.sortedBy { it.timestampMs }) {
            val key = "${raw.pid}-${raw.timestampMs}"
            if (key in known || raw.timestampMs <= index.highWaterMs) continue
            val kind = ExitReasons.classify(raw.reason, raw.description) ?: continue
            var traceName: String? = null
            var traceBytes = 0
            var truncated = false
            when (kind) {
                ExitKind.FREEZE -> {
                    val name = "trace-$key.txt"
                    copyCapped(raw.openTrace, store.traceFile(name))?.let { (bytes, cut) ->
                        traceName = name
                        traceBytes = bytes
                        truncated = cut
                    }
                }
                ExitKind.CRASH -> {
                    // Our own uncaught-exception handler left the Java stack for this pid.
                    val pending = store.traceFile(ExitStore.pendingCrashName(raw.pid))
                    val name = "trace-$key.txt"
                    if (pending.isFile && pending.renameTo(store.traceFile(name))) {
                        traceName = name
                        traceBytes = store.traceFile(name).length().toInt()
                    }
                }
                else -> Unit // Native tombstones are binary protobufs; not copied.
            }
            added.add(
                ExitRecord(
                    key = key,
                    pid = raw.pid,
                    timestampMs = raw.timestampMs,
                    reason = raw.reason,
                    reasonLabel = ExitReasons.label(raw.reason, raw.description),
                    description = raw.description.orEmpty().take(500),
                    importance = raw.importance,
                    pssKb = raw.pssKb,
                    rssKb = raw.rssKb,
                    stateSummary = ProcessSummary.decode(raw.stateSummary),
                    traceFile = traceName,
                    traceBytes = traceBytes,
                    traceTruncated = truncated,
                ),
            )
        }
        val high = maxOf(index.highWaterMs, raws.maxOf { it.timestampMs })
        val all = (added + index.records).sortedByDescending { it.timestampMs }
        val keep = all.take(maxRecords)
        all.drop(maxRecords).forEach { r -> r.traceFile?.let { runCatching { store.traceFile(it).delete() } } }
        store.save(ExitIndex(keep, high))
        return added.sortedByDescending { it.timestampMs }
    }

    /** Copies at most [maxTraceBytes]; returns (bytes written, truncated) or null if no trace. */
    private fun copyCapped(open: () -> InputStream?, dest: File): Pair<Int, Boolean>? = runCatching {
        val input = open() ?: return@runCatching null
        input.use { inp ->
            dest.parentFile?.mkdirs()
            dest.outputStream().use { out ->
                val buf = ByteArray(16 * 1024)
                var total = 0
                var truncated = false
                while (true) {
                    val want = minOf(buf.size, maxTraceBytes - total)
                    if (want <= 0) {
                        truncated = inp.read() >= 0
                        break
                    }
                    val n = inp.read(buf, 0, want)
                    if (n < 0) break
                    out.write(buf, 0, n)
                    total += n
                }
                if (truncated) out.write("\n… [trace truncated at ${maxTraceBytes / 1024} KB]\n".toByteArray(Charsets.UTF_8))
                total to truncated
            }
        }
    }.getOrNull()

    companion object {
        const val MAX_TRACE_BYTES = 200 * 1024
    }
}

/**
 * Java-crash capture: writes the stack of an uncaught exception to the exits dir (claimed by
 * the next [ExitHarvester] run), then hands over to the previous handler so the process still
 * dies normally.
 */
object CrashCapture {
    private const val MAX_CHARS = 64 * 1024

    fun install(dir: File, pid: Int, clock: () -> Long = System::currentTimeMillis) {
        val previous = Thread.getDefaultUncaughtExceptionHandler()
        if (previous is Handler) return
        Thread.setDefaultUncaughtExceptionHandler(Handler(dir, pid, clock, previous))
    }

    fun write(dir: File, pid: Int, thread: Thread, error: Throwable, nowMs: Long) {
        runCatching {
            dir.mkdirs()
            val text = buildString {
                append("Uncaught exception in thread \"").append(thread.name).append("\" at ")
                append(DiagLog.formatTime(nowMs)).append('\n')
                append(error.stackTraceToString())
            }.take(MAX_CHARS)
            File(dir, ExitStore.pendingCrashName(pid)).writeText(text, Charsets.UTF_8)
        }
    }

    private class Handler(
        private val dir: File,
        private val pid: Int,
        private val clock: () -> Long,
        private val previous: Thread.UncaughtExceptionHandler?,
    ) : Thread.UncaughtExceptionHandler {
        override fun uncaughtException(t: Thread, e: Throwable) {
            write(dir, pid, t, e, clock())
            previous?.uncaughtException(t, e)
        }
    }
}
