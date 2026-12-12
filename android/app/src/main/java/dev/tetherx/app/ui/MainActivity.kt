package dev.tetherx.app.ui

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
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
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.core.content.ContextCompat
import androidx.core.content.IntentCompat
import androidx.lifecycle.lifecycleScope
import dev.tetherx.app.allowance.AllowanceHub
import dev.tetherx.app.allowance.AllowancePlan
import dev.tetherx.app.diag.DiagnosticsHub
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.net.SplitTunnelStore
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.service.TetherXService
import dev.tetherx.app.ui.theme.TetherXTheme
import kotlinx.coroutines.launch

private const val PERMISSION_ACCESS_LOCAL_NETWORK = "android.permission.ACCESS_LOCAL_NETWORK"

class MainActivity : ComponentActivity(), TetherXActions {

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

    /** CompanionDeviceManager chooser for the laptop hotspot (lets Wi-Fi approve the join silently). */
    private val laptopAssociationLauncher = registerForActivityResult(
        ActivityResultContracts.StartIntentSenderForResult(),
    ) { result ->
        android.util.Log.i("TetherX.HotspotJoin", "companion association result ${result.resultCode}")
        // Below API 33 the chosen access point comes back as a ScanResult.
        @Suppress("DEPRECATION")
        val bssid = result.data?.let {
            IntentCompat.getParcelableExtra(it, android.companion.CompanionDeviceManager.EXTRA_DEVICE, android.net.wifi.ScanResult::class.java)
        }?.BSSID
        if (result.resultCode == Activity.RESULT_OK) saveLaptopBssid(bssid)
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
        DiagnosticsHub.init(applicationContext)
        MainThreadWatchdog.start()
        enableEdgeToEdge()
        splitTunnelStore = SplitTunnelStore(this)
        if (savedInstanceState != null && !TetherXService.stateFlow.value.running) {
            TetherXService.normalizeMode(savedInstanceState.getString(KEY_SELECTED_MODE))?.let { savedMode ->
                selectedModeState.value = savedMode
            }
        }
        refreshReadiness()
        refreshPolicy()
        // Allowance plan + last usage, read on Dispatchers.IO (never on the main thread).
        lifecycleScope.launch { AllowanceHub.load(applicationContext) }
        handleIncomingIntent(
            intent,
            allowAoaAttach = savedInstanceState == null,
            allowAutoStart = savedInstanceState == null,
            isColdLaunch = savedInstanceState == null,
        )

        setContent {
            TetherXTheme {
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

                AppRoot(
                    state = serviceState,
                    readiness = readiness,
                    actions = this@MainActivity,
                    selectedMode = effectiveMode,
                    splitTunnelStore = splitTunnelStore,
                    currentPolicy = currentPolicy,
                )
            }
        }
    }

    // --- TetherXActions ---

    override fun toggleService() {
        val state = TetherXService.stateFlow.value
        if (state.running) {
            stopTetherXService()
        } else {
            startTetherXService(selectedModeState.value)
        }
    }

    override fun toggleWireless(enabled: Boolean) {
        if (enabled) {
            requestAndStartWirelessMode()
        } else {
            stopWirelessMode()
        }
    }

    override fun toggleWifiDirectHotspot(enabled: Boolean) {
        if (enabled) {
            requestAndStartWifiDirectHotspot()
        } else {
            stopWifiDirectHotspot()
        }
    }

    override fun copyValue(label: String, value: String) {
        val cm = getSystemService(ClipboardManager::class.java)
        cm?.setPrimaryClip(ClipData.newPlainText(label, value))
    }

    override fun selectMode(mode: String) {
        val normalized = TetherXService.normalizeMode(mode) ?: return
        selectedModeState.value = normalized
        if (TetherXService.stateFlow.value.running) {
            val modeIntent = Intent(this, TetherXService::class.java)
                .setAction(TetherXService.ACTION_SET_MODE)
                .putExtra(TetherXService.EXTRA_MODE, normalized)
            startService(modeIntent)
        }
    }

    override fun requestWifiDirectPermission() {
        requestAndStartWifiDirectHotspot()
    }

    override fun policySaved(policy: SplitTunnelPolicy) {
        policyState.value = policy
    }

    override fun setDeviceProfile(p: DeviceProfile) {
        notifyServiceAction(TetherXService.ACTION_SET_DEVICE_PROFILE) {
            putExtra(TetherXService.EXTRA_DEVICE_PROFILE_JSON, TetherXService.encodeDeviceProfile(p))
        }
    }

    override fun forgetDevice(address: String) {
        notifyServiceAction(TetherXService.ACTION_FORGET_DEVICE) {
            putExtra(TetherXService.EXTRA_ADDRESS, address)
        }
    }

    override fun setAdBlock(enabled: Boolean) {
        notifyServiceAction(TetherXService.ACTION_SET_AD_BLOCK) {
            putExtra(TetherXService.EXTRA_ENABLED, enabled)
        }
    }

    override fun pauseHotspot(paused: Boolean) {
        notifyServiceAction(TetherXService.ACTION_PAUSE_HOTSPOT) {
            putExtra(TetherXService.EXTRA_ENABLED, paused)
        }
    }

    override fun saveAllowancePlan(plan: AllowancePlan) {
        AllowanceHub.savePlan(applicationContext, plan)
        notifyServiceAction(TetherXService.ACTION_ALLOWANCE_CHANGED)
    }

