package dev.tetherx.app.net

import android.content.Context
import java.io.BufferedReader
import java.io.InputStream
import java.io.InputStreamReader
import java.nio.charset.StandardCharsets
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Ad/tracker domain blocklist kept as a sorted [LongArray] of 64-bit FNV-1a hashes
 * (~8 bytes per domain instead of ~150 for a `HashSet<String>`).
 *
 * Loading is lazy: the first [matches] call (or [loadAsync]) starts a background thread
 * and returns false until the list is ready, so a proxy worker never waits on disk I/O.
 * [matches] allocates nothing: it hashes the host and each parent domain in place
 * (`a.b.ads.com` -> `b.ads.com` -> `ads.com` -> `com`).
 *
 * The bundled list is `assets/blocklist/hosts.txt`, StevenBlack unified hosts (MIT, see
 * `assets/blocklist/LICENSE`), one domain per line. `#` comments, blank lines and
 * hosts-file style `0.0.0.0 domain` lines are accepted too.
 */
class HostBlocklist(private val source: () -> InputStream?) {

    @Volatile private var hashes: LongArray? = null
    private val loadStarted = AtomicBoolean(false)

    /** True once the list has been read (an unreadable source counts as an empty list). */
    val isLoaded: Boolean get() = hashes != null

    /** Number of distinct domains loaded (0 until [isLoaded]). */
    val size: Int get() = hashes?.size ?: 0

    /** Starts loading on a background thread if it hasn't started yet. Never blocks. */
    fun loadAsync() {
        if (!loadStarted.compareAndSet(false, true)) return
        Thread({ load() }, "tx-blocklist-load").apply {
            isDaemon = true
            priority = Thread.MIN_PRIORITY
            start()
        }
    }

    /** Loads synchronously on the calling thread (no-op if already loaded). For tests and warm-up. */
    fun loadBlocking() {
        loadStarted.set(true)
        load()
    }

    @Synchronized
    private fun load() {
        if (hashes != null) return
        hashes = runCatching { source()?.use { readHashes(it) } }.getOrNull() ?: LongArray(0)
    }

    /**
     * True if [host] or any parent domain is on the list. Case-insensitive, ignores a
     * trailing dot. Returns false while the list is still loading.
     */
    fun matches(host: String?): Boolean {
        if (host.isNullOrEmpty()) return false
        val arr = hashes ?: run { loadAsync(); return false }
        if (arr.isEmpty()) return false
        var end = host.length
        while (end > 0 && host[end - 1] == '.') end--
        var start = 0
        while (start < end && host[start] == '.') start++
        while (start < end) {
            if (java.util.Arrays.binarySearch(arr, hash(host, start, end)) >= 0) return true
            val dot = host.indexOf('.', start)
            if (dot < 0 || dot >= end) break
            start = dot + 1
        }
        return false
    }

    companion object {
        const val ASSET_PATH = "blocklist/hosts.txt"

        /** Blocklist backed by the bundled asset. Holds only the application context. */
        fun fromAssets(context: Context, path: String = ASSET_PATH): HostBlocklist {
            val app = context.applicationContext ?: context
            return HostBlocklist { app.assets.open(path) }
        }

        /** In-memory list, already loaded. Mostly for tests. */
        fun of(domains: Collection<String>): HostBlocklist {
            val text = domains.joinToString("\n")
            return HostBlocklist { text.byteInputStream(StandardCharsets.UTF_8) }.also { it.loadBlocking() }
        }

        private const val FNV_OFFSET = -0x340d631b7bdddcdbL // 0xcbf29ce484222325
        private const val FNV_PRIME = 0x100000001b3L

        /** FNV-1a 64 over ASCII-lowercased UTF-16 code units of `s[start, end)`. */
        internal fun hash(s: CharSequence, start: Int = 0, end: Int = s.length): Long {
            var h = FNV_OFFSET
            for (i in start until end) {
                var c = s[i].code
                if (c in 'A'.code..'Z'.code) c += 32
                h = (h xor (c and 0xFF).toLong()) * FNV_PRIME
                if (c > 0xFF) h = (h xor (c ushr 8).toLong()) * FNV_PRIME
            }
            return h
        }

        internal fun readHashes(input: InputStream): LongArray {
            // 4K-char reader buffer (8 KB) and 8 KB decoder buffer stay under ART's 12 KB
            // large-object threshold; only the final array is large, and it is kept.
            val reader = BufferedReader(InputStreamReader(input, StandardCharsets.UTF_8), 4096)
            var out = LongArray(16_384)
            var n = 0
            while (true) {
                val raw = reader.readLine() ?: break
                var line = raw.substringBefore('#').trim()
                if (line.isEmpty()) continue
                val ws = line.indexOfFirst { it == ' ' || it == '\t' }
                if (ws > 0) line = line.substring(ws).trim().substringBefore(' ').substringBefore('\t')
                line = line.trimEnd('.')
                if (line.isEmpty() || line == "0.0.0.0" || line == "localhost") continue
                if (n == out.size) out = out.copyOf(out.size * 2)
                out[n++] = hash(line)
            }
            if (n == 0) return LongArray(0)
            java.util.Arrays.sort(out, 0, n)
            var w = 1
            for (i in 1 until n) if (out[i] != out[w - 1]) out[w++] = out[i]
            return if (w == out.size) out else out.copyOf(w)
        }
    }
}
