package dev.tetherx.app.ui.home

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.CallSplit
import androidx.compose.material.icons.rounded.BatteryChargingFull
import androidx.compose.material.icons.rounded.Cable
import androidx.compose.material.icons.rounded.Devices
import androidx.compose.material.icons.rounded.DeveloperMode
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.HealthAndSafety
import androidx.compose.material.icons.rounded.Notifications
import androidx.compose.material.icons.rounded.PauseCircle
import androidx.compose.material.icons.rounded.Usb
import androidx.compose.material.icons.rounded.VpnKey
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material.icons.rounded.Wifi
import androidx.compose.material3.AssistChip
import androidx.compose.material3.AssistChipDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.LargeTopAppBar
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.service.SpeedSample
import dev.tetherx.app.service.TetherXService
import dev.tetherx.app.ui.ReadinessState
import dev.tetherx.app.ui.TetherXActions
import dev.tetherx.app.ui.components.Banner
import dev.tetherx.app.ui.components.SparkSeries
import dev.tetherx.app.ui.components.Space
import dev.tetherx.app.ui.components.StepLine
import dev.tetherx.app.ui.components.ThroughputSparkline
import dev.tetherx.app.ui.components.TxCard
import dev.tetherx.app.ui.formatBytes
import dev.tetherx.app.ui.formatMbps
import dev.tetherx.app.ui.heroStatusCopy
import dev.tetherx.app.ui.isHotspotBypassActive
import dev.tetherx.app.ui.modeDisplayName
import dev.tetherx.app.ui.policySummaryText
import dev.tetherx.app.ui.shouldPromptVpnPermission
import dev.tetherx.app.ui.shouldShowReadinessBanner
import dev.tetherx.app.ui.theme.Motion
import dev.tetherx.app.ui.theme.TetherXTheme
import dev.tetherx.app.ui.theme.rememberReducedMotion
import dev.tetherx.app.ui.transportBadgeLabel
import kotlinx.coroutines.delay

