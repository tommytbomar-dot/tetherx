package dev.tetherx.app.data

import kotlinx.coroutines.flow.StateFlow

/** Bytes used by one device on one local calendar day. */
data class DailyUsage(
    /** Local date, `yyyy-MM-dd`. */
    val day: String,
    /** Device IPv4 address. */
    val address: String,
    val rxBytes: Long,
    val txBytes: Long,
)

/**
 * Per-device, per-day traffic totals (for daily caps and usage history UI).
 *
 * Contract:
 * - [record] takes *deltas* since the previous call for that address (never cumulative totals);
 *   negative deltas are ignored. Must be cheap: it is called from the 1 s stats ticker.
 * - [days] returns rows for the most recent [n] days (including today), newest first.
 * - [flow] emits the same data as `days(...)` for the retained window whenever it changes.
 */
interface UsageHistoryStore {
    fun record(address: String, rxDelta: Long, txDelta: Long, atMs: Long)

    fun days(n: Int): List<DailyUsage>

    val flow: StateFlow<List<DailyUsage>>
}
