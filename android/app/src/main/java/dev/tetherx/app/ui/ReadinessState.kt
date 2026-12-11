package dev.tetherx.app.ui

/** Device permission/readiness snapshot computed by MainActivity.refreshReadiness(). */
data class ReadinessState(
    val vpnPrepared: Boolean = false,
    val notificationsGranted: Boolean = true,
    val batteryExempt: Boolean = false,
    val localNetworkGranted: Boolean = true,
    val wifiDirectGranted: Boolean = true,
) {
    val allReady: Boolean get() = vpnPrepared && notificationsGranted && batteryExempt
}
