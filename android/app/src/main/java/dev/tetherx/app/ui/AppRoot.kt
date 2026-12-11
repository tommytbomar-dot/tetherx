package dev.tetherx.app.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Devices
import androidx.compose.material.icons.outlined.Home
import androidx.compose.material.icons.outlined.Insights
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.rounded.Devices
import androidx.compose.material.icons.rounded.Home
import androidx.compose.material.icons.rounded.Insights
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.Badge
import androidx.compose.material3.BadgedBox
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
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
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.net.SplitTunnelStore
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.activity.ActivityScreen
import dev.tetherx.app.ui.devices.DevicesScreen
import dev.tetherx.app.ui.doctor.DoctorScreen
import dev.tetherx.app.ui.home.HomeScreen
import dev.tetherx.app.ui.settings.SettingsScreen
import dev.tetherx.app.ui.settings.SettingsUi
import kotlinx.coroutines.launch

enum class MainTab(val label: String, val selectedIcon: ImageVector, val icon: ImageVector) {
    HOME("Home", Icons.Rounded.Home, Icons.Outlined.Home),
    DEVICES("Devices", Icons.Rounded.Devices, Icons.Outlined.Devices),
    ACTIVITY("Activity", Icons.Rounded.Insights, Icons.Outlined.Insights),
    SETTINGS("Settings", Icons.Rounded.Settings, Icons.Outlined.Settings),
}

