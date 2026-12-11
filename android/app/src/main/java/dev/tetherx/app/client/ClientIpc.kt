package dev.tetherx.app.client

import android.os.Bundle

/** Upload/download totals reported by hev since the tunnel started. */
data class ClientTraffic(val upBytes: Long = 0L, val downBytes: Long = 0L)

/**
 * Messenger protocol between the UI (main process) and [ClientVpnService] (`:client` process).
 * The service is `exported="false"`, so only this app can bind and send these messages.
 * Payloads are plain Bundles of primitives and strings (no Parcelables, no class loader issues).
 */
object ClientIpc {
    /** UI -> service, `replyTo` set: send status now and after every change. */
    const val MSG_REGISTER = 1

    /** UI -> service, `replyTo` set: stop pushing to this Messenger. */
    const val MSG_UNREGISTER = 2

    /** UI -> service, `replyTo` set: send one status reply (used for the 2 s traffic poll). */
    const val MSG_GET_STATUS = 3

    /** Service -> UI: `data` holds a snapshot written by [toBundle]. */
    const val MSG_STATUS = 100

    private const val KEY_PHASE = "phase"
    private const val KEY_HOST = "host"
    private const val KEY_DETAIL = "detail"
    private const val KEY_ATTEMPT = "attempt"
    private const val KEY_RETRY_MS = "retry_ms"
    private const val KEY_TUNNEL_UP = "tunnel_up"
    private const val KEY_UP = "up_bytes"
    private const val KEY_DOWN = "down_bytes"

    fun toBundle(s: ClientSnapshot, traffic: ClientTraffic): Bundle = Bundle().apply {
        putString(KEY_PHASE, s.phase.name)
        putString(KEY_HOST, s.host)
        putString(KEY_DETAIL, s.detail)
        putInt(KEY_ATTEMPT, s.attempt)
        putLong(KEY_RETRY_MS, s.retryInMs)
        putBoolean(KEY_TUNNEL_UP, s.tunnelUp)
        putLong(KEY_UP, traffic.upBytes)
        putLong(KEY_DOWN, traffic.downBytes)
    }

    fun snapshotFrom(b: Bundle): ClientSnapshot = ClientSnapshot(
        phase = ClientPhase.fromName(b.getString(KEY_PHASE)),
        host = b.getString(KEY_HOST).orEmpty(),
        detail = b.getString(KEY_DETAIL),
        attempt = b.getInt(KEY_ATTEMPT),
        retryInMs = b.getLong(KEY_RETRY_MS),
        tunnelUp = b.getBoolean(KEY_TUNNEL_UP),
    )

    fun trafficFrom(b: Bundle): ClientTraffic = ClientTraffic(b.getLong(KEY_UP), b.getLong(KEY_DOWN))
}