    override fun resumeAllowance(forCycle: Boolean) {
        notifyServiceAction(TetherXService.ACTION_ALLOWANCE_RESUME) {
            putExtra(TetherXService.EXTRA_FOR_CYCLE, forCycle)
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
        intent?.getStringExtra(TetherXService.EXTRA_LAPTOP_SSID)?.let { ssid ->
            intent.removeExtra(TetherXService.EXTRA_LAPTOP_SSID)
            setLaptopHotspot(
                ssid,
                intent.getStringExtra(TetherXService.EXTRA_LAPTOP_PSK).orEmpty(),
                intent.getStringExtra(TetherXService.EXTRA_LAPTOP_BSSID).orEmpty(),
            )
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
        val explicitAutoStart = intent?.getBooleanExtra(EXTRA_AUTO_START, false) == true
        // After "Stop Sharing", simply reopening the app must not start sharing again.
        // An explicit auto_start request still does.
        val userStopped = !explicitAutoStart && TetherXService.wasStoppedByUser(this)
        if (shouldAutoStartForIntent(
                action = intent?.action,
                hasAutoStartExtra = explicitAutoStart,
                allowAutoStart = allowAutoStart && !userStopped,
                isColdLaunch = isColdLaunch,
                serviceRunning = TetherXService.stateFlow.value.running,
            )
        ) {
            startTetherXService(selectedModeState.value)
        }
    }

    /**
     * Saves the laptop hotspot (blank SSID turns the auto-join off) and, if set, asks once for a
     * companion-device association with it so later joins need no dialog. Setup from the laptop:
     * adb shell am start -n dev.tetherx.app/.ui.MainActivity --es laptop_ssid LaptopTV --es laptop_psk PASS
     */
    private fun setLaptopHotspot(ssid: String, passphrase: String, bssid: String = "") {
        val config = dev.tetherx.app.transport.LaptopHotspotConfig(
            ssid.trim(),
            passphrase,
            dev.tetherx.app.transport.LaptopHotspotConfig.normalizeBssid(bssid),
        )
        if (config.configured && !dev.tetherx.app.transport.LaptopHotspotConfig.isValid(config.ssid, passphrase)) return
        applyLaptopHotspot(config)
        if (config.configured) requestLaptopAssociation(config.ssid)
    }

    private fun applyLaptopHotspot(config: dev.tetherx.app.transport.LaptopHotspotConfig) {
        dev.tetherx.app.transport.LaptopHotspotConfig.save(this, config)
        notifyServiceAction(TetherXService.ACTION_SET_LAPTOP_HOTSPOT) {
            putExtra(TetherXService.EXTRA_LAPTOP_SSID, config.ssid)
            putExtra(TetherXService.EXTRA_LAPTOP_PSK, config.passphrase)
            putExtra(TetherXService.EXTRA_LAPTOP_BSSID, config.bssid)
        }
    }

    /** The association's MAC is the AP's BSSID: store it so the join request names it. */
    private fun saveLaptopBssid(raw: String?) {
        val bssid = dev.tetherx.app.transport.LaptopHotspotConfig.normalizeBssid(raw)
        if (bssid.isEmpty()) return
        val current = dev.tetherx.app.transport.LaptopHotspotConfig.load(this)
        if (!current.configured || current.bssid == bssid) return
        android.util.Log.i("TetherX.HotspotJoin", "laptop hotspot BSSID $bssid")
        applyLaptopHotspot(current.copy(bssid = bssid))
    }

    private fun requestLaptopAssociation(ssid: String) {
        val cdm = getSystemService(android.companion.CompanionDeviceManager::class.java) ?: return
        val request = android.companion.AssociationRequest.Builder()
            .addDeviceFilter(
                android.companion.WifiDeviceFilter.Builder()
                    .setNamePattern(java.util.regex.Pattern.compile(java.util.regex.Pattern.quote(ssid)))
                    .build(),
            )
            .setSingleDevice(true)
            .build()
        val callback = object : android.companion.CompanionDeviceManager.Callback() {
            @Deprecated("API 33 calls it through onAssociationPending")
            override fun onDeviceFound(chooserLauncher: android.content.IntentSender) {
                runCatching {
                    laptopAssociationLauncher.launch(
                        androidx.activity.result.IntentSenderRequest.Builder(chooserLauncher).build(),
                    )
                }
            }

            override fun onAssociationCreated(associationInfo: android.companion.AssociationInfo) {
                saveLaptopBssid(associationInfo.deviceMacAddress?.toString())
            }

            override fun onFailure(error: CharSequence?) {
                android.util.Log.w("TetherX.HotspotJoin", "companion association failed: $error")
            }
        }
        runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                cdm.associate(request, mainExecutor, callback)
            } else {
                @Suppress("DEPRECATION")
                cdm.associate(request, callback, null)
            }
        }.onFailure { android.util.Log.w("TetherX.HotspotJoin", "companion association unavailable", it) }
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

    override fun requestLocalNetworkPermission() {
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
        // Forget it even if the service is down, so it is not restored on the next start/boot.
        TetherXService.forgetWirelessBridge(this)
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

    private fun notifyServiceAction(action: String, extras: Intent.() -> Unit = {}) {
        if (TetherXService.stateFlow.value.running) {
            startService(Intent(this, TetherXService::class.java).setAction(action).apply(extras))
        }
    }

    override fun requestVpnConsent() {
        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent == null) {
            refreshReadiness()
            notifyServiceAction(TetherXService.ACTION_VPN_CONSENT_GRANTED)
        } else {
            vpnConsentLauncher.launch(prepareIntent)
        }
    }

    override fun requestNotificationPermission() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            refreshReadiness()
        }
    }

    @SuppressLint("BatteryLife")
    override fun requestBatteryExemption() {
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

    override fun openDeveloperOptions() {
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
