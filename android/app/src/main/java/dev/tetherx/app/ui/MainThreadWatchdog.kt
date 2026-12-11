package dev.tetherx.app.ui

import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.util.Log
import dev.tetherx.app.diag.DiagnosticsHub

/**
 * Logs the main thread's stack when it stops responding for [stallMs], before Android's
 * 5 s ANR. Cheap: one posted Runnable per second. Logged under tag "TxStall".
 */
object MainThreadWatchdog {
    @Volatile private var started = false
    @Volatile private var lastPong = SystemClock.uptimeMillis()

    fun start(stallMs: Long = 2_500L) {
        if (started) return
        started = true
        val main = Handler(Looper.getMainLooper())
        val mainThread = Looper.getMainLooper().thread
        Thread({
            var reported = 0L
            while (true) {
                main.post { lastPong = SystemClock.uptimeMillis() }
                try { Thread.sleep(1_000L) } catch (_: InterruptedException) { return@Thread }
                val stalled = SystemClock.uptimeMillis() - lastPong
                if (stalled >= stallMs && SystemClock.uptimeMillis() - reported > 900L) {
                    reported = SystemClock.uptimeMillis()
                    val sb = StringBuilder("main thread stalled ${stalled}ms\n")
                    mainThread.stackTrace.take(60).forEach { sb.append("  at ").append(it).append('\n') }
                    Log.w("TxStall", sb.toString())
                    // Same report into the diagnostics log / Doctor (survives as a persisted warning).
                    runCatching { DiagnosticsHub.recordStall(stalled, sb.toString()) }
                }
            }
        }, "tx-main-watchdog").apply { isDaemon = true; priority = Thread.MAX_PRIORITY }.start()
    }
}
