package dev.tetherx.app.ui.status

import android.provider.Settings
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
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
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.service.TetherXService
import dev.tetherx.app.ui.AddDeviceCard
import dev.tetherx.app.ui.ConnectedDevicesCard
import dev.tetherx.app.ui.JoinQrCard
import dev.tetherx.app.ui.ReadinessState
import dev.tetherx.app.ui.formatBytes
import dev.tetherx.app.ui.formatMbps
import dev.tetherx.app.ui.formatRttMs
import dev.tetherx.app.ui.heroStatusCopy
import dev.tetherx.app.ui.isHotspotBypassActive
import dev.tetherx.app.ui.modeDisplayName
import dev.tetherx.app.ui.policySummaryText
import dev.tetherx.app.ui.shouldPromptVpnPermission
import dev.tetherx.app.ui.shouldShowReadinessBanner
import dev.tetherx.app.ui.transportBadgeLabel

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun DashboardScreen(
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
internal fun SettingsInfoScreen(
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
