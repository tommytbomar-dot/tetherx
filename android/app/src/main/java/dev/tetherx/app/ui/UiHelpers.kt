package dev.tetherx.app.ui

import dev.tetherx.app.net.SplitTunnelMode
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.service.TetherXService
import java.util.Locale

data class InstalledAppItem(
    val packageName: String,
    val label: String,
    val isSystemApp: Boolean,
)

fun formatMbps(mbps: Double): String {
    if (!mbps.isFinite() || mbps <= 0.0) return "0.00 Mbps"
    return when {
        mbps < 10.0 -> String.format(Locale.US, "%.2f Mbps", mbps)
        mbps < 100.0 -> String.format(Locale.US, "%.1f Mbps", mbps)
        else -> String.format(Locale.US, "%.0f Mbps", mbps)
    }
}

fun formatRttMs(rttMs: Double, connected: Boolean): String {
    if (!connected || !rttMs.isFinite() || rttMs <= 0.0) return "--"
    return if (rttMs < 100.0) {
        String.format(Locale.US, "%.1f ms", rttMs)
    } else {
        String.format(Locale.US, "%.0f ms", rttMs)
    }
}

fun formatBytes(bytes: Long): String {
    if (bytes <= 0L) return "0 B"
    val kb = 1024.0
    val mb = kb * 1024.0
    val gb = mb * 1024.0
    return when {
        bytes < 1024L -> "$bytes B"
        bytes < 1024L * 1024L -> String.format(Locale.US, "%.1f KB", bytes / kb)
        bytes < 1024L * 1024L * 1024L -> String.format(Locale.US, "%.1f MB", bytes / mb)
        else -> String.format(Locale.US, "%.2f GB", bytes / gb)
    }
}

fun transportBadgeLabel(transport: String): String = when (transport.trim().lowercase(Locale.US)) {
    "adb" -> "ADB"
    "aoa" -> "AOA"
    "wifi" -> "WI-FI"
    else -> "NONE"
}

fun modeDisplayName(mode: String): String = when (mode.trim().lowercase(Locale.US)) {
    "reverse" -> "PC → Phone"
    "both" -> "Both Ways"
    "lan" -> "USB LAN"
    "forward" -> "Phone → PC"
    else -> "Phone → PC"
}

data class HeroStatusCopy(
    val headline: String,
    val subtext: String,
)

fun heroStatusCopy(state: ServiceState): HeroStatusCopy {
    val mode = TetherXService.normalizeMode(state.mode) ?: "forward"
    if (!state.connected && state.wifiDirectHotspotEnabled) {
        return if (state.wifiDirectActive) {
            val host = state.wifiDirectHost.ifBlank { "192.168.49.1" }
            HeroStatusCopy(
                headline = "Wi-Fi Direct Active (Phone Only)",
                subtext = "Sharing phone data via ${state.wifiDirectSsid.ifBlank { "Wi-Fi Direct" }} • Proxy $host:${state.wifiDirectHttpProxyPort}",
            )
        } else {
            HeroStatusCopy(
                headline = "Starting Wi-Fi Direct...",
                subtext = "Creating standalone Wi-Fi Direct network on this phone",
            )
        }
    }
    return when (state.status.lowercase(Locale.US)) {
        "active" -> when (mode) {
            "forward" -> HeroStatusCopy(
                headline = "Sharing Phone Data → PC",
                subtext = "Your computer is using this phone's internet",
            )
            "reverse" -> HeroStatusCopy(
                headline = "Using PC Internet → Phone",
                subtext = "Apps on this phone are using your computer's internet",
            )
            "both" -> HeroStatusCopy(
                headline = "Sharing Both Ways",
                subtext = "Phone and computer are sharing internet both ways",
            )
            "lan" -> HeroStatusCopy(
                headline = "Private USB LAN Active",
                subtext = "Direct local network between phone and computer",
            )
            else -> HeroStatusCopy(
                headline = "Sharing Phone Data → PC",
                subtext = "Your computer is using this phone's internet",
            )
        }
        "pending_vpn_consent" -> HeroStatusCopy(
            headline = "VPN Permission Needed",
            subtext = "Tap Grant VPN above to enable ${modeDisplayName(mode)}",
        )
        "handshaking" -> HeroStatusCopy(
            headline = "Connecting to Your Computer...",
            subtext = "Setting up the TetherX tunnel",
        )
        "listening" -> HeroStatusCopy(
            headline = "Ready for Your Computer",
            subtext = "Plug in USB cable or pair wirelessly — TetherX PC connects automatically",
        )
        "error" -> HeroStatusCopy(
            headline = "Connection Error",
            subtext = state.lastError?.takeIf { it.isNotBlank() }
                ?: "Check USB cable and tap Start Sharing again",
        )
        else -> if (state.running) {
            HeroStatusCopy(
                headline = "Ready for Your Computer",
                subtext = "Plug in USB cable — TetherX PC connects automatically",
            )
        } else {
            HeroStatusCopy(
                headline = "Paused",
                subtext = "Tap Start Sharing to listen for your computer",
            )
        }
    }
}

