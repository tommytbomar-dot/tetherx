package dev.tetherx.app.service

import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.BatteryManager
import android.os.Build
import android.os.PowerManager
import android.util.Log

/**
 * Pauses the hotspot when the phone is too hot or the battery is nearly flat, and resumes
 * when the condition clears. [poll] is called from the service's ticker; it reads the current
 * thermal status and battery level and calls [onReasonChanged] only when the reason changes.
 * Never throws.
 */
class AutoPauseMonitor(
    context: Context,
    private val onReasonChanged: (String?) -> Unit,
) {
    private val appContext = context.applicationContext

    @Volatile
    var reason: String? = null
        private set

    fun poll() {
        runCatching {
            val next = decide(reason, readThermalStatus(), readBatteryPct(), readCharging())
            if (next != reason) {
                reason = next
                onReasonChanged(next)
            }
        }.onFailure { runCatching { Log.w(TAG, "auto-pause poll failed", it) } }
    }

    /** Forget the current reason without notifying (hotspot turned off). */
    fun reset() {
        reason = null
    }

    private fun readThermalStatus(): Int {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return THERMAL_NONE
        return runCatching {
            appContext.getSystemService(PowerManager::class.java)?.currentThermalStatus ?: THERMAL_NONE
        }.getOrDefault(THERMAL_NONE)
    }

    private fun readBatteryPct(): Int = runCatching {
        val bm = appContext.getSystemService(BatteryManager::class.java)
        val prop = bm?.getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY) ?: -1
        if (prop in 0..100) {
            prop
        } else {
            val sticky = appContext.registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
            val level = sticky?.getIntExtra(BatteryManager.EXTRA_LEVEL, -1) ?: -1
            val scale = sticky?.getIntExtra(BatteryManager.EXTRA_SCALE, -1) ?: -1
            if (level >= 0 && scale > 0) (level * 100) / scale else -1
        }
    }.getOrDefault(-1)

    private fun readCharging(): Boolean = runCatching {
        appContext.getSystemService(BatteryManager::class.java)?.isCharging ?: true
    }.getOrDefault(true)

    companion object {
        private const val TAG = "TetherX.AutoPause"

        // PowerManager.THERMAL_STATUS_* values (stable platform constants).
        const val THERMAL_NONE = 0
        const val THERMAL_SEVERE = 3

        const val PAUSE_BATTERY_PCT = 10
        /** Hysteresis: once paused for battery, resume only at this level (or when charging). */
        const val RESUME_BATTERY_PCT = 15

        const val REASON_THERMAL = "Phone is too hot"
        const val REASON_BATTERY = "Battery low"

        /**
         * Pure decision. [batteryPct] < 0 means unknown (never pauses). Thermal wins over battery.
         * Returns the auto-pause reason, or null when the hotspot may run.
         */
        fun decide(current: String?, thermalStatus: Int, batteryPct: Int, charging: Boolean): String? {
            if (thermalStatus >= THERMAL_SEVERE) return REASON_THERMAL
            val threshold = if (current == REASON_BATTERY) RESUME_BATTERY_PCT - 1 else PAUSE_BATTERY_PCT
            if (!charging && batteryPct in 0..threshold) return REASON_BATTERY
            return null
        }
    }
}