/**
 * Home tab: connect hero, live throughput, mode, Wi-Fi Direct sharing, PC wireless bridge and
 * setup help. Each section receives only an equality-comparable slice of [state] so the 1 s stats
 * tick recomposes the hero/chart and lets every other section skip.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun HomeScreen(
    state: ServiceState,
    readiness: ReadinessState,
    selectedMode: String,
    currentPolicy: SplitTunnelPolicy,
    actions: TetherXActions,
    onCopy: (String, String) -> Unit,
    onOpenDevices: () -> Unit,
    onOpenSplitTunnel: () -> Unit,
    contentWindowInsets: WindowInsets,
    modifier: Modifier = Modifier,
    onOpenDoctor: () -> Unit = {},
) {
    val reducedMotion = rememberReducedMotion()
    val scrollBehavior = TopAppBarDefaults.exitUntilCollapsedScrollBehavior()

    // --- Slices (cheap to build; data-class equality lets unchanged sections skip). ---
    val conn = connStateOf(state)
    val copy = heroStatusCopy(state)
    val hero = HeroUi(
        conn = conn,
        running = state.running,
        headline = copy.headline,
        subtext = copy.subtext,
        deviceName = state.deviceName,
        transportLabel = transportLabel(state.transport, state.wifiDirectHotspotEnabled),
        modeLabel = modeDisplayName(selectedMode),
        bypassActive = isHotspotBypassActive(state),
        phoneInternet = if (state.physicalNetworkAvailable) {
            state.physicalNetworkType.ifBlank { "Available" }.uppercase()
        } else {
            "No phone internet"
        },
        tunnelIp = if (state.connected) state.virtualIpv4 else "",
    )
    val rates = LiveRates(state.rxMbps, state.txMbps, state.rttMs, state.connected)
    val hotspot = HotspotUi.from(state, readiness.wifiDirectGranted)
    val wireless = WirelessUi.from(state, readiness.localNetworkGranted)
    val showReadiness = shouldShowReadinessBanner(
        selectedMode = selectedMode,
        vpnPrepared = readiness.vpnPrepared,
        notificationsGranted = readiness.notificationsGranted,
        batteryExempt = readiness.batteryExempt,
        vpnConsentRequiredBySession = state.vpnConsentRequired,
    )
    val needsVpn = shouldPromptVpnPermission(selectedMode, readiness.vpnPrepared, state.vpnConsentRequired)
    val liveActive = state.running && (state.connected || state.wifiDirectHotspotEnabled)
    val series = rememberSparkSeries(state.speedHistory, state.rxMbps, state.txMbps, liveActive)

    Scaffold(
        modifier = modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        contentWindowInsets = contentWindowInsets,
        topBar = {
            LargeTopAppBar(
                title = { Text("TetherX") },
                actions = {
                    TransportChip(hero.transportLabel, conn == ConnState.CONNECTED)
                    Spacer(Modifier.width(Space.sm))
                },
                scrollBehavior = scrollBehavior,
                colors = TopAppBarDefaults.largeTopAppBarColors(
                    containerColor = MaterialTheme.colorScheme.surface,
                    scrolledContainerColor = MaterialTheme.colorScheme.surfaceContainer,
                ),
            )
        },
    ) { inner ->
        LazyColumn(
            modifier = Modifier.fillMaxSize().padding(inner),
            contentPadding = PaddingValues(horizontal = Space.screen, vertical = Space.sm),
            verticalArrangement = Arrangement.spacedBy(Space.md),
        ) {
            item(key = "autopause") {
                val allowance = state.autoPauseReason == TetherXService.REASON_ALLOWANCE
                Banner(
                    visible = state.autoPauseReason != null,
                    icon = Icons.Rounded.PauseCircle,
                    title = if (allowance) "Guest devices paused" else "Sharing paused automatically",
                    body = if (allowance) {
                        "Hotspot allowance reached. USB sharing to your computer keeps working."
                    } else {
                        state.autoPauseReason
                    },
                    container = TetherXTheme.status.connecting.container,
                    onContainer = TetherXTheme.status.connecting.onContainer,
                    actionLabel = if (allowance) "Resume 1 h" else "Resume",
                    onAction = { if (allowance) actions.resumeAllowance(false) else actions.pauseHotspot(false) },
                    extra = if (allowance) {
                        { TextButton(onClick = { actions.resumeAllowance(true) }) { Text("Resume until the cycle resets") } }
                    } else {
                        null
                    },
                )
            }
            item(key = "readiness") {
                ReadinessBanner(
                    visible = showReadiness,
                    needsVpn = needsVpn,
                    modeName = modeDisplayName(selectedMode),
                    notificationsGranted = readiness.notificationsGranted,
                    batteryExempt = readiness.batteryExempt,
                    onVpn = actions::requestVpnConsent,
                    onNotifications = actions::requestNotificationPermission,
                    onBattery = actions::requestBatteryExemption,
                )
            }
            item(key = "hero") {
                ConnectHero(hero = hero, rates = rates, reducedMotion = reducedMotion, onToggle = actions::toggleService)
            }
            item(key = "error") {
                Banner(
                    visible = !state.lastError.isNullOrBlank() && conn != ConnState.ERROR,
                    icon = Icons.Rounded.ErrorOutline,
                    title = "Last error",
                    body = state.lastError,
                    container = MaterialTheme.colorScheme.errorContainer,
                    onContainer = MaterialTheme.colorScheme.onErrorContainer,
                )
            }
            item(key = "live") {
                LiveThroughputCard(series, state.rxBytes, state.txBytes, rates.rxMbps, rates.txMbps)
            }
            item(key = "mode") {
                ModePicker(selectedMode = selectedMode, vpnPrepared = readiness.vpnPrepared, onSelect = actions::selectMode)
            }
            item(key = "hotspot") {
                HotspotCard(
                    ui = hotspot,
                    onToggle = actions::toggleWifiDirectHotspot,
                    onPause = actions::pauseHotspot,
                    onRequestPermission = actions::requestWifiDirectPermission,
                    onCopy = onCopy,
                    onOpenDevices = onOpenDevices,
                )
            }
            item(key = "chips") {
                QuickChips(
                    splitSummary = policySummaryText(currentPolicy),
                    clientCount = hotspot.clientCount,
                    onSplit = onOpenSplitTunnel,
                    onDevices = onOpenDevices,
                    onDoctor = onOpenDoctor,
                )
            }
            item(key = "wireless") {
                WirelessBridgeCard(
                    ui = wireless,
                    onToggle = actions::toggleWireless,
                    onRequestPermission = actions::requestLocalNetworkPermission,
                    onCopy = onCopy,
                )
            }
            if (!state.connected && !state.wifiDirectHotspotEnabled) {
                item(key = "tip") { QuickSetupCard(onOpenDeveloperOptions = actions::openDeveloperOptions) }
            }
            item(key = "bottom") { Spacer(Modifier.height(Space.lg)) }
        }
    }
}

private fun transportLabel(transport: String, hotspot: Boolean): String = when (transportBadgeLabel(transport)) {
    "ADB", "AOA" -> "USB"
    "WI-FI" -> "Wi-Fi"
    else -> if (hotspot) "Wi-Fi Direct" else "No link"
}

@Composable
private fun TransportChip(label: String, connected: Boolean) {
    val icon: ImageVector = when (label) {
        "USB" -> Icons.Rounded.Usb
        "Wi-Fi", "Wi-Fi Direct" -> Icons.Rounded.Wifi
        else -> Icons.Rounded.Cable
    }
    val status = TetherXTheme.status
    Surface(
        shape = CircleShape,
        color = if (connected) status.connected.container else MaterialTheme.colorScheme.surfaceContainerHigh,
        contentColor = if (connected) status.connected.onContainer else MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.semantics { contentDescription = "Transport: $label" },
    ) {
        Row(Modifier.padding(horizontal = 12.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically) {
            Icon(icon, null, Modifier.size(16.dp))
            Spacer(Modifier.width(6.dp))
            Text(label, style = MaterialTheme.typography.labelLarge)
        }
    }
}

/**
 * Throughput samples: the service's rolling [history] when it provides one, otherwise a
 * UI-side 60-sample buffer fed once per second while sharing (fallback; resets on tab switch).
 */
