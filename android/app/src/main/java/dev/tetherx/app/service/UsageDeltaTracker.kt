package dev.tetherx.app.service

import dev.tetherx.app.net.ProxyClientStats

/** Bytes one client moved since the previous [UsageDeltaTracker.update]. */
data class UsageDelta(val address: String, val rxDelta: Long, val txDelta: Long)

/**
 * Turns the proxy's cumulative per-client counters ([ProxyClientStats]) into per-tick deltas for
 * [dev.tetherx.app.data.UsageHistoryStore.record]. A counter that goes backwards (proxy restarted
 * by the watchdog, or a new proxy instance) is treated as a fresh counter: delta = current value.
 * Not thread-safe; call from the stats ticker only.
 */
class UsageDeltaTracker {
    private val last = HashMap<String, Pair<Long, Long>>()

    fun update(stats: List<ProxyClientStats>): List<UsageDelta> {
        val out = ArrayList<UsageDelta>(stats.size)
        val seen = HashSet<String>(stats.size)
        for (s in stats) {
            if (s.address.isBlank()) continue
            seen.add(s.address)
            val (prevRx, prevTx) = last[s.address] ?: (0L to 0L)
            val rx = if (s.rxBytes >= prevRx) s.rxBytes - prevRx else s.rxBytes
            val tx = if (s.txBytes >= prevTx) s.txBytes - prevTx else s.txBytes
            last[s.address] = s.rxBytes to s.txBytes
            if (rx > 0L || tx > 0L) out.add(UsageDelta(s.address, rx.coerceAtLeast(0L), tx.coerceAtLeast(0L)))
        }
        // A client missing from the list means its counters were dropped (proxy restart).
        last.keys.retainAll(seen)
        return out
    }

    /** Forget all baselines (call when the proxy instance is replaced or stopped). */
    fun reset() {
        last.clear()
    }
}
