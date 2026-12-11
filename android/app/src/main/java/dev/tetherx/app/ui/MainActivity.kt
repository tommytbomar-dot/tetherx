package dev.tetherx.app.ui

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.hardware.usb.UsbAccessory
import android.hardware.usb.UsbManager
import android.net.Uri
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.os.PowerManager
import android.provider.Settings
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.CallSplit
import androidx.compose.material.icons.rounded.ArrowDownward
import androidx.compose.material.icons.rounded.ArrowUpward
import androidx.compose.material.icons.rounded.BatteryChargingFull
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Dashboard
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Notifications
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Speed
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material.icons.rounded.Usb
import androidx.compose.material.icons.rounded.VpnKey
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material.icons.rounded.Wifi
import androidx.compose.material.icons.rounded.WifiTethering
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.ScaffoldDefaults
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.core.content.IntentCompat
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.net.SplitTunnelStore
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.service.TetherXService
import kotlinx.coroutines.launch

private enum class MainTab(val label: String, val icon: ImageVector) {
    DASHBOARD("Status", Icons.Rounded.Dashboard),
    SPLIT_TUNNEL("Split Tunnel", Icons.AutoMirrored.Rounded.CallSplit),
    INFO("Settings", Icons.Rounded.Info),
}

private data class ReadinessState(
    val vpnPrepared: Boolean = false,
    val notificationsGranted: Boolean = true,
    val batteryExempt: Boolean = false,
    val localNetworkGranted: Boolean = true,
    val wifiDirectGranted: Boolean = true,
) {
    val allReady: Boolean get() = vpnPrepared && notificationsGranted && batteryExempt
}

private const val PERMISSION_ACCESS_LOCAL_NETWORK = "android.permission.ACCESS_LOCAL_NETWORK"

private val TetherXDarkColorScheme = darkColorScheme(
    primary = Color(0xFF38BDF8),
    onPrimary = Color(0xFF042030),
    primaryContainer = Color(0xFF0C3B54),
    onPrimaryContainer = Color(0xFFC5EBFF),
    secondary = Color(0xFF34D399),
    onSecondary = Color(0xFF03281B),
    secondaryContainer = Color(0xFF10382B),
    onSecondaryContainer = Color(0xFFB7F4DB),
    tertiary = Color(0xFFFBBF24),
    background = Color(0xFF0B0F14),
    onBackground = Color(0xFFE6EDF3),
    surface = Color(0xFF0F141B),
    onSurface = Color(0xFFE6EDF3),
    surfaceVariant = Color(0xFF1A222D),
    onSurfaceVariant = Color(0xFF9AA7B8),
    outline = Color(0xFF2D3846),
    error = Color(0xFFF87171),
    errorContainer = Color(0xFF4C1D1D),
    onErrorContainer = Color(0xFFFEE2E2),
)

class MainActivity : ComponentActivity() {

    private val readinessState = mutableStateOf(ReadinessState())
    private val policyState = mutableStateOf(SplitTunnelPolicy())
    private val selectedModeState = mutableStateOf(
        TetherXService.normalizeMode(TetherXService.stateFlow.value.mode) ?: "forward",
    )
    private lateinit var splitTunnelStore: SplitTunnelStore

