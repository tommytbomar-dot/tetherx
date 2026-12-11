package dev.tetherx.app.diag

import java.io.File
import java.security.SecureRandom
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/** Fixed-size line ring: the newest [capacity] lines, oldest dropped first. Thread-safe. */
class RingLog(private val capacity: Int = DEFAULT_CAPACITY, private val maxLineChars: Int = 1_000) {
    private val buf = arrayOfNulls<String>(capacity)
    private var head = 0
    private var size = 0

    @Synchronized
    fun add(line: String) {
        buf[head] = if (line.length > maxLineChars) line.take(maxLineChars) + "…" else line
        head = (head + 1) % capacity
        if (size < capacity) size++
    }

    /** Oldest first. */
    @Synchronized
    fun snapshot(): List<String> {
        val out = ArrayList<String>(size)
        val start = (head - size + capacity) % capacity
        for (i in 0 until size) out.add(buf[(start + i) % capacity]!!)
        return out
    }

    @Synchronized
    fun clear() {
        buf.fill(null)
        head = 0
        size = 0
    }

    companion object {
        const val DEFAULT_CAPACITY = 500
    }
}

/**
 * Size-capped append-only file for warnings that must survive a kill (stalls, thread alarms,
 * self-heal actions). One rotation: <name> -> <name>.1. Never throws.
 */
class EventFile(private val file: File, private val maxBytes: Long = 128 * 1024L) {
    @Synchronized
    fun append(line: String) {
        runCatching {
            file.parentFile?.mkdirs()
            if (file.length() > maxBytes) {
                val old = File(file.parentFile, file.name + ".1")
                old.delete()
                file.renameTo(old)
            }
            file.appendText(line + "\n", Charsets.UTF_8)
        }
    }

    /** Last [n] lines across the rotated and current file, oldest first. */
    @Synchronized
    fun tail(n: Int): List<String> = runCatching {
        val old = File(file.parentFile, file.name + ".1")
        val lines = ArrayList<String>()
        if (old.isFile) lines.addAll(old.readLines(Charsets.UTF_8))
        if (file.isFile) lines.addAll(file.readLines(Charsets.UTF_8))
        lines.takeLast(n)
    }.getOrDefault(emptyList())
}

/**
 * The app's diagnostics log: the last 500 lines in memory, redacted at write time (no URLs,
 * hashed MAC/IP). Warnings and errors are also handed to [persist] so they survive a freeze.
 * Mirrors to logcat. Safe from any thread and in JVM tests (logcat calls are guarded).
 */
object DiagLog {
    private val ring = RingLog()
    @Volatile var redactor: Redactor = Redactor(randomSalt())
    /** Set by [DiagnosticsHub]; called (off the calling thread by the hub) for W/E lines. */
    @Volatile var persist: ((String) -> Unit)? = null
    @Volatile var clock: () -> Long = System::currentTimeMillis

    fun i(tag: String, msg: String) {
        record('I', tag, msg)
        runCatching { android.util.Log.i(tag, msg) }
    }

    fun w(tag: String, msg: String, t: Throwable? = null) {
        record('W', tag, msg, t)
        runCatching { android.util.Log.w(tag, msg, t) }
    }

    fun lines(): List<String> = ring.snapshot()

    internal fun clearForTest() = ring.clear()

    /** Adds to the ring without echoing to logcat (for callers that already logged it). */
    fun record(level: Char, tag: String, msg: String, t: Throwable? = null) {
        val raw = if (t == null) msg else "$msg | ${t.javaClass.simpleName}: ${t.message.orEmpty()}"
        val text = runCatching { redactor.redact(raw) }.getOrDefault("<redaction failed>")
        val stamp = formatTime(clock())
        val parts = text.split('\n')
        ring.add("$stamp $level/$tag: ${parts[0]}")
        for (i in 1 until parts.size) ring.add("    ${parts[i]}")
        if (level != 'I') persist?.let { sink -> runCatching { sink("$stamp $level/$tag: ${text.replace('\n', '|')}") } }
    }

    fun formatTime(epochMs: Long): String =
        SimpleDateFormat("MM-dd HH:mm:ss.SSS", Locale.US).format(Date(epochMs))

    internal fun randomSalt(): String {
        val b = ByteArray(16)
        SecureRandom().nextBytes(b)
        return b.joinToString("") { "%02x".format(it) }
    }
}
