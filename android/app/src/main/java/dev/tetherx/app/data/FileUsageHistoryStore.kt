package dev.tetherx.app.data

import android.content.Context
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.Serializable
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.Json
import java.io.File
import java.time.Instant
import java.time.ZoneId

/**
 * [UsageHistoryStore] keeping per-day, per-device totals in memory and persisting them to an
 * atomically-written JSON file at most every [writeIntervalMs] (and on [flush]).
 * Rows older than [retainDays] days are dropped. [flow] holds the retained window, newest
 * first, and is refreshed when the data is flushed (so at most every [writeIntervalMs]).
 */
class FileUsageHistoryStore(
    file: File,
    private val zoneProvider: () -> ZoneId = { ZoneId.systemDefault() },
    private val retainDays: Int = RETAIN_DAYS,
    private val writeIntervalMs: Long = WRITE_INTERVAL_MS,
    private val nowMs: () -> Long = System::currentTimeMillis,
) : UsageHistoryStore {

    constructor(context: Context) : this(File(context.applicationContext.filesDir, FILE_NAME))

    @Serializable
    private data class Row(val day: String, val address: String, val rx: Long, val tx: Long)

    private class Totals(var rx: Long, var tx: Long)

    private val store = AtomicJsonFile(file)
    private val lock = Any()
    /** day -> address -> totals */
    private val data = HashMap<String, HashMap<String, Totals>>()
    private var dirty = false
    private var lastWriteMs = 0L
    private val _flow = MutableStateFlow<List<DailyUsage>>(emptyList())
    override val flow: StateFlow<List<DailyUsage>> = _flow.asStateFlow()

    init {
        synchronized(lock) {
            loadLocked()
            pruneLocked(nowMs())
            _flow.value = snapshotLocked(retainDays)
        }
    }

    override fun record(address: String, rxDelta: Long, txDelta: Long, atMs: Long) {
        if (address.isBlank()) return
        val rx = rxDelta.coerceAtLeast(0L)
        val tx = txDelta.coerceAtLeast(0L)
        synchronized(lock) {
            if (rx != 0L || tx != 0L) {
                val day = dayKey(atMs)
                val t = data.getOrPut(day) { HashMap() }.getOrPut(address) { Totals(0L, 0L) }
                t.rx += rx
                t.tx += tx
                dirty = true
            }
            if (dirty && atMs - lastWriteMs >= writeIntervalMs) {
                flushLocked(atMs)
            }
        }
    }

    override fun days(n: Int): List<DailyUsage> = synchronized(lock) { snapshotLocked(n) }

    /** rx+tx bytes for [address] on the local day containing [atMs]. */
    fun dayBytes(address: String, atMs: Long = nowMs()): Long = synchronized(lock) {
        data[dayKey(atMs)]?.get(address)?.let { it.rx + it.tx } ?: 0L
    }

    /**
     * rx+tx bytes for [address] on local days >= [fromDay] (`yyyy-MM-dd`), e.g. since the billing
     * cycle started. Cheap (at most [retainDays] map lookups); called from proxy worker threads.
     */
    fun bytesSince(address: String, fromDay: String): Long = synchronized(lock) {
        var total = 0L
        for ((day, m) in data) {
            if (day >= fromDay) m[address]?.let { total += it.rx + it.tx }
        }
        total
    }

    /** Writes pending changes now (call on service stop). */
    fun flush() {
        synchronized(lock) {
            if (dirty) flushLocked(nowMs())
        }
    }

    private fun flushLocked(atMs: Long) {
        pruneLocked(atMs)
        val rows = data.entries.flatMap { (day, m) -> m.map { (addr, t) -> Row(day, addr, t.rx, t.tx) } }
            .sortedWith(compareBy({ it.day }, { it.address }))
        if (store.write(json.encodeToString(ROWS, rows))) {
            dirty = false
        }
        // Even on a failed write, don't retry every tick.
        lastWriteMs = atMs
        _flow.value = snapshotLocked(retainDays)
    }

    private fun snapshotLocked(n: Int): List<DailyUsage> {
        if (n <= 0) return emptyList()
        val today = Instant.ofEpochMilli(nowMs()).atZone(zoneProvider()).toLocalDate()
        val oldest = today.minusDays((n - 1).toLong()).toString()
        return data.entries
            .filter { it.key >= oldest }
            .sortedByDescending { it.key }
            .flatMap { (day, m) ->
                m.entries.sortedBy { it.key }.map { (addr, t) -> DailyUsage(day, addr, t.rx, t.tx) }
            }
    }

    private fun pruneLocked(atMs: Long) {
        val cutoff = Instant.ofEpochMilli(atMs).atZone(zoneProvider()).toLocalDate()
            .minusDays((retainDays - 1).toLong()).toString()
        val removed = data.keys.removeAll { it < cutoff }
        if (removed) dirty = true
    }

    private fun loadLocked() {
        val text = store.read() ?: return
        if (text.isBlank()) return
        runCatching { json.decodeFromString(ROWS, text) }
            .onSuccess { rows ->
                for (r in rows) {
                    if (r.address.isBlank() || !DAY_RE.matches(r.day)) continue
                    val t = data.getOrPut(r.day) { HashMap() }.getOrPut(r.address) { Totals(0L, 0L) }
                    t.rx += r.rx.coerceAtLeast(0L)
                    t.tx += r.tx.coerceAtLeast(0L)
                }
            }
            .onFailure { AtomicJsonFile.logW("corrupt usage history; starting empty", it) }
    }

    private fun dayKey(atMs: Long): String =
        Instant.ofEpochMilli(atMs).atZone(zoneProvider()).toLocalDate().toString()

    companion object {
        const val FILE_NAME = "usage_history.json"
        const val RETAIN_DAYS = 90
        const val WRITE_INTERVAL_MS = 30_000L
        private val DAY_RE = Regex("""\d{4}-\d{2}-\d{2}""")
        private val ROWS = ListSerializer(Row.serializer())
        private val json = Json { ignoreUnknownKeys = true }
    }
}