    private val vpnConsentLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val granted = result.resultCode == Activity.RESULT_OK || VpnService.prepare(this) == null
        refreshReadiness()
        if (granted) {
            notifyServiceAction(TetherXService.ACTION_VPN_CONSENT_GRANTED)
        }
    }

    private val notificationPermissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) {
        refreshReadiness()
    }

    private val wirelessPermissionsLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions(),
    ) {
        refreshReadiness()
        startWirelessMode()
    }

    private val wifiDirectPermissionsLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions(),
    ) {
        refreshReadiness()
        if (hasWifiDirectPermission()) {
            startWifiDirectHotspot()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        splitTunnelStore = SplitTunnelStore(this)
        if (savedInstanceState != null && !TetherXService.stateFlow.value.running) {
            TetherXService.normalizeMode(savedInstanceState.getString(KEY_SELECTED_MODE))?.let { savedMode ->
                selectedModeState.value = savedMode
            }
        }
        refreshReadiness()
        refreshPolicy()
        handleIncomingIntent(
            intent,
            allowAoaAttach = savedInstanceState == null,
            allowAutoStart = savedInstanceState == null,
            isColdLaunch = savedInstanceState == null,
        )

        setContent {
            MaterialTheme(colorScheme = TetherXDarkColorScheme) {
                val serviceState by TetherXService.stateFlow.collectAsState()
                val readiness by readinessState
                val currentPolicy by policyState
                val selectedMode by selectedModeState

                LaunchedEffect(serviceState.running, serviceState.mode) {
                    if (serviceState.running) {
                        TetherXService.normalizeMode(serviceState.mode)?.let { runningMode ->
                            selectedModeState.value = runningMode
                        }
                    }
                }

                val effectiveMode = if (serviceState.running) {
                    TetherXService.normalizeMode(serviceState.mode) ?: selectedMode
                } else {
                    selectedMode
                }

                TetherXRootScreen(
                    serviceState = serviceState,
                    selectedMode = effectiveMode,
                    readiness = readiness,
                    splitTunnelStore = splitTunnelStore,
                    currentPolicy = currentPolicy,
                    onToggleService = {
                        if (serviceState.running) {
                            stopTetherXService()
                        } else {
                            startTetherXService(effectiveMode)
                        }
                    },
                    onToggleWireless = { enabled ->
                        if (enabled) {
                            requestAndStartWirelessMode()
                        } else {
                            stopWirelessMode()
                        }
                    },
                    onToggleWifiDirectHotspot = { enabled ->
                        if (enabled) {
                            requestAndStartWifiDirectHotspot()
                        } else {
                            stopWifiDirectHotspot()
                        }
                    },
                    onCopyValue = { label, value ->
                        val cm = getSystemService(ClipboardManager::class.java)
                        cm?.setPrimaryClip(ClipData.newPlainText(label, value))
                    },
                    onSelectMode = { mode ->
                        val normalized = TetherXService.normalizeMode(mode) ?: return@TetherXRootScreen
                        selectedModeState.value = normalized
                        if (serviceState.running) {
                            val modeIntent = Intent(this, TetherXService::class.java)
                                .setAction(TetherXService.ACTION_SET_MODE)
                                .putExtra(TetherXService.EXTRA_MODE, normalized)
                            startService(modeIntent)
                        }
                    },
                    onRequestVpnConsent = { requestVpnConsent() },
                    onRequestNotificationPermission = { requestNotificationPermission() },
                    onRequestBatteryExemption = { requestBatteryExemption() },
                    onRequestLocalNetworkPermission = { requestLocalNetworkPermission() },
                    onRequestWifiDirectPermission = { requestAndStartWifiDirectHotspot() },
                    onOpenDeveloperOptions = { openDeveloperOptions() },
                    onPolicySaved = { saved ->
                        policyState.value = saved
                    },
                )
            }
        }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putString(KEY_SELECTED_MODE, selectedModeState.value)
    }

    override fun onResume() {
        super.onResume()
        refreshReadiness()
        refreshPolicy()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIncomingIntent(
            intent,
            allowAoaAttach = true,
            allowAutoStart = true,
            isColdLaunch = false,
        )
    }

    private fun handleIncomingIntent(
        intent: Intent?,
        allowAoaAttach: Boolean,
        allowAutoStart: Boolean,
        isColdLaunch: Boolean,
    ) {
        if (intent?.getBooleanExtra(TetherXService.EXTRA_REQUEST_VPN_CONSENT, false) == true) {
            requestVpnConsent()
        }
        val isAoaAttach = intent?.action == UsbManager.ACTION_USB_ACCESSORY_ATTACHED
        if (allowAoaAttach && isAoaAttach) {
            val accessory = IntentCompat.getParcelableExtra(
                intent,
                UsbManager.EXTRA_ACCESSORY,
                UsbAccessory::class.java,
            )
            attachAoaAccessoryToService(accessory)
            return
        }
        if (shouldAutoStartForIntent(
                action = intent?.action,
                hasAutoStartExtra = intent?.getBooleanExtra(EXTRA_AUTO_START, false) == true,
                allowAutoStart = allowAutoStart,
                isColdLaunch = isColdLaunch,
                serviceRunning = TetherXService.stateFlow.value.running,
            )
        ) {
            startTetherXService(selectedModeState.value)
        }
    }

    private fun attachAoaAccessoryToService(accessory: UsbAccessory?) {
        val serviceIntent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_ATTACH_AOA)
            .putExtra(TetherXService.EXTRA_MODE, selectedModeState.value)
        if (accessory != null) {
            serviceIntent.putExtra(UsbManager.EXTRA_ACCESSORY, accessory)
        }
        ContextCompat.startForegroundService(this, serviceIntent)
    }

    private fun startTetherXService(mode: String) {
        val intent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_START)
            .putExtra(TetherXService.EXTRA_MODE, mode)
        ContextCompat.startForegroundService(this, intent)
    }

    private fun stopTetherXService() {
        val intent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_STOP)
        startService(intent)
    }

    private fun requestAndStartWirelessMode() {
        val missing = mutableListOf<String>()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.NEARBY_WIFI_DEVICES) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            missing.add(Manifest.permission.NEARBY_WIFI_DEVICES)
        }
        if (Build.VERSION.SDK_INT >= 36 &&
            ContextCompat.checkSelfPermission(this, PERMISSION_ACCESS_LOCAL_NETWORK) !=
            PackageManager.PERMISSION_GRANTED
        ) {
            missing.add(PERMISSION_ACCESS_LOCAL_NETWORK)
        }
        if (missing.isNotEmpty()) {
            wirelessPermissionsLauncher.launch(missing.toTypedArray())
            return
        }
        startWirelessMode()
    }

    private fun requestLocalNetworkPermission() {
        if (Build.VERSION.SDK_INT >= 36) {
            wirelessPermissionsLauncher.launch(arrayOf(PERMISSION_ACCESS_LOCAL_NETWORK))
        } else {
            refreshReadiness()
        }
    }

    private fun startWirelessMode() {
        val intent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_START_WIRELESS)
            .putExtra(TetherXService.EXTRA_MODE, selectedModeState.value)
        ContextCompat.startForegroundService(this, intent)
    }

    private fun stopWirelessMode() {
        if (!TetherXService.stateFlow.value.running) return
        val intent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_STOP_WIRELESS)
        startService(intent)
    }

    private fun requiredWifiDirectPermissions(): List<String> = buildList {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            add(Manifest.permission.NEARBY_WIFI_DEVICES)
        } else {
            add(Manifest.permission.ACCESS_FINE_LOCATION)
        }
    }

    private fun hasWifiDirectPermission(): Boolean =
        requiredWifiDirectPermissions().all { perm ->
            ContextCompat.checkSelfPermission(this, perm) == PackageManager.PERMISSION_GRANTED
        }

    private fun requestAndStartWifiDirectHotspot() {
        val missing = requiredWifiDirectPermissions().filter { perm ->
            ContextCompat.checkSelfPermission(this, perm) != PackageManager.PERMISSION_GRANTED
        }
        if (missing.isNotEmpty()) {
            wifiDirectPermissionsLauncher.launch(missing.toTypedArray())
            return
        }
        startWifiDirectHotspot()
    }

    private fun startWifiDirectHotspot() {
        val intent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_START_WIFI_DIRECT)
            .putExtra(TetherXService.EXTRA_MODE, selectedModeState.value)
        ContextCompat.startForegroundService(this, intent)
    }

    private fun stopWifiDirectHotspot() {
        if (!TetherXService.stateFlow.value.running) return
        val intent = Intent(this, TetherXService::class.java)
            .setAction(TetherXService.ACTION_STOP_WIFI_DIRECT)
        startService(intent)
    }

    private fun notifyServiceAction(action: String) {
        if (TetherXService.stateFlow.value.running) {
            startService(Intent(this, TetherXService::class.java).setAction(action))
        }
    }

    private fun requestVpnConsent() {
        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent == null) {
            refreshReadiness()
            notifyServiceAction(TetherXService.ACTION_VPN_CONSENT_GRANTED)
        } else {
            vpnConsentLauncher.launch(prepareIntent)
        }
    }

    private fun requestNotificationPermission() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            refreshReadiness()
        }
    }

    @SuppressLint("BatteryLife")
    private fun requestBatteryExemption() {
        val directIntent = Intent(
            Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
            Uri.parse("package:$packageName"),
        )
        val launched = runCatching {
            startActivity(directIntent)
            true
        }.getOrDefault(false)
        if (!launched) {
            runCatching {
                startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
            }
        }
    }

    private fun openDeveloperOptions() {
        val devIntent = Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS)
        val launched = runCatching {
            startActivity(devIntent)
            true
        }.getOrDefault(false)
        if (!launched) {
            runCatching {
                startActivity(Intent(Settings.ACTION_DEVICE_INFO_SETTINGS))
            }
        }
    }

    private fun refreshReadiness() {
        val vpnOk = VpnService.prepare(this) == null
        val notifOk = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            ContextCompat.checkSelfPermission(
                this,
                Manifest.permission.POST_NOTIFICATIONS,
            ) == PackageManager.PERMISSION_GRANTED
        } else {
            true
        }
        val batteryOk = runCatching {
            getSystemService(PowerManager::class.java)
                ?.isIgnoringBatteryOptimizations(packageName) == true
        }.getOrDefault(false)
        val localNetworkOk = if (Build.VERSION.SDK_INT >= 36) {
            ContextCompat.checkSelfPermission(
                this,
                PERMISSION_ACCESS_LOCAL_NETWORK,
            ) == PackageManager.PERMISSION_GRANTED
        } else {
            true
        }

        readinessState.value = ReadinessState(
            vpnPrepared = vpnOk,
            notificationsGranted = notifOk,
            batteryExempt = batteryOk,
            localNetworkGranted = localNetworkOk,
            wifiDirectGranted = hasWifiDirectPermission(),
        )
    }

    private fun refreshPolicy() {
        policyState.value = splitTunnelStore.loadPolicy()
    }

    companion object {
        const val EXTRA_AUTO_START = "auto_start"
        private const val KEY_SELECTED_MODE = "selected_mode"

        internal fun shouldAutoStartForIntent(
            action: String?,
            hasAutoStartExtra: Boolean,
            allowAutoStart: Boolean,
            isColdLaunch: Boolean,
            serviceRunning: Boolean,
        ): Boolean {
            if (!allowAutoStart || serviceRunning) return false
            if (action == UsbManager.ACTION_USB_ACCESSORY_ATTACHED) return false
            return isColdLaunch || hasAutoStartExtra || action == Intent.ACTION_MAIN
        }
    }
}