fun isHotspotBypassActive(state: ServiceState): Boolean {
    val mode = TetherXService.normalizeMode(state.mode) ?: "forward"
    val tunnelConnected = state.connected && (mode == "forward" || mode == "both")
    val standaloneActive = state.wifiDirectHotspotEnabled && state.wifiDirectActive
    return state.physicalNetworkAvailable && (tunnelConnected || standaloneActive)
}

fun shouldPromptVpnPermission(
    selectedMode: String,
    vpnPrepared: Boolean,
    vpnConsentRequiredBySession: Boolean,
): Boolean {
    if (vpnConsentRequiredBySession) return true
    if (vpnPrepared) return false
    val mode = TetherXService.normalizeMode(selectedMode) ?: "forward"
    return TetherXService.requiresVpn(mode)
}

fun shouldShowReadinessBanner(
    selectedMode: String,
    vpnPrepared: Boolean,
    notificationsGranted: Boolean,
    batteryExempt: Boolean,
    vpnConsentRequiredBySession: Boolean,
): Boolean =
    shouldPromptVpnPermission(selectedMode, vpnPrepared, vpnConsentRequiredBySession) ||
        !notificationsGranted ||
        !batteryExempt

fun filterAndSortApps(
    apps: List<InstalledAppItem>,
    query: String,
    showSystemApps: Boolean,
    selectedPackages: Set<String>,
    selfPackage: String = TetherXService.SELF_PACKAGE,
): List<InstalledAppItem> {
    val trimmedQuery = query.trim().lowercase(Locale.US)
    return apps.asSequence()
        .filter { it.packageName != selfPackage }
        .filter { showSystemApps || !it.isSystemApp }
        .filter { item ->
            trimmedQuery.isEmpty() ||
                item.label.lowercase(Locale.US).contains(trimmedQuery) ||
                item.packageName.lowercase(Locale.US).contains(trimmedQuery)
        }
        .sortedWith(
            compareByDescending<InstalledAppItem> { it.packageName in selectedPackages }
                .thenBy { it.isSystemApp }
                .thenBy { it.label.lowercase(Locale.US) }
                .thenBy { it.packageName.lowercase(Locale.US) },
        )
        .toList()
}

fun togglePackageSelection(selected: Set<String>, packageName: String): Set<String> {
    return if (packageName in selected) {
        selected - packageName
    } else {
        selected + packageName
    }
}

fun policySummaryText(policy: SplitTunnelPolicy): String {
    val count = policy.packages.size
    return when (policy.mode) {
        SplitTunnelMode.ALL -> "All apps routed through VPN (TetherX excluded)"
        SplitTunnelMode.EXCLUDE_SELECTED -> "All apps except $count selected"
        SplitTunnelMode.INCLUDE_SELECTED -> "Only $count selected apps routed"
    }
}