/** Root screen: 4-tab bottom navigation, snackbar host, fade-through tab switch, Split Tunnel sub-page. */
@Composable
fun AppRoot(
    state: ServiceState,
    readiness: ReadinessState,
    actions: TetherXActions,
    selectedMode: String,
    splitTunnelStore: SplitTunnelStore,
    currentPolicy: SplitTunnelPolicy,
) {
    var selectedTab by rememberSaveable { mutableStateOf(MainTab.HOME) }
    var splitTunnelOpen by rememberSaveable { mutableStateOf(false) }
    var doctorOpen by rememberSaveable { mutableStateOf(false) }
    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    val tabStateHolder = rememberSaveableStateHolder()

    val onCopy: (String, String) -> Unit = remember(actions) {
        { label, value ->
            actions.copyValue(label, value)
            // Android 13+ shows its own clipboard confirmation.
            if (android.os.Build.VERSION.SDK_INT < 33) {
                scope.launch { snackbarHostState.showSnackbar("$label copied") }
            }
        }
    }
    val openSplitTunnel = remember { { selectedTab = MainTab.SETTINGS; splitTunnelOpen = true } }
    val openDevices = remember { { selectedTab = MainTab.DEVICES } }
    val openSettings = remember { { selectedTab = MainTab.SETTINGS } }
    val openDoctor = remember { { doctorOpen = true } }
    // 0 = tabs, 1 = split tunnel, 2 = Doctor.
    val subPage = when {
        splitTunnelOpen -> 1
        doctorOpen -> 2
        else -> 0
    }

    BackHandler(enabled = splitTunnelOpen) { splitTunnelOpen = false }
    BackHandler(enabled = doctorOpen && !splitTunnelOpen) { doctorOpen = false }
    BackHandler(enabled = subPage == 0 && selectedTab != MainTab.HOME) { selectedTab = MainTab.HOME }

    val embeddedInsets = ScaffoldDefaults.contentWindowInsets.only(WindowInsetsSides.Horizontal + WindowInsetsSides.Top)
    val clientCount = state.wifiDirectClientCount
    val settingsNeedsAttention = !readiness.allReady

    Box(Modifier.fillMaxSize()) {
        AnimatedContent(
            targetState = subPage,
            transitionSpec = {
                if (targetState != 0) {
                    (slideInHorizontally(tween(300)) { it / 4 } + fadeIn(tween(300)))
                        .togetherWith(fadeOut(tween(150)))
                } else {
                    fadeIn(tween(300)).togetherWith(slideOutHorizontally(tween(250)) { it / 4 } + fadeOut(tween(200)))
                }
            },
            label = "subpage",
        ) { page ->
            if (page == 2) {
                DoctorScreen(actions = actions, onBack = { doctorOpen = false })
            } else if (page == 1) {
                SplitTunnelScreen(
                    store = splitTunnelStore,
                    serviceRunning = state.running,
                    onBack = { splitTunnelOpen = false },
                    onPolicySaved = { policy ->
                        actions.policySaved(policy)
                        scope.launch { snackbarHostState.showSnackbar("Split-tunnel policy saved") }
                    },
                )
            } else {
                Scaffold(
                    containerColor = MaterialTheme.colorScheme.surface,
                    bottomBar = {
                        NavigationBar(containerColor = MaterialTheme.colorScheme.surfaceContainer) {
                            MainTab.entries.forEach { tab ->
                                val selected = selectedTab == tab
                                NavigationBarItem(
                                    selected = selected,
                                    onClick = { selectedTab = tab },
                                    alwaysShowLabel = true,
                                    label = { Text(tab.label) },
                                    icon = {
                                        BadgedBox(
                                            badge = {
                                                when {
                                                    tab == MainTab.DEVICES && clientCount > 0 -> Badge(
                                                        modifier = Modifier.semantics { contentDescription = "$clientCount connected" },
                                                    ) { Text("$clientCount") }
                                                    tab == MainTab.SETTINGS && settingsNeedsAttention -> Badge(
                                                        modifier = Modifier.semantics { contentDescription = "Needs attention" },
                                                    )
                                                }
                                            },
                                        ) {
                                            Icon(if (selected) tab.selectedIcon else tab.icon, contentDescription = null)
                                        }
                                    },
                                )
                            }
                        }
                    },
                ) { innerPadding ->
                    AnimatedContent(
                        targetState = selectedTab,
                        transitionSpec = {
                            (fadeIn(tween(210, delayMillis = 90)) + scaleIn(tween(210, delayMillis = 90), initialScale = 0.96f))
                                .togetherWith(fadeOut(tween(90)))
                        },
                        label = "tabs",
                        modifier = Modifier.fillMaxSize().padding(bottom = innerPadding.calculateBottomPadding()),
                    ) { tab ->
                        // Keeps each tab's scroll position and local UI state across tab switches.
                        tabStateHolder.SaveableStateProvider(tab.name) {
                        Box(Modifier.fillMaxSize()) {
                            when (tab) {
                                MainTab.HOME -> HomeScreen(
                                    state = state,
                                    readiness = readiness,
                                    selectedMode = selectedMode,
                                    currentPolicy = currentPolicy,
                                    actions = actions,
                                    onCopy = onCopy,
                                    onOpenDevices = openDevices,
                                    onOpenSplitTunnel = openSplitTunnel,
                                    contentWindowInsets = embeddedInsets,
                                    onOpenDoctor = openDoctor,
                                )
                                MainTab.DEVICES -> DevicesScreen(state, actions, Modifier.fillMaxSize())
                                MainTab.ACTIVITY -> ActivityScreen(
                                    state = state,
                                    actions = actions,
                                    onOpenSettings = openSettings,
                                    modifier = Modifier.fillMaxSize(),
                                )
                                MainTab.SETTINGS -> SettingsScreen(
                                    ui = SettingsUi.from(state, selectedMode, currentPolicy),
                                    readiness = readiness,
                                    actions = actions,
                                    onOpenSplitTunnel = openSplitTunnel,
                                    contentWindowInsets = embeddedInsets,
                                    onOpenDoctor = openDoctor,
                                )
                            }
                        }
                        }
                    }
                }
            }
        }
        SnackbarHost(
            hostState = snackbarHostState,
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .navigationBarsPadding()
                .padding(bottom = if (subPage != 0) 72.dp else 80.dp),
        )
    }
}