@Composable
private fun TetherXRootScreen(
    serviceState: ServiceState,
    selectedMode: String,
    readiness: ReadinessState,
    splitTunnelStore: SplitTunnelStore,
    currentPolicy: SplitTunnelPolicy,
    onToggleService: () -> Unit,
    onToggleWireless: (Boolean) -> Unit,
    onToggleWifiDirectHotspot: (Boolean) -> Unit,
    onCopyValue: (String, String) -> Unit,
    onSelectMode: (String) -> Unit,
    onRequestVpnConsent: () -> Unit,
    onRequestNotificationPermission: () -> Unit,
    onRequestBatteryExemption: () -> Unit,
    onRequestLocalNetworkPermission: () -> Unit,
    onRequestWifiDirectPermission: () -> Unit,
    onOpenDeveloperOptions: () -> Unit,
    onPolicySaved: (SplitTunnelPolicy) -> Unit,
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
                    serviceState = serviceState,
                    selectedMode = selectedMode,
                    readiness = readiness,
                    currentPolicy = currentPolicy,
                    contentWindowInsets = embeddedContentInsets,
                    onToggleService = onToggleService,
                    onToggleWireless = onToggleWireless,
                    onToggleWifiDirectHotspot = onToggleWifiDirectHotspot,
                    onCopyValue = { label, value ->
                        onCopyValue(label, value)
                        scope.launch {
                            snackbarHostState.showSnackbar("$label copied")
                        }
                    },
                    onSelectMode = onSelectMode,
                    onRequestVpnConsent = onRequestVpnConsent,
                    onRequestNotificationPermission = onRequestNotificationPermission,
                    onRequestBatteryExemption = onRequestBatteryExemption,
                    onRequestLocalNetworkPermission = onRequestLocalNetworkPermission,
                    onRequestWifiDirectPermission = onRequestWifiDirectPermission,
                    onOpenDeveloperOptions = onOpenDeveloperOptions,
                    onOpenSplitTunnel = { selectedTab = MainTab.SPLIT_TUNNEL },
                )

                MainTab.SPLIT_TUNNEL -> SplitTunnelScreen(
                    store = splitTunnelStore,
                    serviceRunning = serviceState.running,
                    contentWindowInsets = embeddedContentInsets,
                    onPolicySaved = { policy ->
                        onPolicySaved(policy)
                        scope.launch {
                            snackbarHostState.showSnackbar("Split-tunnel policy saved")
                        }
                    },
                )

                MainTab.INFO -> SettingsInfoScreen(
                    serviceState = serviceState,
                    selectedMode = selectedMode,
                    readiness = readiness,
                    currentPolicy = currentPolicy,
                    contentWindowInsets = embeddedContentInsets,
                    onRequestVpnConsent = onRequestVpnConsent,
                    onRequestNotificationPermission = onRequestNotificationPermission,
                    onRequestBatteryExemption = onRequestBatteryExemption,
                    onRequestLocalNetworkPermission = onRequestLocalNetworkPermission,
                    onOpenDeveloperOptions = onOpenDeveloperOptions,
                    onOpenSplitTunnel = { selectedTab = MainTab.SPLIT_TUNNEL },
                )
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun DashboardScreen(
    serviceState: ServiceState,
    selectedMode: String,
    readiness: ReadinessState,
    currentPolicy: SplitTunnelPolicy,
    contentWindowInsets: WindowInsets,
    onToggleService: () -> Unit,
    onToggleWireless: (Boolean) -> Unit,
    onToggleWifiDirectHotspot: (Boolean) -> Unit,
    onCopyValue: (String, String) -> Unit,
    onSelectMode: (String) -> Unit,
    onRequestVpnConsent: () -> Unit,
    onRequestNotificationPermission: () -> Unit,
    onRequestBatteryExemption: () -> Unit,
    onRequestLocalNetworkPermission: () -> Unit,
    onRequestWifiDirectPermission: () -> Unit,
    onOpenDeveloperOptions: () -> Unit,
    onOpenSplitTunnel: () -> Unit,
) {
    val showReadinessBanner = shouldShowReadinessBanner(
        selectedMode = selectedMode,
        vpnPrepared = readiness.vpnPrepared,
        notificationsGranted = readiness.notificationsGranted,
        batteryExempt = readiness.batteryExempt,
        vpnConsentRequiredBySession = serviceState.vpnConsentRequired,
    )

    Scaffold(
        contentWindowInsets = contentWindowInsets,
        topBar = {
            TopAppBar(
                title = {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Text(
                            text = "TetherX",
                            style = MaterialTheme.typography.titleLarge,
                            fontWeight = FontWeight.Bold,
                        )
                        Spacer(modifier = Modifier.width(10.dp))
                        TransportBadge(transport = serviceState.transport, connected = serviceState.connected)
                    }
                },
            )
        },
    ) { innerPadding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            item {
                HeroStatusCard(
                    serviceState = serviceState,
                    onToggleService = onToggleService,
                )
            }

            item {
                WifiDirectHotspotCard(
                    serviceState = serviceState,
                    wifiDirectGranted = readiness.wifiDirectGranted,
                    onToggleWifiDirect = onToggleWifiDirectHotspot,
                    onRequestWifiDirectPermission = onRequestWifiDirectPermission,
                    onCopyValue = onCopyValue,
                )
            }

            if (serviceState.wifiDirectHotspotEnabled) {
                item {
                    JoinQrCard(serviceState = serviceState)
                }
                item {
                    ConnectedDevicesCard(serviceState = serviceState)
                }
                item {
                    AddDeviceCard(serviceState = serviceState)
                }
            }

            if (showReadinessBanner) {
                item {
                    ReadinessBanner(
                        selectedMode = selectedMode,
                        readiness = readiness,
                        vpnConsentRequiredBySession = serviceState.vpnConsentRequired,
                        onRequestVpnConsent = onRequestVpnConsent,
                        onRequestNotificationPermission = onRequestNotificationPermission,
                        onRequestBatteryExemption = onRequestBatteryExemption,
                    )
                }
            }

            if (!serviceState.lastError.isNullOrBlank()) {
                item {
                    Surface(
                        color = MaterialTheme.colorScheme.errorContainer,
                        shape = RoundedCornerShape(14.dp),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Row(
                            modifier = Modifier.padding(14.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.ErrorOutline,
                                contentDescription = null,
                                tint = MaterialTheme.colorScheme.onErrorContainer,
                            )
                            Spacer(modifier = Modifier.width(10.dp))
                            Text(
                                text = serviceState.lastError,
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onErrorContainer,
                            )
                        }
                    }
                }
            }

            item {
                ModeGridCard(
                    selectedMode = selectedMode,
                    vpnPrepared = readiness.vpnPrepared,
                    onSelectMode = onSelectMode,
                )
            }

            item {
                WirelessModeCard(
                    serviceState = serviceState,
                    localNetworkGranted = readiness.localNetworkGranted,
                    onToggleWireless = onToggleWireless,
                    onRequestLocalNetworkPermission = onRequestLocalNetworkPermission,
                    onCopyPairingUri = { uri -> onCopyValue("Pairing URI", uri) },
                )
            }

            if (!serviceState.connected && !serviceState.wifiDirectHotspotEnabled) {
                item {
                    QuickSetupTipCard(onOpenDeveloperOptions = onOpenDeveloperOptions)
                }
            }

            item {
                SplitTunnelSummaryCard(
                    selectedMode = selectedMode,
                    policy = currentPolicy,
                    onClick = onOpenSplitTunnel,
                )
            }
        }
    }
}