@Composable
private fun rememberSparkSeries(
    history: List<SpeedSample>,
    rxMbps: Double,
    txMbps: Double,
    active: Boolean,
): SparkSeries {
    if (history.isNotEmpty()) return remember(history) { SparkSeries.of(history) }
    var local by remember { mutableStateOf(SparkSeries.EMPTY) }
    val rx by rememberUpdatedState(rxMbps)
    val tx by rememberUpdatedState(txMbps)
    LaunchedEffect(active) {
        if (!active) return@LaunchedEffect
        val cap = ServiceState.SPEED_HISTORY_SIZE
        val bufRx = ArrayDeque<Float>(cap)
        val bufTx = ArrayDeque<Float>(cap)
        local.rx.forEach { bufRx.addLast(it) }
        local.tx.forEach { bufTx.addLast(it) }
        while (true) {
            if (bufRx.size == cap) { bufRx.removeFirst(); bufTx.removeFirst() }
            bufRx.addLast(rx.toFloat())
            bufTx.addLast(tx.toFloat())
            val a = bufRx.toFloatArray()
            val b = bufTx.toFloatArray()
            local = SparkSeries(a, b, dev.tetherx.app.ui.components.ChartMath.niceMax(a, b))
            delay(1000)
        }
    }
    return local
}

