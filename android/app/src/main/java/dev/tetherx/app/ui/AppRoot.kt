package dev.tetherx.app.ui

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.CallSplit
import androidx.compose.material.icons.rounded.Dashboard
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.ScaffoldDefaults
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.net.SplitTunnelStore
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.status.DashboardScreen
import dev.tetherx.app.ui.status.SettingsInfoScreen
import kotlinx.coroutines.launch

enum class MainTab(val label: String, val icon: ImageVector) {
    DASHBOARD("Status", Icons.Rounded.Dashboard),
    SPLIT_TUNNEL("Split Tunnel", Icons.AutoMirrored.Rounded.CallSplit),
    INFO("Settings", Icons.Rounded.Info),
}

/** Root screen: bottom navigation, snackbar host and the tab switch. */
@Composable
fun AppRoot(
    state: ServiceState,
    readiness: ReadinessState,
    actions: TetherXActions,
    selectedMode: String,
    splitTunnelStore: SplitTunnelStore,
    currentPolicy: SplitTunnelPolicy,
) {
    var selectedTab by remember { mutableStateOf(MainTab.DASHBOARD) }
    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()

    val embeddedContentInsets = ScaffoldDefaults.contentWindowInsets.only(
        WindowInsetsSides.Horizontal + WindowInsetsSides.Top,
    )

    Scaffold(
        snackbarHost = { SnackbarHost(snackbarHostState) },
        bottomBar = {
            NavigationBar {
                MainTab.entries.forEach { tab ->
                    NavigationBarItem(
                        selected = selectedTab == tab,
                        onClick = { selectedTab = tab },
                        icon = { Icon(tab.icon, contentDescription = tab.label) },
                        label = { Text(tab.label) },
                    )
                }
            }
        },
    ) { innerPadding ->
        Box(
            modifier = Modifier
                .fillMaxSize()
                .padding(bottom = innerPadding.calculateBottomPadding()),
        ) {
            when (selectedTab) {
                MainTab.DASHBOARD -> DashboardScreen(
                    serviceState = state,
                    selectedMode = selectedMode,
                    readiness = readiness,
                    currentPolicy = currentPolicy,
                    contentWindowInsets = embeddedContentInsets,
                    onToggleService = actions::toggleService,
                    onToggleWireless = actions::toggleWireless,
                    onToggleWifiDirectHotspot = actions::toggleWifiDirectHotspot,
                    onCopyValue = { label, value ->
                        actions.copyValue(label, value)
                        scope.launch {
                            snackbarHostState.showSnackbar("$label copied")
                        }
                    },
                    onSelectMode = actions::selectMode,
                    onRequestVpnConsent = actions::requestVpnConsent,
                    onRequestNotificationPermission = actions::requestNotificationPermission,
                    onRequestBatteryExemption = actions::requestBatteryExemption,
                    onRequestLocalNetworkPermission = actions::requestLocalNetworkPermission,
                    onRequestWifiDirectPermission = actions::requestWifiDirectPermission,
                    onOpenDeveloperOptions = actions::openDeveloperOptions,
                    onOpenSplitTunnel = { selectedTab = MainTab.SPLIT_TUNNEL },
                )

                MainTab.SPLIT_TUNNEL -> SplitTunnelScreen(
                    store = splitTunnelStore,
                    serviceRunning = state.running,
                    contentWindowInsets = embeddedContentInsets,
                    onPolicySaved = { policy ->
                        actions.policySaved(policy)
                        scope.launch {
                            snackbarHostState.showSnackbar("Split-tunnel policy saved")
                        }
                    },
                )

                MainTab.INFO -> SettingsInfoScreen(
                    serviceState = state,
                    selectedMode = selectedMode,
                    readiness = readiness,
                    currentPolicy = currentPolicy,
                    contentWindowInsets = embeddedContentInsets,
                    onRequestVpnConsent = actions::requestVpnConsent,
                    onRequestNotificationPermission = actions::requestNotificationPermission,
                    onRequestBatteryExemption = actions::requestBatteryExemption,
                    onRequestLocalNetworkPermission = actions::requestLocalNetworkPermission,
                    onOpenDeveloperOptions = actions::openDeveloperOptions,
                    onOpenSplitTunnel = { selectedTab = MainTab.SPLIT_TUNNEL },
                )
            }
        }
    }
}