@Composable
private fun TransportBadge(transport: String, connected: Boolean) {
    val label = transportBadgeLabel(transport)
    val bgColor = when {
        label == "ADB" && connected -> MaterialTheme.colorScheme.secondaryContainer
        label == "AOA" && connected -> MaterialTheme.colorScheme.primaryContainer
        else -> MaterialTheme.colorScheme.surfaceVariant
    }
    val fgColor = when {
        label == "ADB" && connected -> MaterialTheme.colorScheme.onSecondaryContainer
        label == "AOA" && connected -> MaterialTheme.colorScheme.onPrimaryContainer
        else -> MaterialTheme.colorScheme.onSurfaceVariant
    }
    Surface(
        color = bgColor,
        shape = RoundedCornerShape(8.dp),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                imageVector = Icons.Rounded.Usb,
                contentDescription = null,
                tint = fgColor,
                modifier = Modifier.size(14.dp),
            )
            Spacer(modifier = Modifier.width(4.dp))
            Text(
                text = label,
                style = MaterialTheme.typography.labelMedium,
                fontWeight = FontWeight.Bold,
                color = fgColor,
            )
        }
    }
}

@Composable
private fun ReadinessBanner(
    selectedMode: String,
    readiness: ReadinessState,
    vpnConsentRequiredBySession: Boolean,
    onRequestVpnConsent: () -> Unit,
    onRequestNotificationPermission: () -> Unit,
    onRequestBatteryExemption: () -> Unit,
) {
    val showVpnPrompt = shouldPromptVpnPermission(
        selectedMode = selectedMode,
        vpnPrepared = readiness.vpnPrepared,
        vpnConsentRequiredBySession = vpnConsentRequiredBySession,
    )
    Card(
        colors = CardDefaults.cardColors(
            containerColor = MaterialTheme.colorScheme.surfaceVariant,
        ),
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    imageVector = Icons.Rounded.WarningAmber,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.tertiary,
                )
                Spacer(modifier = Modifier.width(8.dp))
                Text(
                    text = if (showVpnPrompt) {
                        "VPN Permission Needed for ${modeDisplayName(selectedMode)}"
                    } else {
                        "Recommended for Background Reliability"
                    },
                    style = MaterialTheme.typography.titleSmall,
                    fontWeight = FontWeight.SemiBold,
                )
            }

            if (showVpnPrompt) {
                ReadinessActionRow(
                    icon = Icons.Rounded.VpnKey,
                    title = "VPN Permission",
                    subtitle = "Needed only for PC → Phone, Both Ways, or USB LAN",
                    actionLabel = "Grant VPN",
                    onClick = onRequestVpnConsent,
                )
            }

            if (!readiness.notificationsGranted) {
                ReadinessActionRow(
                    icon = Icons.Rounded.Notifications,
                    title = "Notifications (Optional)",
                    subtitle = "Shows live sharing status in your shade",
                    actionLabel = "Allow",
                    onClick = onRequestNotificationPermission,
                )
            }

            if (!readiness.batteryExempt) {
                ReadinessActionRow(
                    icon = Icons.Rounded.BatteryChargingFull,
                    title = "Battery Optimization (Optional)",
                    subtitle = "Recommended for background reliability when screen is off",
                    actionLabel = "Allow",
                    onClick = onRequestBatteryExemption,
                )
            }
        }
    }
}