@Composable
private fun LiveThroughputCard(series: SparkSeries, rxBytes: Long, txBytes: Long, rxMbps: Double, txMbps: Double) {
    val status = TetherXTheme.status
    TxCard {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text("Live", style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
            LegendDot(status.download)
            Text(" Down", style = MaterialTheme.typography.labelMedium)
            Spacer(Modifier.width(Space.md))
            LegendDot(status.upload)
            Text(" Up", style = MaterialTheme.typography.labelMedium)
        }
        Spacer(Modifier.height(Space.md))
        Box(contentAlignment = Alignment.Center) {
            ThroughputSparkline(
                series = series,
                downColor = status.download,
                upColor = status.upload,
                baselineColor = MaterialTheme.colorScheme.outlineVariant,
                capacity = ServiceState.SPEED_HISTORY_SIZE,
                modifier = Modifier
                    .fillMaxWidth()
                    .height(96.dp)
                    .clearAndSetSemantics { contentDescription = "Throughput chart" },
            )
            if (series.isEmpty) {
                Text(
                    "No traffic yet. Start sharing to see live speed.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    textAlign = TextAlign.Center,
                )
            }
        }
        Spacer(Modifier.height(Space.sm))
        Row {
            Text(
                "↓ ${formatBytes(rxBytes)}",
                style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.width(Space.lg))
            Text(
                "↑ ${formatBytes(txBytes)}",
                style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.weight(1f))
            Text("this session", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.outline)
        }
    }
}

