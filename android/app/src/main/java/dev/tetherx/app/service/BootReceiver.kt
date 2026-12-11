package dev.tetherx.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import androidx.core.content.ContextCompat

/**
 * Brings the Wi-Fi Direct hotspot back after a reboot or app update, but only if the user left
 * it on (TetherXService hotspot pref), did not press "Stop sharing", and the Wi-Fi Direct
 * permission is still granted.
 *
 * BOOT_COMPLETED and MY_PACKAGE_REPLACED are FGS background-start exemptions, and the
 * Android 15+ boot ban covers only dataSync/camera/mediaPlayback/phoneCall/mediaProjection/
 * microphone, so a `connectedDevice` FGS is allowed here (see research feasibility.md section 6).
 * If Wi-Fi is not up yet, the service watchdog re-requests the group with backoff.
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        val action = intent?.action ?: return
        if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        runCatching {
            if (!TetherXService.shouldRestoreHotspot(context)) return
            if (TetherXService.stateFlow.value.running && TetherXService.stateFlow.value.wifiDirectHotspotEnabled) return
            val start = Intent(context, TetherXService::class.java)
                .setAction(TetherXService.ACTION_START_WIFI_DIRECT)
            ContextCompat.startForegroundService(context, start)
            runCatching { Log.i(TAG, "restoring hotspot after $action") }
        }.onFailure { runCatching { Log.w(TAG, "boot restore failed", it) } }
    }

    private companion object {
        const val TAG = "TetherX.Boot"
    }
}