@Composable
private fun ReadinessActionRow(
    icon: ImageVector,
    title: String,
    subtitle: String,
    actionLabel: String,
    onClick: () -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(
            imageVector = icon,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.primary,
            modifier = Modifier.size(20.dp),
        )
        Spacer(modifier = Modifier.width(10.dp))
        Column(modifier = Modifier.weight(1f)) {
            Text(text = title, style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Medium)
            Text(
                text = subtitle,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        Spacer(modifier = Modifier.width(8.dp))
        FilledTonalButton(
            onClick = onClick,
            contentPadding = PaddingValues(horizontal = 12.dp, vertical = 6.dp),
        ) {
            Text(actionLabel, style = MaterialTheme.typography.labelMedium)
        }
    }
}

@Composable
private fun HeroStatusCard(
    serviceState: ServiceState,
    onToggleService: () -> Unit,
) {
    val standaloneActive = serviceState.wifiDirectHotspotEnabled && serviceState.wifiDirectActive
    val statusDotColor = when {
        serviceState.connected && serviceState.vpnConsentRequired -> MaterialTheme.colorScheme.tertiary
        serviceState.connected || standaloneActive -> MaterialTheme.colorScheme.secondary
        serviceState.running -> MaterialTheme.colorScheme.primary
        else -> MaterialTheme.colorScheme.onSurfaceVariant
    }
    val hero = heroStatusCopy(serviceState)
    val bypassActive = isHotspotBypassActive(serviceState)

    ElevatedCard(
        shape = RoundedCornerShape(18.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.Top,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier.weight(1f),
                ) {
                    Box(
                        modifier = Modifier
                            .size(10.dp)
                            .clip(CircleShape)
                            .background(statusDotColor),
                    )
                    Spacer(modifier = Modifier.width(8.dp))
                    Text(
                        text = hero.headline,
                        style = MaterialTheme.typography.titleMedium,
                        fontWeight = FontWeight.Bold,
                    )
                }
                if (serviceState.deviceName.isNotBlank()) {
                    Spacer(modifier = Modifier.width(8.dp))
                    Text(
                        text = serviceState.deviceName,
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }

            Text(
                text = hero.subtext,
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )

            if (bypassActive) {
                Surface(
                    color = MaterialTheme.colorScheme.secondaryContainer,
                    shape = RoundedCornerShape(999.dp),
                    border = BorderStroke(
                        1.dp,
                        MaterialTheme.colorScheme.secondary.copy(alpha = 0.45f),
                    ),
                ) {
                    Row(
                        modifier = Modifier.padding(horizontal = 12.dp, vertical = 6.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.CheckCircle,
                            contentDescription = null,
                            tint = MaterialTheme.colorScheme.secondary,
                            modifier = Modifier.size(16.dp),
                        )
                        Spacer(modifier = Modifier.width(6.dp))
                        Text(
                            text = "Direct Phone Tunnel: TTL 64 • Cellular Direct • Encrypted DNS",
                            style = MaterialTheme.typography.labelMedium,
                            fontWeight = FontWeight.SemiBold,
                            color = MaterialTheme.colorScheme.onSecondaryContainer,
                        )
                    }
                }
            }

            Button(
                onClick = onToggleService,
                modifier = Modifier
                    .fillMaxWidth()
                    .height(50.dp),
                colors = if (serviceState.running) {
                    ButtonDefaults.buttonColors(
                        containerColor = MaterialTheme.colorScheme.errorContainer,
                        contentColor = MaterialTheme.colorScheme.onErrorContainer,
                    )
                } else {
                    ButtonDefaults.buttonColors()
                },
                shape = RoundedCornerShape(12.dp),
            ) {
                Icon(
                    imageVector = if (serviceState.running) Icons.Rounded.Stop else Icons.Rounded.PlayArrow,
                    contentDescription = null,
                )
                Spacer(modifier = Modifier.width(8.dp))
                Text(
                    text = if (serviceState.running) "Stop Sharing" else "Start Sharing",
                    style = MaterialTheme.typography.titleSmall,
                    fontWeight = FontWeight.SemiBold,
                )
            }

            if (serviceState.connected || serviceState.wifiDirectHotspotEnabled) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    MetricTile(
                        icon = Icons.Rounded.ArrowDownward,
                        label = "Download",
                        value = formatMbps(serviceState.rxMbps),
                        subvalue = formatBytes(serviceState.rxBytes),
                        tint = MaterialTheme.colorScheme.secondary,
                        modifier = Modifier.weight(1f),
                    )
                    MetricTile(
                        icon = Icons.Rounded.ArrowUpward,
                        label = "Upload",
                        value = formatMbps(serviceState.txMbps),
                        subvalue = formatBytes(serviceState.txBytes),
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.weight(1f),
                    )
                    MetricTile(
                        icon = Icons.Rounded.Speed,
                        label = if (serviceState.connected) "Ping" else "Devices",
                        value = if (serviceState.connected) {
                            formatRttMs(serviceState.rttMs, true)
                        } else {
                            "${serviceState.wifiDirectClientCount}"
                        },
                        subvalue = when {
                            serviceState.connected -> if (serviceState.vpnActive) "VPN up" else "Direct"
                            else -> "${serviceState.wifiDirectActiveConnections} active flows"
                        },
                        tint = MaterialTheme.colorScheme.tertiary,
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            HorizontalDivider()

            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                KeyValueRow(
                    label = "Phone Internet",
                    value = if (serviceState.physicalNetworkAvailable) {
                        serviceState.physicalNetworkType.ifBlank { "Available" }.uppercase()
                    } else {
                        "Waiting for Wi-Fi or Mobile Data"
                    },
                )
                if (serviceState.connected || serviceState.virtualIpv4.isNotBlank()) {
                    KeyValueRow(
                        label = "USB Tunnel IP",
                        value = serviceState.virtualIpv4.ifBlank { "--" },
                        monospace = true,
                    )
                }
            }
        }
    }
}

@Composable
private fun MetricTile(
    icon: ImageVector,
    label: String,
    value: String,
    subvalue: String,
    tint: Color,
    modifier: Modifier = Modifier,
) {
    Surface(
        color = MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.65f),
        shape = RoundedCornerShape(14.dp),
        modifier = modifier,
    ) {
        Column(
            modifier = Modifier.padding(10.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    imageVector = icon,
                    contentDescription = null,
                    tint = tint,
                    modifier = Modifier.size(14.dp),
                )
                Spacer(modifier = Modifier.width(4.dp))
                Text(
                    text = label,
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Text(
                text = value,
                style = MaterialTheme.typography.titleSmall,
                fontWeight = FontWeight.Bold,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = subvalue,
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
            )
        }
    }
}

private data class ModeOption(
    val key: String,
    val title: String,
    val subtitle: String,
)

@Composable
private fun ModeGridCard(
    selectedMode: String,
    vpnPrepared: Boolean,
    onSelectMode: (String) -> Unit,
) {
    val activeMode = TetherXService.normalizeMode(selectedMode) ?: "forward"
    val row1 = listOf(
        ModeOption(
            key = "forward",
            title = "Phone → PC",
            subtitle = "Share phone data",
        ),
        ModeOption(
            key = "reverse",
            title = "PC → Phone",
            subtitle = if (vpnPrepared) "Use PC internet" else "Needs VPN",
        ),
    )
    val row2 = listOf(
        ModeOption(
            key = "both",
            title = "Both Ways",
            subtitle = "Dual link",
        ),
        ModeOption(
            key = "lan",
            title = "USB LAN",
            subtitle = "Local only",
        ),
    )

    ElevatedCard(
        shape = RoundedCornerShape(18.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = "Sharing Mode",
                style = MaterialTheme.typography.titleMedium,
                fontWeight = FontWeight.SemiBold,
            )

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                row1.forEach { option ->
                    ModeOptionTile(
                        option = option,
                        selected = activeMode == option.key,
                        onClick = { onSelectMode(option.key) },
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                row2.forEach { option ->
                    ModeOptionTile(
                        option = option,
                        selected = activeMode == option.key,
                        onClick = { onSelectMode(option.key) },
                        modifier = Modifier.weight(1f),
                    )
                }
            }
        }
    }
}

@Composable
private fun ModeOptionTile(
    option: ModeOption,
    selected: Boolean,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Surface(
        onClick = onClick,
        shape = RoundedCornerShape(14.dp),
        color = if (selected) {
            MaterialTheme.colorScheme.primaryContainer
        } else {
            MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.6f)
        },
        border = BorderStroke(
            width = if (selected) 1.5.dp else 1.dp,
            color = if (selected) {
                MaterialTheme.colorScheme.primary
            } else {
                MaterialTheme.colorScheme.outline.copy(alpha = 0.5f)
            },
        ),
        modifier = modifier,
    ) {
        Column(
            modifier = Modifier.padding(horizontal = 12.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = option.title,
                    style = MaterialTheme.typography.titleSmall,
                    fontWeight = FontWeight.SemiBold,
                    color = if (selected) {
                        MaterialTheme.colorScheme.onPrimaryContainer
                    } else {
                        MaterialTheme.colorScheme.onSurface
                    },
                    modifier = Modifier.weight(1f),
                )
                if (selected) {
                    Spacer(modifier = Modifier.width(4.dp))
                    Icon(
                        imageVector = Icons.Rounded.CheckCircle,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.size(16.dp),
                    )
                }
            }
            Text(
                text = option.subtitle,
                style = MaterialTheme.typography.bodySmall,
                color = if (selected) {
                    MaterialTheme.colorScheme.onPrimaryContainer.copy(alpha = 0.85f)
                } else {
                    MaterialTheme.colorScheme.onSurfaceVariant
                },
            )
        }
    }
}

