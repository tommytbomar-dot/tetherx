package dev.tetherx.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import androidx.core.content.ContextCompat

/**
 * Brings the PC wireless bridge and/or the Wi-Fi Direct hotspot back after a reboot or app
 * update, but only if the user left them on (TetherXService prefs) and did not press
 * "Stop sharing"; the hotspot also needs the Wi-Fi Direct permission still granted.
 *
 * BOOT_COMPLETED and MY_PACKAGE_REPLACED are FGS background-start exemptions, and the
 * Android 15+ boot ban covers only dataSync/camera/mediaPlayback/phoneCall/mediaProjection/
 * microphone, so a `connectedDevice` FGS is allowed here (see research feasibility.md section 6).
 * If Wi-Fi is not up yet, the service watchdog re-requests the group with backoff, and the
 * bridge host follows Wi-Fi once it joins.
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        val action = intent?.action ?: return
        if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        runCatching {
            val state = TetherXService.stateFlow.value
            val startAction = restoreAction(
                restoreBridge = TetherXService.shouldRestoreWirelessBridge(context) &&
                    !(state.running && state.wirelessEnabled),
                restoreHotspot = TetherXService.shouldRestoreHotspot(context) &&
                    !(state.running && state.wifiDirectHotspotEnabled),
            ) ?: return
            val start = Intent(context, TetherXService::class.java).setAction(startAction)
            ContextCompat.startForegroundService(context, start)
            runCatching { Log.i(TAG, "restoring ($startAction) after $action") }
        }.onFailure { runCatching { Log.w(TAG, "boot restore failed", it) } }
    }

    internal companion object {
        private const val TAG = "TetherX.Boot"

        /**
         * One start intent is enough: the service's foreground start restores every remembered
         * feature, so the bridge action also brings back a remembered hotspot.
         */
        fun restoreAction(restoreBridge: Boolean, restoreHotspot: Boolean): String? = when {
            restoreBridge -> TetherXService.ACTION_START_WIRELESS
            restoreHotspot -> TetherXService.ACTION_START_WIFI_DIRECT
            else -> null
        }
    }
}
