package dev.tetherx.app.service

import android.app.Notification
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import dev.tetherx.app.R
import java.util.Locale

/** Text and actions of the foreground notification, derived purely from [ServiceState]. */
data class NotificationContent(
    val title: String,
    val text: String,
    /** Show Pause/Resume + Stop hotspot buttons. */
    val hotspotActions: Boolean,
    val hotspotPaused: Boolean,
)

/**
 * Builds the ongoing status notification. [content] is pure (unit-tested); [build] wires
 * PendingIntents to TetherXService actions (notification taps are an FGS-start exemption).
 */
object NotificationBuilder {

    fun content(state: ServiceState): NotificationContent {
        val hotspotOn = state.wifiDirectHotspotEnabled
        val devices = state.wifiDirectClientCount
        val speeds = "↓ ${formatSpeed(state.rxMbps)} • ↑ ${formatSpeed(state.txMbps)}"
        val deviceText = devicesLabel(devices)

        val title: String
        val text: String
        when {
            state.vpnConsentRequired -> {
                title = "TetherX: VPN approval needed"
                text = "Tap to approve. Phone → PC sharing keeps working meanwhile."
            }
            state.connected -> {
                title = "Sharing with PC over ${transportLabel(state.transport)}"
                text = buildString {
                    append(speeds)
                    if (hotspotOn) {
                        append(" • ")
                        append(if (state.hotspotPaused) "hotspot paused" else "hotspot $deviceText")
                    }
                }
            }
            hotspotOn && state.hotspotPaused -> {
                title = state.autoPauseReason?.let { "Hotspot paused: $it" } ?: "Hotspot paused"
                text = "${state.wifiDirectSsid.ifBlank { "Wi-Fi Direct" }} • $deviceText connected"
            }
            hotspotOn -> {
                title = if (state.wifiDirectActive) {
                    "Hotspot on • ${state.wifiDirectSsid.ifBlank { "Wi-Fi Direct" }}"
                } else {
                    "Hotspot starting…"
                }
                text = when {
                    state.wifiDirectError != null && !state.wifiDirectActive -> state.wifiDirectError
                    else -> "$speeds • $deviceText"
                }
            }
            state.wirelessEnabled -> {
                title = "Waiting for PC over Wi-Fi"
                text = state.wirelessHost.takeIf { it.isNotBlank() }
                    ?.let { "Pair from the PC app • $it" }
                    ?: "Looking for a Wi-Fi network…"
            }
            else -> {
                title = "Waiting for PC over USB"
                text = "Plug in the USB cable and start TetherX on the PC"
            }
        }
        return NotificationContent(title, text, hotspotActions = hotspotOn, hotspotPaused = state.hotspotPaused)
    }

    fun transportLabel(transport: String): String = when (transport.trim().lowercase(Locale.US)) {
        "adb" -> "USB (ADB)"
        "aoa" -> "USB"
        "wifi" -> "Wi-Fi"
        else -> "USB"
    }

    fun devicesLabel(count: Int): String = if (count == 1) "1 device" else "$count devices"

    fun formatSpeed(mbps: Double): String {
        if (mbps.isNaN() || mbps <= 0.0) return "0 kbps"
        return if (mbps < 1.0) {
            String.format(Locale.US, "%.0f kbps", mbps * 1000.0)
        } else if (mbps < 10.0) {
            String.format(Locale.US, "%.1f Mbps", mbps)
        } else {
            String.format(Locale.US, "%.0f Mbps", mbps)
        }
    }

    fun build(
        context: Context,
        channelId: String,
        content: NotificationContent,
        openAppIntent: Intent,
    ): Notification {
        val flags = PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        val openPending = PendingIntent.getActivity(context, 0, openAppIntent, flags)
        val stopAllPending = PendingIntent.getService(
            context, 1, Intent(context, TetherXService::class.java).setAction(TetherXService.ACTION_STOP), flags,
        )

        val builder = NotificationCompat.Builder(context, channelId)
            .setSmallIcon(R.drawable.ic_stat_tetherx)
            .setContentTitle(content.title)
            .setContentText(content.text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setShowWhen(false)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setContentIntent(openPending)

        if (content.hotspotActions) {
            val pauseIntent = Intent(context, TetherXService::class.java)
                .setAction(TetherXService.ACTION_PAUSE_HOTSPOT)
                .putExtra(TetherXService.EXTRA_ENABLED, !content.hotspotPaused)
            // Distinct request codes so the pause/resume extras are not merged.
            val pausePending = PendingIntent.getService(context, if (content.hotspotPaused) 4 else 3, pauseIntent, flags)
            val stopHotspotPending = PendingIntent.getService(
                context, 5,
                Intent(context, TetherXService::class.java).setAction(TetherXService.ACTION_STOP_WIFI_DIRECT),
                flags,
            )
            builder.addAction(
                if (content.hotspotPaused) android.R.drawable.ic_media_play else android.R.drawable.ic_media_pause,
                if (content.hotspotPaused) "Resume hotspot" else "Pause hotspot",
                pausePending,
            )
            builder.addAction(android.R.drawable.ic_menu_close_clear_cancel, "Stop hotspot", stopHotspotPending)
        }
        builder.addAction(android.R.drawable.ic_menu_close_clear_cancel, "Stop sharing", stopAllPending)
        return builder.build()
    }
}
