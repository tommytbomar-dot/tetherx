package dev.tetherx.app.ui

import dev.tetherx.app.allowance.AllowancePlan
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.service.DeviceProfile

/**
 * Every user action the Compose UI can trigger. Implemented by [MainActivity]; screens receive it
 * through [AppRoot]. Add new actions here (append-only) instead of threading new lambdas.
 */
interface TetherXActions {
    /** Start sharing if stopped (in the selected mode), stop if running. */
    fun toggleService()
    fun toggleWireless(enabled: Boolean)
    fun toggleWifiDirectHotspot(enabled: Boolean)
    /** Copy [value] to the clipboard. AppRoot shows the "<label> copied" snackbar. */
    fun copyValue(label: String, value: String)
    fun selectMode(mode: String)
    fun requestVpnConsent()
    fun requestNotificationPermission()
    fun requestBatteryExemption()
    fun requestLocalNetworkPermission()
    fun requestWifiDirectPermission()
    fun openDeveloperOptions()
    fun policySaved(policy: SplitTunnelPolicy)

    // Extension points: each sends one TetherXService intent (no-op when the service isn't running).
    fun setDeviceProfile(p: DeviceProfile)
    fun forgetDevice(address: String)
    fun setAdBlock(enabled: Boolean)
    fun pauseHotspot(paused: Boolean)

    // Hotspot allowance. The plan is saved even when the service is not running.
    /** Save the allowance plan (memory now, disk in the background) and re-evaluate. */
    fun saveAllowancePlan(plan: AllowancePlan)
    /** Lift the allowance auto-pause of guest devices for 1 hour, or until the cycle resets. */
    fun resumeAllowance(forCycle: Boolean)
}