@Composable
private fun LegendDot(color: Color) {
    Surface(shape = CircleShape, color = color, modifier = Modifier.size(8.dp)) {}
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ModePicker(selectedMode: String, vpnPrepared: Boolean, onSelect: (String) -> Unit) {
    val active = TetherXService.normalizeMode(selectedMode) ?: "forward"
    TxCard {
        Text("Sharing mode", style = MaterialTheme.typography.titleMedium)
        Spacer(Modifier.height(Space.md))
        SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
            MODE_CHOICES.forEachIndexed { i, m ->
                SegmentedButton(
                    selected = m.key == active,
                    onClick = { onSelect(m.key) },
                    shape = SegmentedButtonDefaults.itemShape(i, MODE_CHOICES.size),
                    label = { Text(m.short, style = MaterialTheme.typography.labelMedium, maxLines = 1) },
                    icon = {},
                )
            }
        }
        Spacer(Modifier.height(Space.sm))
        AnimatedContent(
            targetState = active,
            transitionSpec = { fadeIn(tween(Motion.DurMedium)).togetherWith(fadeOut(tween(Motion.DurShort))) },
            label = "modeExplainer",
        ) { key ->
            val choice = MODE_CHOICES.first { it.key == key }
            val text = if (vpnPrepared) choice.explainer.removeSuffix(" Needs VPN permission.") else choice.explainer
            Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

@Composable
private fun ReadinessBanner(
    visible: Boolean,
    needsVpn: Boolean,
    modeName: String,
    notificationsGranted: Boolean,
    batteryExempt: Boolean,
    onVpn: () -> Unit,
    onNotifications: () -> Unit,
    onBattery: () -> Unit,
) {
    Banner(
        visible = visible,
        icon = Icons.Rounded.WarningAmber,
        title = if (needsVpn) "VPN permission needed for $modeName" else "Recommended for background reliability",
        body = null,
        container = MaterialTheme.colorScheme.tertiaryContainer,
        onContainer = MaterialTheme.colorScheme.onTertiaryContainer,
    ) {
        if (needsVpn) {
            ReadinessRow(Icons.Rounded.VpnKey, "VPN permission", "Needed for PC → Phone, Both Ways and USB LAN", "Grant", onVpn)
        }
        if (!notificationsGranted) {
            ReadinessRow(Icons.Rounded.Notifications, "Notifications", "Live sharing status in your shade", "Allow", onNotifications)
        }
        if (!batteryExempt) {
            ReadinessRow(Icons.Rounded.BatteryChargingFull, "Battery optimization", "Keeps sharing alive with the screen off", "Allow", onBattery)
        }
    }
}

@Composable
private fun ReadinessRow(icon: ImageVector, title: String, subtitle: String, action: String, onClick: () -> Unit) {
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
        Icon(icon, null, Modifier.size(20.dp))
        Spacer(Modifier.width(Space.md))
        Column(Modifier.weight(1f)) {
            Text(title, style = MaterialTheme.typography.bodyMedium)
            Text(subtitle, style = MaterialTheme.typography.bodySmall)
        }
        Spacer(Modifier.width(Space.sm))
        FilledTonalButton(onClick = onClick) { Text(action) }
    }
}

@Composable
private fun QuickChips(
    splitSummary: String,
    clientCount: Int,
    onSplit: () -> Unit,
    onDevices: () -> Unit,
    onDoctor: () -> Unit,
) {
    LazyRow(horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
        item(key = "doctor") {
            AssistChip(
                onClick = onDoctor,
                label = { Text("Run Doctor") },
                leadingIcon = { Icon(Icons.Rounded.HealthAndSafety, null, Modifier.size(AssistChipDefaults.IconSize)) },
            )
        }
        item(key = "split") {
            AssistChip(
                onClick = onSplit,
                label = { Text("Split tunnel: $splitSummary", maxLines = 1) },
                leadingIcon = { Icon(Icons.AutoMirrored.Rounded.CallSplit, null, Modifier.size(AssistChipDefaults.IconSize)) },
            )
        }
        item(key = "devices") {
            AssistChip(
                onClick = onDevices,
                label = { Text(if (clientCount > 0) "Devices · $clientCount" else "Devices") },
                leadingIcon = { Icon(Icons.Rounded.Devices, null, Modifier.size(AssistChipDefaults.IconSize)) },
            )
        }
    }
}

/** PC wireless bridge (TetherX Desktop without USB) slice. */
@Immutable
data class WirelessUi(
    val enabled: Boolean,
    val localNetworkGranted: Boolean,
    val linkType: String,
    val host: String,
    val port: Int,
    val pairCode: String,
    val ssid: String,
    val passphrase: String,
    val pairingUri: String,
    val error: String?,
    val laptopHotspotStatus: String = "",
    val pairStatus: String = "",
) {
    companion object {
        fun from(s: ServiceState, granted: Boolean) = WirelessUi(
            enabled = s.wirelessEnabled,
            localNetworkGranted = granted,
            linkType = s.wirelessLinkType,
            host = s.wirelessHost,
            port = s.wirelessPort,
            pairCode = s.wirelessPairCode,
            ssid = s.wirelessSsid,
            passphrase = s.wirelessPassphrase,
            pairingUri = s.wirelessPairingUri,
            error = s.wirelessError,
            laptopHotspotStatus = s.laptopHotspotStatus,
            pairStatus = s.wirelessPairStatus,
        )
    }
}

@Composable
private fun WirelessBridgeCard(
    ui: WirelessUi,
    onToggle: (Boolean) -> Unit,
    onRequestPermission: () -> Unit,
    onCopy: (String, String) -> Unit,
) {
    Card(
        shape = MaterialTheme.shapes.large,
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
        modifier = Modifier.fillMaxWidth(),
    ) {
        ListItem(
            colors = ListItemDefaults.colors(containerColor = Color.Transparent),
            leadingContent = {
                dev.tetherx.app.ui.components.IconAvatar(
                    Icons.Rounded.Wifi,
                    MaterialTheme.colorScheme.secondaryContainer,
                    MaterialTheme.colorScheme.onSecondaryContainer,
                )
            },
            headlineContent = { Text("PC wireless bridge", style = MaterialTheme.typography.titleMedium) },
            supportingContent = {
                Text(if (ui.enabled) "Encrypted tunnel to TetherX Desktop" else "Connect to TetherX Desktop without USB")
            },
            trailingContent = {
                Switch(
                    checked = ui.enabled,
                    onCheckedChange = onToggle,
                    modifier = Modifier.semantics { contentDescription = "PC wireless bridge" },
                )
            },
        )
        AnimatedVisibility(ui.enabled) {
            Column(
                Modifier.padding(start = Space.lg, end = Space.lg, bottom = Space.lg),
                verticalArrangement = Arrangement.spacedBy(Space.sm),
            ) {
                if (!ui.localNetworkGranted) {
                    Surface(
                        color = MaterialTheme.colorScheme.errorContainer,
                        contentColor = MaterialTheme.colorScheme.onErrorContainer,
                        shape = MaterialTheme.shapes.medium,
                    ) {
                        Row(Modifier.padding(Space.md), verticalAlignment = Alignment.CenterVertically) {
                            Text(
                                "Android needs Local Network permission for Wi-Fi pairing.",
                                style = MaterialTheme.typography.bodySmall,
                                modifier = Modifier.weight(1f),
                            )
                            FilledTonalButton(onClick = onRequestPermission) { Text("Allow") }
                        }
                    }
                }
                val linkLabel = when (ui.linkType) {
                    "hotspot" -> "Hotspot ready"
                    "wifi_direct" -> "Wi-Fi Direct ready"
                    "wifi" -> "Wi-Fi ready"
                    else -> "Turn on Mobile Hotspot on your phone"
                }
                Text(
                    if (ui.host.isNotBlank()) "$linkLabel · ${ui.host}:${ui.port}" else linkLabel,
                    style = MaterialTheme.typography.bodyMedium,
                    color = if (ui.host.isNotBlank()) TetherXTheme.status.good else MaterialTheme.colorScheme.tertiary,
                )
                if (ui.laptopHotspotStatus.isNotBlank()) {
                    Text("Laptop hotspot: ${ui.laptopHotspotStatus}", style = MaterialTheme.typography.bodySmall)
                }
                if (ui.pairCode.isNotBlank()) {
                    val code = if (ui.pairCode.length == 6) ui.pairCode.substring(0, 3) + " " + ui.pairCode.substring(3) else ui.pairCode
                    Surface(
                        color = MaterialTheme.colorScheme.surfaceContainerHigh,
                        shape = MaterialTheme.shapes.medium,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(Modifier.padding(Space.lg), horizontalAlignment = Alignment.CenterHorizontally) {
                            Text("Pairing code", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            Text(
                                code,
                                style = MaterialTheme.typography.displaySmall,
                                fontFamily = FontFamily.Monospace,
                                color = MaterialTheme.colorScheme.primary,
                                modifier = Modifier.semantics { contentDescription = "Pairing code ${ui.pairCode.toList().joinToString(" ")}" },
                            )
                            Text(
                                "Connect your PC's Wi-Fi to this phone's hotspot, then enter this code in TetherX on the PC. Valid for 5 minutes.",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                textAlign = TextAlign.Center,
                            )
                        }
                    }
                } else if (ui.host.isNotBlank()) {
                    if (ui.pairStatus.isNotBlank()) {
                        Text(ui.pairStatus, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    // Re-sends START_WIRELESS, which opens a fresh 5-minute pairing window.
                    OutlinedButton(onClick = { onToggle(true) }, modifier = Modifier.fillMaxWidth()) {
                        Text("Show new pairing code")
                    }
                }
                if (ui.ssid.isNotBlank()) {
                    Text(
                        "Wi-Fi Direct: ${ui.ssid} · Password: ${ui.passphrase}",
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
                if (ui.pairingUri.isNotBlank()) {
                    OutlinedButton(onClick = { onCopy("Pairing URI", ui.pairingUri) }, modifier = Modifier.fillMaxWidth()) {
                        Text("Copy pairing URI (advanced)")
                    }
                }
                if (!ui.error.isNullOrBlank()) {
                    Text(ui.error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                }
            }
        }
    }
}

@Composable
private fun QuickSetupCard(onOpenDeveloperOptions: () -> Unit) {
    TxCard {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(Icons.Rounded.Usb, null, tint = MaterialTheme.colorScheme.primary)
            Spacer(Modifier.width(Space.md))
            Text("Set up USB sharing", style = MaterialTheme.typography.titleMedium)
        }
        Spacer(Modifier.height(Space.md))
        Column(verticalArrangement = Arrangement.spacedBy(Space.md)) {
            StepLine(1, "Turn on USB debugging in Developer options.")
            StepLine(2, "Connect your phone to your computer with a USB cable.")
            StepLine(3, "Run TetherX on your PC. It connects automatically.")
        }
        Spacer(Modifier.height(Space.md))
        OutlinedButton(onClick = onOpenDeveloperOptions, modifier = Modifier.fillMaxWidth()) {
            Icon(Icons.Rounded.DeveloperMode, null, Modifier.size(18.dp))
            Spacer(Modifier.width(Space.sm))
            Text("Open Developer options")
        }
    }
}
