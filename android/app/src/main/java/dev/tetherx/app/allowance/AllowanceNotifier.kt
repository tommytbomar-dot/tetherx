package dev.tetherx.app.allowance

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import dev.tetherx.app.R
import dev.tetherx.app.service.TetherXService
import java.time.LocalDate
import java.time.ZoneId
import java.util.Locale

/** Title/text of an allowance notification. Pure, for tests. */
data class AllowanceNotice(val title: String, val text: String, val resumeActions: Boolean)

object AllowanceNotices {

    /**
     * [threshold] null = "guests paused again" (no new threshold). [paused] adds the resume
     * actions and explains that only guest devices are paused.
     */
    fun content(threshold: Int?, s: AllowanceStatus, paused: Boolean, locale: Locale = Locale.getDefault()): AllowanceNotice {
        val zone = runCatching { ZoneId.of(s.zoneId) }.getOrDefault(ZoneId.systemDefault())
        val reset = runCatching { LocalDate.parse(s.resetDate) }.getOrNull()
        val title = when {
            threshold == null -> "Hotspot allowance reached: guest devices paused"
            threshold >= 100 -> "Hotspot allowance used up"
            else -> "Hotspot allowance: $threshold% used"
        }
        val text = buildString {
            append(AllowanceText.gb(s.usedBytes, locale)).append(" of ").append(AllowanceText.gb(s.capBytes, locale))
            if (reset != null) append(" · resets ").append(AllowanceText.shortDate(reset, locale))
            append(". ")
            if (reset != null && s.forecast.kind != Forecast.Kind.REACHED) {
                append(AllowanceText.forecast(s.forecast, reset, zone, locale)).append(' ')
            }
            if (paused) {
                append("Guest devices are paused. USB sharing to your computer keeps working.")
            } else if (threshold != null && threshold >= 100) {
                append("Your carrier may slow hotspot speed until the reset.")
            }
        }.trim()
        return AllowanceNotice(title, text, resumeActions = paused)
    }
}

/**
 * Posts allowance alerts on their own "Data allowance" channel (low importance: visible in the
 * shade, no sound). Resume actions are PendingIntents to TetherXService (not exported), like the
 * existing foreground-notification actions. Never throws.
 */
class AllowanceNotifier(context: Context) : AllowanceAlertSink {

    private val appContext = context.applicationContext
    private val nm: NotificationManager? =
        runCatching { appContext.getSystemService(NotificationManager::class.java) }.getOrNull()

    override fun post(threshold: Int?, status: AllowanceStatus, paused: Boolean) {
        val manager = nm ?: return
        runCatching {
            val notice = AllowanceNotices.content(threshold, status, paused)
            val flags = PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
            val open = Intent().setClassName(appContext, MAIN_ACTIVITY_CLASS)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
            val builder = NotificationCompat.Builder(appContext, CHANNEL_ID)
                .setSmallIcon(R.drawable.ic_stat_tetherx)
                .setContentTitle(notice.title)
                .setContentText(notice.text)
                .setStyle(NotificationCompat.BigTextStyle().bigText(notice.text))
                .setPriority(NotificationCompat.PRIORITY_LOW)
                .setCategory(NotificationCompat.CATEGORY_STATUS)
                .setOnlyAlertOnce(false)
                .setAutoCancel(true)
                .setContentIntent(PendingIntent.getActivity(appContext, REQ_OPEN, open, flags))
            if (notice.resumeActions) {
                builder.addAction(android.R.drawable.ic_media_play, "Resume for 1 hour", resumeIntent(false, REQ_RESUME_HOUR))
                builder.addAction(android.R.drawable.ic_media_play, "Resume for this cycle", resumeIntent(true, REQ_RESUME_CYCLE))
            }
            manager.notify(NOTIFICATION_ID, builder.build())
        }
    }

    override fun cancel() {
        runCatching { nm?.cancel(NOTIFICATION_ID) }
    }

    private fun resumeIntent(forCycle: Boolean, requestCode: Int): PendingIntent {
        val intent = Intent(appContext, TetherXService::class.java)
            .setAction(TetherXService.ACTION_ALLOWANCE_RESUME)
            .putExtra(TetherXService.EXTRA_FOR_CYCLE, forCycle)
        return PendingIntent.getService(
            appContext,
            requestCode,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    companion object {
        const val CHANNEL_ID = "tetherx_allowance"
        const val NOTIFICATION_ID = 1003
        private const val MAIN_ACTIVITY_CLASS = "dev.tetherx.app.ui.MainActivity"
        // Distinct from the foreground notification's request codes (0..5).
        private const val REQ_OPEN = 20
        private const val REQ_RESUME_HOUR = 21
        private const val REQ_RESUME_CYCLE = 22

        /** Low importance: shown in the shade and status bar, never makes a sound. */
        fun createChannel(nm: NotificationManager) {
            val channel = NotificationChannel(CHANNEL_ID, "Data allowance", NotificationManager.IMPORTANCE_LOW).apply {
                description = "Hotspot allowance alerts at your thresholds, with a forecast"
            }
            nm.createNotificationChannel(channel)
        }
    }
}
