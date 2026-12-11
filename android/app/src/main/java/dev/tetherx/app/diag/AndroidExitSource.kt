package dev.tetherx.app.diag

import android.app.ActivityManager
import android.content.Context
import android.os.Build
import androidx.annotation.RequiresApi

/**
 * Reads this package's recent process deaths (Android 11+). Below API 30 there is no such API,
 * so it returns nothing and the freeze card simply never appears.
 */
class AndroidExitSource(private val context: Context) : ExitInfoSource {
    override fun read(max: Int): List<RawExit> {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) return emptyList()
        return read30(max)
    }

    @RequiresApi(Build.VERSION_CODES.R)
    private fun read30(max: Int): List<RawExit> {
        val am = context.getSystemService(ActivityManager::class.java) ?: return emptyList()
        return am.getHistoricalProcessExitReasons(context.packageName, 0, max).map { info ->
            RawExit(
                pid = info.pid,
                timestampMs = info.timestamp,
                reason = info.reason,
                description = info.description,
                importance = info.importance,
                pssKb = info.pss,
                rssKb = info.rss,
                stateSummary = info.processStateSummary,
                openTrace = { runCatching { info.traceInputStream }.getOrNull() },
            )
        }
    }

    companion object {
        /** Stamps the small state blob Android attaches to this process's next exit record. */
        fun setProcessStateSummary(context: Context, summary: String) {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) return
            runCatching {
                context.getSystemService(ActivityManager::class.java)
                    ?.setProcessStateSummary(ProcessSummary.sanitize(summary).toByteArray(Charsets.US_ASCII))
            }
        }
    }
}
