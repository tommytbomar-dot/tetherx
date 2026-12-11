package dev.tetherx.app.ui.settings

import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.CallSplit
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.BatteryChargingFull
import androidx.compose.material.icons.rounded.Block
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.DeveloperMode
import androidx.compose.material.icons.rounded.Devices
import androidx.compose.material.icons.rounded.Dns
import androidx.compose.material.icons.rounded.HealthAndSafety
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Lan
import androidx.compose.material.icons.rounded.Notifications
import androidx.compose.material.icons.rounded.Palette
import androidx.compose.material.icons.rounded.Router
import androidx.compose.material.icons.rounded.Usb
import androidx.compose.material.icons.rounded.VpnKey
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.LargeTopAppBar
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import dev.tetherx.app.client.ClientVpnService
import dev.tetherx.app.net.SplitTunnelPolicy
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.ReadinessState
import dev.tetherx.app.ui.TetherXActions
import dev.tetherx.app.ui.client.ClientActivity
import dev.tetherx.app.ui.components.GroupedCard
import dev.tetherx.app.ui.components.IconAvatar
import dev.tetherx.app.ui.components.SectionHeader
import dev.tetherx.app.ui.components.Space
import dev.tetherx.app.ui.modeDisplayName
import dev.tetherx.app.ui.policySummaryText
import dev.tetherx.app.ui.theme.TetherXTheme
import dev.tetherx.app.ui.theme.UiPrefs
import dev.tetherx.app.ui.transportBadgeLabel
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/** Settings slice: changes rarely, so the 1 s stats tick skips this whole screen. */
@Immutable
data class SettingsUi(
    val running: Boolean,
    val adBlockEnabled: Boolean,
    val adBlockedCount: Long,
    val transport: String,
    val mode: String,
    val deviceId: String,
    val virtualIpv4: String,
    val virtualIpv6: String,
    val mtu: Int,
    val dns: String,
    val vpnActive: Boolean,
    val splitSummary: String,
) {
    companion object {
        fun from(s: ServiceState, selectedMode: String, policy: SplitTunnelPolicy) = SettingsUi(
            running = s.running,
            adBlockEnabled = s.adBlockEnabled,
            adBlockedCount = s.adBlockedCount,
            transport = transportBadgeLabel(s.transport),
            mode = modeDisplayName(selectedMode),
            deviceId = s.deviceId,
            virtualIpv4 = s.virtualIpv4,
            virtualIpv6 = s.virtualIpv6,
            mtu = s.mtu,
            dns = s.dnsServers.joinToString(", "),
            vpnActive = s.vpnActive,
            splitSummary = policySummaryText(policy),
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SettingsScreen(
    ui: SettingsUi,
    readiness: ReadinessState,
    actions: TetherXActions,
    onOpenSplitTunnel: () -> Unit,
    contentWindowInsets: WindowInsets,
    modifier: Modifier = Modifier,
    onOpenDoctor: () -> Unit = {},
) {
    val context = LocalContext.current
    val scrollBehavior = TopAppBarDefaults.exitUntilCollapsedScrollBehavior()
    val dynamicColor = UiPrefs.dynamicColor.value
    val version by produceState("…", context) {
        value = withContext(Dispatchers.IO) {
            runCatching {
                val pm = context.packageManager
                val info = if (Build.VERSION.SDK_INT >= 33) {
                    pm.getPackageInfo(context.packageName, PackageManager.PackageInfoFlags.of(0))
                } else {
                    @Suppress("DEPRECATION")
                    pm.getPackageInfo(context.packageName, 0)
                }
                val code = if (Build.VERSION.SDK_INT >= 28) info.longVersionCode else {
                    @Suppress("DEPRECATION")
                    info.versionCode.toLong()
                }
                "${info.versionName} ($code)"
            }.getOrDefault("unknown")
        }
    }

    Scaffold(
        modifier = modifier.nestedScroll(scrollBehavior.nestedScrollConnection),
        contentWindowInsets = contentWindowInsets,
        topBar = {
            LargeTopAppBar(
                title = { Text("Settings") },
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
            verticalArrangement = Arrangement.spacedBy(Space.sm),
        ) {
            item(key = "h-sharing") { SectionHeader("Sharing") }
            item(key = "g-sharing") {
                GroupedCard(
                    rows = listOf(
                        {
                            SettingRow(
                                icon = Icons.Rounded.Block,
                                title = "Ad & tracker blocking",
                                subtitle = when {
                                    !ui.running -> "Start sharing to change this"
                                    ui.adBlockEnabled -> "${ui.adBlockedCount} requests blocked this session"
                                    else -> "Block ads and trackers for shared devices"
                                },
                                trailing = {
                                    Switch(
                                        checked = ui.adBlockEnabled,
                                        onCheckedChange = actions::setAdBlock,
                                        enabled = ui.running,
                                        modifier = Modifier.semantics { contentDescription = "Ad and tracker blocking" },
                                    )
                                },
                                onClick = if (ui.running) ({ actions.setAdBlock(!ui.adBlockEnabled) }) else null,
                            )
                        },
                        {
                            SettingRow(
                                icon = Icons.AutoMirrored.Rounded.CallSplit,
                                title = "Split tunneling",
                                subtitle = ui.splitSummary,
                                trailing = { Icon(Icons.AutoMirrored.Rounded.KeyboardArrowRight, null) },
                                onClick = onOpenSplitTunnel,
                            )
                        },
                    ),
                )
            }

            item(key = "h-allowance") { SectionHeader("Hotspot allowance") }
            item(key = "g-allowance") { AllowanceSettingsGroup(onSave = actions::saveAllowancePlan) }
            if (ClientVpnService.isSupported) {
                item(key = "h-client") { SectionHeader("Client mode") }
                item(key = "g-client") {
                    GroupedCard(
                        rows = listOf(
                            {
                                SettingRow(
                                    icon = Icons.Rounded.Devices,
                                    title = "Use this device as a client",
                                    subtitle = "Get internet from another phone running TetherX",
                                    trailing = { Icon(Icons.AutoMirrored.Rounded.KeyboardArrowRight, null) },
                                    onClick = { context.startActivity(Intent(context, ClientActivity::class.java)) },
                                )
                            },
                        ),
                    )
                }
            }
            item(key = "h-help") { SectionHeader("Troubleshooting") }
            item(key = "g-help") {
                GroupedCard(
                    rows = listOf(
                        {
                            SettingRow(
                                icon = Icons.Rounded.HealthAndSafety,
                                title = "Doctor",
                                subtitle = "Check each step of the connection, fix problems, share a report",
                                trailing = { Icon(Icons.AutoMirrored.Rounded.KeyboardArrowRight, null) },
                                onClick = onOpenDoctor,
                            )
                        },
                    ),
                )
            }

            item(key = "h-setup") { SectionHeader("Permissions") }
            item(key = "g-setup") {
                GroupedCard(
                    rows = listOf(
                        { PermissionRow(Icons.Rounded.VpnKey, "VPN permission", "PC → Phone, Both Ways, USB LAN", readiness.vpnPrepared, "Grant", actions::requestVpnConsent) },
                        { PermissionRow(Icons.Rounded.Notifications, "Notifications", "Live status in the shade", readiness.notificationsGranted, "Allow", actions::requestNotificationPermission) },
                        { PermissionRow(Icons.Rounded.BatteryChargingFull, "Battery optimization", "Keeps sharing alive with the screen off", readiness.batteryExempt, "Exempt", actions::requestBatteryExemption) },
                        { PermissionRow(Icons.Rounded.Lan, "Local network", "Needed for the PC wireless bridge", readiness.localNetworkGranted, "Allow", actions::requestLocalNetworkPermission) },
                        {
                            SettingRow(
                                icon = Icons.Rounded.DeveloperMode,
                                title = "Developer options",
                                subtitle = "Turn on USB debugging for USB sharing",
                                trailing = { Icon(Icons.AutoMirrored.Rounded.KeyboardArrowRight, null) },
                                onClick = actions::openDeveloperOptions,
                            )
                        },
                    ),
                )
            }

            item(key = "h-appearance") { SectionHeader("Appearance") }
            item(key = "g-appearance") {
                GroupedCard(
                    rows = listOf(
                        {
                            val supported = UiPrefs.dynamicColorSupported
                            SettingRow(
                                icon = Icons.Rounded.Palette,
                                title = "Dynamic color",
                                subtitle = if (supported) "Use colors from your wallpaper" else "Needs Android 12 or newer",
                                trailing = {
                                    Switch(
                                        checked = dynamicColor && supported,
                                        onCheckedChange = { UiPrefs.setDynamicColor(context, it) },
                                        enabled = supported,
                                        modifier = Modifier.semantics { contentDescription = "Dynamic color" },
                                    )
                                },
                                onClick = if (supported) ({ UiPrefs.setDynamicColor(context, !dynamicColor) }) else null,
                            )
                        },
                    ),
                )
            }

            item(key = "h-connection") { SectionHeader("Connection") }
            item(key = "g-connection") {
                GroupedCard(
                    rows = listOf(
                        { InfoRow(Icons.Rounded.Usb, "Transport", ui.transport) },
                        { InfoRow(Icons.Rounded.Router, "Mode", ui.mode) },
                        { InfoRow(Icons.Rounded.Info, "Device ID", ui.deviceId.ifBlank { "--" }, mono = true) },
                        { InfoRow(Icons.Rounded.Lan, "Tunnel IPv4", ui.virtualIpv4.ifBlank { "--" }, mono = true) },
                        { InfoRow(Icons.Rounded.Lan, "Tunnel IPv6", ui.virtualIpv6.ifBlank { "--" }, mono = true) },
                        { InfoRow(Icons.Rounded.Info, "MTU", ui.mtu.toString(), mono = true) },
                        { InfoRow(Icons.Rounded.Dns, "DNS servers", ui.dns.ifBlank { "--" }, mono = true) },
                        { InfoRow(Icons.Rounded.VpnKey, "VPN active", if (ui.vpnActive) "Yes" else "No") },
                    ),
                )
            }

            item(key = "h-host") { SectionHeader("PC endpoints") }
            item(key = "g-host") {
                GroupedCard(
                    rows = listOf(
                        { InfoRow(Icons.Rounded.Usb, "ADB socket", "localabstract:tetherx", mono = true) },
                        { InfoRow(Icons.Rounded.Router, "Host SOCKS5", "127.0.0.1:1080", mono = true) },
                        { InfoRow(Icons.Rounded.Info, "Host dashboard", "http://127.0.0.1:17420", mono = true) },
                    ),
                )
            }

            item(key = "h-about") { SectionHeader("About") }
            item(key = "g-about") {
                GroupedCard(rows = listOf({ InfoRow(Icons.Rounded.Info, "TetherX", "Version $version") }))
            }
            item(key = "bottom") { Spacer(Modifier.height(Space.xl)) }
        }
    }
}

@Composable
internal fun SettingRow(
    icon: ImageVector,
    title: String,
    subtitle: String?,
    trailing: (@Composable () -> Unit)? = null,
    onClick: (() -> Unit)? = null,
) {
    ListItem(
        modifier = if (onClick != null) Modifier.clickable(onClick = onClick) else Modifier,
        colors = ListItemDefaults.colors(containerColor = Color.Transparent),
        leadingContent = {
            IconAvatar(icon, MaterialTheme.colorScheme.secondaryContainer, MaterialTheme.colorScheme.onSecondaryContainer)
        },
        headlineContent = { Text(title, style = MaterialTheme.typography.titleMedium) },
        supportingContent = subtitle?.let { { Text(it) } },
        trailingContent = trailing,
    )
}

@Composable
private fun PermissionRow(
    icon: ImageVector,
    title: String,
    subtitle: String,
    granted: Boolean,
    actionLabel: String,
    onAction: () -> Unit,
) {
    SettingRow(
        icon = icon,
        title = title,
        subtitle = subtitle,
        trailing = {
            if (granted) {
                Icon(Icons.Rounded.CheckCircle, contentDescription = "Granted", tint = TetherXTheme.status.good)
            } else {
                FilledTonalButton(onClick = onAction) { Text(actionLabel) }
            }
        },
    )
}

@Composable
private fun InfoRow(icon: ImageVector, label: String, value: String, mono: Boolean = false) {
    ListItem(
        colors = ListItemDefaults.colors(containerColor = Color.Transparent),
        leadingContent = {
            Icon(icon, null, tint = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.padding(start = Space.sm))
        },
        headlineContent = { Text(label, style = MaterialTheme.typography.bodyMedium) },
        supportingContent = {
            Text(
                value,
                fontFamily = if (mono) FontFamily.Monospace else FontFamily.Default,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        },
    )
}