@Composable
private fun WifiDirectHotspotCard(
    serviceState: ServiceState,
    wifiDirectGranted: Boolean,
    onToggleWifiDirect: (Boolean) -> Unit,
    onRequestWifiDirectPermission: () -> Unit,
    onCopyValue: (String, String) -> Unit,
) {
    ElevatedCard(
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier.weight(1f),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.WifiTethering,
                        contentDescription = null,
                        tint = if (serviceState.wifiDirectActive) {
                            MaterialTheme.colorScheme.secondary
                        } else {
                            MaterialTheme.colorScheme.primary
                        },
                    )
                    Spacer(modifier = Modifier.width(8.dp))
                    Column {
                        Text(
                            text = "Wi-Fi Direct Hotspot (Phone Only)",
                            style = MaterialTheme.typography.titleSmall,
                            fontWeight = FontWeight.SemiBold,
                        )
                        Text(
                            text = if (serviceState.wifiDirectHotspotEnabled) {
                                if (serviceState.wifiDirectActive) {
                                    "Broadcasting • ${serviceState.wifiDirectClientCount} device(s) • ${serviceState.wifiDirectActiveConnections} flows"
                                } else {
                                    "Starting Wi-Fi Direct network..."
                                }
                            } else {
                                "Share directly with any device — no laptop app needed"
                            },
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                Switch(
                    checked = serviceState.wifiDirectHotspotEnabled,
                    onCheckedChange = onToggleWifiDirect,
                )
            }

            if (!wifiDirectGranted) {
                Surface(
                    color = MaterialTheme.colorScheme.errorContainer,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        modifier = Modifier.padding(12.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = "Wi-Fi Direct permission is required to broadcast a standalone network on this phone.",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onErrorContainer,
                            fontWeight = FontWeight.SemiBold,
                        )
                        FilledTonalButton(
                            onClick = onRequestWifiDirectPermission,
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text("Allow Wi-Fi Direct Permission")
                        }
                    }
                }
            }

            if (serviceState.wifiDirectHotspotEnabled) {
                val host = serviceState.wifiDirectHost.ifBlank { "192.168.49.1" }
                val httpProxy = "$host:${serviceState.wifiDirectHttpProxyPort}"
                val socksProxy = "$host:${serviceState.wifiDirectSocksPort}"
                val pacUrl = serviceState.wifiDirectPacUrl.ifBlank { "http://$httpProxy/proxy.pac" }

                if (serviceState.wifiDirectSsid.isNotBlank()) {
                    Surface(
                        color = MaterialTheme.colorScheme.surfaceVariant,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(
                            modifier = Modifier.padding(12.dp),
                            verticalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Text(
                                text = "Step 1 — Join Wi-Fi Network",
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.secondary,
                                fontWeight = FontWeight.SemiBold,
                            )
                            CopyableFieldRow(
                                label = "Wi-Fi Name",
                                value = serviceState.wifiDirectSsid,
                                onCopy = { onCopyValue("Wi-Fi Name", serviceState.wifiDirectSsid) },
                            )
                            if (serviceState.wifiDirectPassphrase.isNotBlank()) {
                                CopyableFieldRow(
                                    label = "Password",
                                    value = serviceState.wifiDirectPassphrase,
                                    onCopy = { onCopyValue("Wi-Fi Password", serviceState.wifiDirectPassphrase) },
                                )
                            }
                        }
                    }
                }

                Surface(
                    color = MaterialTheme.colorScheme.surfaceVariant,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        modifier = Modifier.padding(12.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = "Step 2 — Set Device Wi-Fi Proxy",
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.primary,
                            fontWeight = FontWeight.SemiBold,
                        )
                        CopyableFieldRow(
                            label = "HTTP Proxy",
                            value = httpProxy,
                            onCopy = { onCopyValue("HTTP Proxy", httpProxy) },
                        )
                        CopyableFieldRow(
                            label = "Auto-Proxy (PAC)",
                            value = pacUrl,
                            onCopy = { onCopyValue("PAC URL", pacUrl) },
                        )
                        CopyableFieldRow(
                            label = "SOCKS5",
                            value = socksProxy,
                            onCopy = { onCopyValue("SOCKS5 Proxy", socksProxy) },
                        )
                        Text(
                            text = "Set the device's Wi-Fi proxy to $httpProxy (or the PAC URL). For step-by-step setup on iPhone, Android, PC, Mac, PlayStation, Switch or Fire TV, open http://$httpProxy on that device. Roku, Xbox and most smart TVs have no proxy setting.",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }

                if (!serviceState.wifiDirectError.isNullOrBlank()) {
                    Text(
                        text = serviceState.wifiDirectError,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.tertiary,
                    )
                }
            }
        }
    }
}

