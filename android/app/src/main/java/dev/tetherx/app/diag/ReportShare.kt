package dev.tetherx.app.diag

import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.content.FileProvider
import java.io.File

/** Builds the report text (blocking: call off the main thread) and hands it to the share sheet. */
object ReportShare {
    private const val INLINE_LIMIT_CHARS = 64 * 1024

    fun buildReport(context: Context, focus: ExitRecord? = null): String {
        val input = ReportInput(
            generatedAtMs = System.currentTimeMillis(),
            appVersion = appVersion(context),
            androidVersion = "${Build.VERSION.RELEASE} (API ${Build.VERSION.SDK_INT})",
            device = "${Build.MANUFACTURER} ${Build.MODEL}",
            report = DiagnosticsHub.doctor.report.value,
            exits = DiagnosticsHub.exitRecords.value,
            focus = focus,
            focusTrace = focus?.let { DiagnosticsHub.readTrace(it, ExitHarvester.MAX_TRACE_BYTES + 1024) },
            logLines = DiagLog.lines(),
            persistedEvents = DiagnosticsHub.persistedEvents(100),
        )
        return ReportBuilder.build(input, DiagLog.redactor)
    }

    /** Blocking file write; returns the share intent (start it on the main thread). */
    fun prepareShareIntent(context: Context, text: String): Intent {
        val dir = File(context.cacheDir, "reports").apply { mkdirs() }
        dir.listFiles()?.forEach { it.delete() } // keep only the newest report
        val file = File(dir, "tetherx-report-${System.currentTimeMillis()}.txt")
        file.writeText(text, Charsets.UTF_8)
        val uri = FileProvider.getUriForFile(context, "${context.packageName}.diagfiles", file)
        val body = if (text.length <= INLINE_LIMIT_CHARS) {
            text
        } else {
            ReportBuilder.summary(DiagnosticsHub.doctor.report.value).let { DiagLog.redactor.redact(it) } +
                "\nFull report attached (${text.length / 1024} KB)."
        }
        val send = Intent(Intent.ACTION_SEND).apply {
            type = "text/plain"
            putExtra(Intent.EXTRA_SUBJECT, "TetherX diagnostics report")
            putExtra(Intent.EXTRA_TEXT, body)
            putExtra(Intent.EXTRA_STREAM, uri)
            clipData = ClipData.newRawUri("report", uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        return Intent.createChooser(send, "Share report").addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    }

    private fun appVersion(context: Context): String = runCatching {
        val pm = context.packageManager
        val info = if (Build.VERSION.SDK_INT >= 33) {
            pm.getPackageInfo(context.packageName, PackageManager.PackageInfoFlags.of(0))
        } else {
            @Suppress("DEPRECATION")
            pm.getPackageInfo(context.packageName, 0)
        }
        val debuggable = (context.applicationInfo.flags and android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE) != 0
        "${info.versionName}${if (debuggable) " debug" else ""}"
    }.getOrDefault("unknown")
}
