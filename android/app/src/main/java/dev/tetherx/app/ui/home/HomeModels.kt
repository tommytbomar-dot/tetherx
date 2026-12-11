package dev.tetherx.app.ui.home

import dev.tetherx.app.service.ServiceState
import java.util.Locale

/** The four visual states of the connect control. */
enum class ConnState { IDLE, CONNECTING, CONNECTED, ERROR }

/**
 * Maps service state to the hero's visual state. Pure for testing.
 * - CONNECTED: tunnel up, or the Wi-Fi Direct hotspot is broadcasting.
 * - ERROR: an error is reported and nothing is connected.
 * - CONNECTING: running but waiting (listening / handshaking / hotspot starting).
 * - IDLE: not running.
 */
fun connStateOf(state: ServiceState): ConnState {
    val hotspotUp = state.wifiDirectHotspotEnabled && state.wifiDirectActive
    return when {
        state.connected || hotspotUp -> ConnState.CONNECTED
        !state.lastError.isNullOrBlank() || state.status.lowercase(Locale.US) == "error" -> ConnState.ERROR
        state.running || state.wifiDirectHotspotEnabled -> ConnState.CONNECTING
        else -> ConnState.IDLE
    }
}

/** "1:04:09" / "4:09" session timer text. Negative input reads as 0. */
fun formatDuration(ms: Long): String {
    val total = (ms / 1000).coerceAtLeast(0)
    val h = total / 3600
    val m = (total % 3600) / 60
    val s = total % 60
    return if (h > 0) {
        String.format(Locale.US, "%d:%02d:%02d", h, m, s)
    } else {
        String.format(Locale.US, "%d:%02d", m, s)
    }
}

/** Password shown as dots of a fixed length, so the mask doesn't leak the real length. */
fun maskSecret(secret: String): String = if (secret.isEmpty()) "" else "••••••••"

/** Splits an Mbps value into number + unit for big-number display ("12.4" + "Mbps", "850" + "Kbps"). */
fun splitRate(mbps: Double): Pair<String, String> {
    if (!mbps.isFinite() || mbps <= 0.0) return "0" to "Mbps"
    return when {
        mbps < 1.0 -> String.format(Locale.US, "%.0f", mbps * 1000.0) to "Kbps"
        mbps < 10.0 -> String.format(Locale.US, "%.2f", mbps) to "Mbps"
        mbps < 100.0 -> String.format(Locale.US, "%.1f", mbps) to "Mbps"
        else -> String.format(Locale.US, "%.0f", mbps) to "Mbps"
    }
}

/** Short segmented-button labels for the 4 sharing modes, in display order. */
data class ModeChoice(val key: String, val short: String, val explainer: String)

val MODE_CHOICES = listOf(
    ModeChoice("forward", "Phone→PC", "Your computer uses this phone's mobile data or Wi-Fi."),
    ModeChoice("reverse", "PC→Phone", "Apps on this phone use your computer's internet. Needs VPN permission."),
    ModeChoice("both", "Both", "Phone and computer share internet both ways. Needs VPN permission."),
    ModeChoice("lan", "LAN", "Private USB network between phone and computer, no internet sharing."),
)