@Composable
private fun CopyableFieldRow(
    label: String,
    value: String,
    onCopy: () -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = label,
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Text(
                text = value,
                style = MaterialTheme.typography.bodyMedium,
                fontFamily = FontFamily.Monospace,
                fontWeight = FontWeight.SemiBold,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Spacer(modifier = Modifier.width(8.dp))
        OutlinedButton(
            onClick = onCopy,
            contentPadding = PaddingValues(horizontal = 10.dp, vertical = 4.dp),
        ) {
            Icon(
                imageVector = Icons.Rounded.ContentCopy,
                contentDescription = "Copy $label",
                modifier = Modifier.size(14.dp),
            )
            Spacer(modifier = Modifier.width(4.dp))
            Text("Copy", style = MaterialTheme.typography.labelSmall)
        }
    }
}

@Composable
private fun WirelessModeCard(
    serviceState: ServiceState,
    localNetworkGranted: Boolean,
    onToggleWireless: (Boolean) -> Unit,
    onRequestLocalNetworkPermission: () -> Unit,
    onCopyPairingUri: (String) -> Unit,
) {
    ElevatedCard(
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Icon(
                        imageVector = Icons.Rounded.Wifi,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.primary,
                    )
                    Spacer(modifier = Modifier.width(8.dp))
                    Column {
                        Text(
                            text = "PC Wireless Bridge (TetherX Desktop)",
                            style = MaterialTheme.typography.titleSmall,
                            fontWeight = FontWeight.SemiBold,
                        )
                        Text(
                            text = if (serviceState.wirelessEnabled) {
                                "Cellular Direct Lock (Encrypted Tunnel)"
                            } else {
                                "Optional: connect to TetherX Desktop without USB"
                            },
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                Switch(
                    checked = serviceState.wirelessEnabled,
                    onCheckedChange = onToggleWireless,
                )
            }

            if (serviceState.wirelessEnabled) {
                if (!localNetworkGranted) {
                    Surface(
                        color = MaterialTheme.colorScheme.errorContainer,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(
                            modifier = Modifier.padding(12.dp),
                            verticalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Text(
                                text = "Android requires Local Network permission for Wi-Fi pairing",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onErrorContainer,
                                fontWeight = FontWeight.SemiBold,
                            )
                            FilledTonalButton(
                                onClick = onRequestLocalNetworkPermission,
                                modifier = Modifier.fillMaxWidth(),
                            ) {
                                Text("Allow Local Network")
                            }
                        }
                    }
                }
                val linkLabel = when (serviceState.wirelessLinkType) {
                    "hotspot" -> "Hotspot Ready"
                    "wifi_direct" -> "Wi-Fi Direct Ready"
                    "wifi" -> "Wi-Fi Ready"
                    else -> "Turn on Mobile Hotspot on your phone"
                }
                Text(
                    text = if (serviceState.wirelessHost.isNotBlank()) {
                        "$linkLabel • ${serviceState.wirelessHost}:${serviceState.wirelessPort}"
                    } else {
                        linkLabel
                    },
                    style = MaterialTheme.typography.bodySmall,
                    fontWeight = FontWeight.Medium,
                    color = if (serviceState.wirelessHost.isNotBlank()) {
                        MaterialTheme.colorScheme.secondary
                    } else {
                        MaterialTheme.colorScheme.tertiary
                    },
                )
                if (serviceState.wirelessPairCode.isNotBlank()) {
                    val formattedCode = if (serviceState.wirelessPairCode.length == 6) {
                        serviceState.wirelessPairCode.substring(0, 3) + " " + serviceState.wirelessPairCode.substring(3)
                    } else {
                        serviceState.wirelessPairCode
                    }
                    Surface(
                        color = MaterialTheme.colorScheme.surfaceVariant,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(
                            modifier = Modifier.padding(12.dp),
                            verticalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            Text(
                                text = "6-Digit Pairing Code",
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(
                                text = formattedCode,
                                style = MaterialTheme.typography.headlineSmall,
                                fontFamily = FontFamily.Monospace,
                                fontWeight = FontWeight.Bold,
                                color = MaterialTheme.colorScheme.primary,
                            )
                            Text(
                                text = "Connect PC Wi-Fi to your phone's hotspot, then enter this code in TetherX on your PC.",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
                if (serviceState.wirelessSsid.isNotBlank()) {
                    Text(
                        text = "Wi-Fi Direct: ${serviceState.wirelessSsid}  •  Pass: ${serviceState.wirelessPassphrase}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurface,
                    )
                }
                if (serviceState.wirelessPairingUri.isNotBlank()) {
                    OutlinedButton(
                        onClick = { onCopyPairingUri(serviceState.wirelessPairingUri) },
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Text("Copy Pairing URI (Advanced)")
                    }
                }
                if (!serviceState.wirelessError.isNullOrBlank()) {
                    Text(
                        text = serviceState.wirelessError,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.tertiary,
                    )
                }
            }
        }
    }
}

@Composable
private fun QuickSetupTipCard(
    onOpenDeveloperOptions: () -> Unit,
) {
    Card(
        colors = CardDefaults.cardColors(
            containerColor = MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.7f),
        ),
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = "Quick Setup (3 Steps)",
                style = MaterialTheme.typography.titleSmall,
                fontWeight = FontWeight.SemiBold,
            )
            TipStepRow("1.", "Turn on USB Debugging in your phone's Developer Options.")
            TipStepRow("2.", "Connect your phone to your computer with a USB cable.")
            TipStepRow("3.", "Run TetherX on your PC — it connects automatically.")
            Spacer(modifier = Modifier.height(2.dp))
            OutlinedButton(
                onClick = onOpenDeveloperOptions,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text("Open Developer Options")
            }
        }
    }
}

@Composable
private fun TipStepRow(number: String, text: String) {
    Row(verticalAlignment = Alignment.Top) {
        Text(
            text = number,
            style = MaterialTheme.typography.bodySmall,
            fontWeight = FontWeight.Bold,
            color = MaterialTheme.colorScheme.primary,
            modifier = Modifier.width(20.dp),
        )
        Text(
            text = text,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun SplitTunnelSummaryCard(
    selectedMode: String,
    policy: SplitTunnelPolicy,
    onClick: () -> Unit,
) {
    val mode = TetherXService.normalizeMode(selectedMode) ?: "forward"
    val subtitle = if (mode == "forward") {
        "${policySummaryText(policy)} (applies to PC → Phone, Both Ways & USB LAN)"
    } else {
        policySummaryText(policy)
    }

    ElevatedCard(
        onClick = onClick,
        shape = RoundedCornerShape(18.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(16.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(
                imageVector = Icons.AutoMirrored.Rounded.CallSplit,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.primary,
            )
            Spacer(modifier = Modifier.width(12.dp))
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = "Split Tunneling",
                    style = MaterialTheme.typography.titleSmall,
                    fontWeight = FontWeight.SemiBold,
                )
                Text(
                    text = subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Text(
                text = "Configure",
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.primary,
            )
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SettingsInfoScreen(
    serviceState: ServiceState,
    selectedMode: String,
    readiness: ReadinessState,
    currentPolicy: SplitTunnelPolicy,
    contentWindowInsets: WindowInsets,
    onRequestVpnConsent: () -> Unit,
    onRequestNotificationPermission: () -> Unit,
    onRequestBatteryExemption: () -> Unit,
    onRequestLocalNetworkPermission: () -> Unit,
    onOpenDeveloperOptions: () -> Unit,
    onOpenSplitTunnel: () -> Unit,
) {
    Scaffold(
        contentWindowInsets = contentWindowInsets,
        topBar = {
            TopAppBar(title = { Text("Settings & Info") })
        },
    ) { innerPadding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            item {
                ElevatedCard(shape = RoundedCornerShape(18.dp), modifier = Modifier.fillMaxWidth()) {
                    Column(
                        modifier = Modifier.padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = "Permissions & Readiness",
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold,
                        )
                        PermissionStatusRow(
                            label = "VPN Consent",
                            granted = readiness.vpnPrepared,
                            actionLabel = "Grant",
                            onAction = onRequestVpnConsent,
                        )
                        PermissionStatusRow(
                            label = "Notifications",
                            granted = readiness.notificationsGranted,
                            actionLabel = "Allow",
                            onAction = onRequestNotificationPermission,
                        )
                        PermissionStatusRow(
                            label = "Battery Optimization Exempt",
                            granted = readiness.batteryExempt,
                            actionLabel = "Exempt",
                            onAction = onRequestBatteryExemption,
                        )
                        PermissionStatusRow(
                            label = "Local Network (Wi-Fi Mode)",
                            granted = readiness.localNetworkGranted,
                            actionLabel = "Allow",
                            onAction = onRequestLocalNetworkPermission,
                        )
                    }
                }
            }

            item {
                ElevatedCard(shape = RoundedCornerShape(18.dp), modifier = Modifier.fillMaxWidth()) {
                    Column(
                        modifier = Modifier.padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = "Session Details",
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold,
                        )
                        KeyValueRow("Transport", transportBadgeLabel(serviceState.transport))
                        KeyValueRow("Mode", modeDisplayName(selectedMode))
                        KeyValueRow("Device ID", serviceState.deviceId.ifBlank { "--" }, monospace = true)
                        KeyValueRow("MTU", serviceState.mtu.toString(), monospace = true)
                        KeyValueRow(
                            "DNS Servers",
                            serviceState.dnsServers.takeIf { it.isNotEmpty() }?.joinToString(", ") ?: "--",
                            monospace = true,
                        )
                        KeyValueRow("VPN Active", if (serviceState.vpnActive) "Yes" else "No")
                        KeyValueRow("Split Tunnel", policySummaryText(currentPolicy))
                        Spacer(modifier = Modifier.height(4.dp))
                        OutlinedButton(
                            onClick = onOpenSplitTunnel,
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text("Edit Split-Tunneling Rules")
                        }
                    }
                }
            }

            item {
                ElevatedCard(shape = RoundedCornerShape(18.dp), modifier = Modifier.fillMaxWidth()) {
                    Column(
                        modifier = Modifier.padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Text(
                            text = "Host Endpoints",
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold,
                        )
                        KeyValueRow("ADB Socket", "localabstract:tetherx", monospace = true)
                        KeyValueRow("Host SOCKS5", "127.0.0.1:1080", monospace = true)
                        KeyValueRow("Host Dashboard", "http://127.0.0.1:17420", monospace = true)
                    }
                }
            }
        }
    }
}

@Composable
private fun PermissionStatusRow(
    label: String,
    granted: Boolean,
    actionLabel: String,
    onAction: () -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.weight(1f)) {
            Icon(
                imageVector = if (granted) Icons.Rounded.CheckCircle else Icons.Rounded.WarningAmber,
                contentDescription = null,
                tint = if (granted) MaterialTheme.colorScheme.secondary else MaterialTheme.colorScheme.tertiary,
                modifier = Modifier.size(18.dp),
            )
            Spacer(modifier = Modifier.width(8.dp))
            Text(text = label, style = MaterialTheme.typography.bodyMedium)
        }
        if (granted) {
            Text(
                text = "Ready",
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.secondary,
            )
        } else {
            FilledTonalButton(
                onClick = onAction,
                contentPadding = PaddingValues(horizontal = 12.dp, vertical = 4.dp),
            ) {
                Text(actionLabel, style = MaterialTheme.typography.labelMedium)
            }
        }
    }
}

@Composable
private fun KeyValueRow(
    label: String,
    value: String,
    monospace: Boolean = false,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(modifier = Modifier.width(12.dp))
        Text(
            text = value,
            style = MaterialTheme.typography.bodySmall,
            fontFamily = if (monospace) FontFamily.Monospace else FontFamily.Default,
            fontWeight = FontWeight.Medium,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}
