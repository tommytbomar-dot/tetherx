package dev.tetherx.app.ui.home

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Devices
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Pause
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.QrCode2
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.VisibilityOff
import androidx.compose.material.icons.rounded.WifiTethering
import androidx.compose.material3.AssistChip
import androidx.compose.material3.AssistChipDefaults
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.AddDeviceCard
import dev.tetherx.app.ui.JoinQrCard
import dev.tetherx.app.ui.components.IconAvatar
import dev.tetherx.app.ui.components.Space
import dev.tetherx.app.ui.theme.Motion
import dev.tetherx.app.ui.theme.MonoCredentialStyle
import dev.tetherx.app.ui.theme.TetherXTheme

/** Wi-Fi Direct hotspot slice. */
@Immutable
data class HotspotUi(
    val enabled: Boolean,
    val active: Boolean,
    val paused: Boolean,
    val permissionGranted: Boolean,
    val ssid: String,
    val passphrase: String,
    val host: String,
    val httpPort: Int,
    val socksPort: Int,
    val pacUrl: String,
    val clientCount: Int,
    val activeFlows: Int,
    val error: String?,
) {
    val httpProxy: String get() = "$host:$httpPort"
    val socksProxy: String get() = "$host:$socksPort"

    companion object {
        fun from(s: ServiceState, granted: Boolean): HotspotUi {
            val host = s.wifiDirectHost.ifBlank { "192.168.49.1" }
            return HotspotUi(
                enabled = s.wifiDirectHotspotEnabled,
                active = s.wifiDirectActive,
                paused = s.hotspotPaused,
                permissionGranted = granted,
                ssid = s.wifiDirectSsid,
                passphrase = s.wifiDirectPassphrase,
                host = host,
                httpPort = s.wifiDirectHttpProxyPort,
                socksPort = s.wifiDirectSocksPort,
                pacUrl = s.wifiDirectPacUrl.ifBlank { "http://$host:${s.wifiDirectHttpProxyPort}/proxy.pac" },
                clientCount = s.wifiDirectClientCount,
                activeFlows = s.wifiDirectActiveConnections,
                error = s.wifiDirectError,
            )
        }
    }

    /** Minimal ServiceState for the existing JoinQrCard / AddDeviceCard composables. */
    fun asServiceState(): ServiceState = ServiceState(
        wifiDirectHotspotEnabled = enabled,
        wifiDirectActive = active,
        wifiDirectSsid = ssid,
        wifiDirectPassphrase = passphrase,
        wifiDirectHost = host,
        wifiDirectHttpProxyPort = httpPort,
        wifiDirectSocksPort = socksPort,
        wifiDirectPacUrl = pacUrl,
    )
}

private enum class HotspotSheet { NONE, QR, ADD_DEVICE }

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun HotspotCard(
    ui: HotspotUi,
    onToggle: (Boolean) -> Unit,
    onPause: (Boolean) -> Unit,
    onRequestPermission: () -> Unit,
    onCopy: (String, String) -> Unit,
    onOpenDevices: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val status = TetherXTheme.status
    var sheet by rememberSaveable { mutableStateOf(HotspotSheet.NONE) }
    var revealed by rememberSaveable { mutableStateOf(false) }
    var proxyExpanded by rememberSaveable { mutableStateOf(false) }

    val avatarColors: Pair<Color, Color> = when {
        ui.enabled && ui.paused -> status.connecting.container to status.connecting.onContainer
        ui.enabled && ui.active -> status.connected.container to status.connected.onContainer
        else -> MaterialTheme.colorScheme.surfaceContainerHighest to MaterialTheme.colorScheme.onSurfaceVariant
    }
    val supporting = when {
        !ui.enabled -> "Share with any device over Wi-Fi Direct. No laptop app needed."
        !ui.active -> "Starting Wi-Fi Direct network…"
        ui.paused -> "Paused · devices stay joined but get no internet"
        else -> "Broadcasting · ${devicesText(ui.clientCount)} · ${ui.activeFlows} flows"
    }

    ElevatedCard(shape = MaterialTheme.shapes.large, modifier = modifier.fillMaxWidth()) {
        ListItem(
            colors = ListItemDefaults.colors(containerColor = Color.Transparent),
            leadingContent = { IconAvatar(Icons.Rounded.WifiTethering, avatarColors.first, avatarColors.second) },
            headlineContent = { Text("Share without hotspot", style = MaterialTheme.typography.titleMedium) },
            supportingContent = { Text(supporting) },
            trailingContent = {
                Switch(
                    checked = ui.enabled,
                    onCheckedChange = onToggle,
                    thumbContent = if (ui.enabled) {
                        { Icon(Icons.Rounded.Check, null, Modifier.size(SwitchDefaults.IconSize)) }
                    } else {
                        null
                    },
                    modifier = Modifier.semantics { contentDescription = "Wi-Fi Direct sharing" },
                )
            },
        )

        if (!ui.permissionGranted) {
            Surface(
                color = MaterialTheme.colorScheme.errorContainer,
                contentColor = MaterialTheme.colorScheme.onErrorContainer,
                shape = MaterialTheme.shapes.medium,
                modifier = Modifier.padding(horizontal = Space.lg).padding(bottom = Space.lg).fillMaxWidth(),
            ) {
                Row(Modifier.padding(Space.md), verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        "Wi-Fi Direct permission is needed to broadcast a network from this phone.",
                        style = MaterialTheme.typography.bodySmall,
                        modifier = Modifier.weight(1f),
                    )
                    Spacer(Modifier.width(Space.sm))
                    FilledTonalButton(onClick = onRequestPermission) { Text("Allow") }
                }
            }
        }

        AnimatedVisibility(
            visible = ui.enabled,
            enter = expandVertically(Motion.springSpatialDefault()) + fadeIn(tween(Motion.DurMedium)),
            exit = shrinkVertically(tween(Motion.DurShort)) + fadeOut(tween(Motion.DurShort)),
        ) {
            Column(
                Modifier.padding(start = Space.lg, end = Space.lg, bottom = Space.lg),
                verticalArrangement = Arrangement.spacedBy(Space.sm),
            ) {
                FlowRow(horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                    FilledTonalButton(onClick = { onPause(!ui.paused) }) {
                        Icon(if (ui.paused) Icons.Rounded.PlayArrow else Icons.Rounded.Pause, null, Modifier.size(18.dp))
                        Spacer(Modifier.width(Space.sm))
                        Text(if (ui.paused) "Resume" else "Pause")
                    }
                    OutlinedButton(onClick = { sheet = HotspotSheet.QR }, enabled = ui.ssid.isNotBlank()) {
                        Icon(Icons.Rounded.QrCode2, null, Modifier.size(18.dp))
                        Spacer(Modifier.width(Space.sm))
                        Text("Show QR")
                    }
                    AssistChip(
                        onClick = onOpenDevices,
                        label = { Text(devicesText(ui.clientCount)) },
                        leadingIcon = { Icon(Icons.Rounded.Devices, null, Modifier.size(AssistChipDefaults.IconSize)) },
                    )
                }

                if (ui.ssid.isNotBlank()) {
                    CredentialRow(
                        label = "Wi-Fi name",
                        shown = ui.ssid,
                        onCopy = { onCopy("Wi-Fi name", ui.ssid) },
                    )
                }
                if (ui.passphrase.isNotBlank()) {
                    CredentialRow(
                        label = "Password",
                        shown = if (revealed) ui.passphrase else maskSecret(ui.passphrase),
                        onCopy = { onCopy("Wi-Fi password", ui.passphrase) },
                        reveal = revealed,
                        onToggleReveal = { revealed = !revealed },
                    )
                }

                TextButton(onClick = { proxyExpanded = !proxyExpanded }) {
                    Text("Proxy settings for other devices")
                    Spacer(Modifier.width(Space.xs))
                    Icon(if (proxyExpanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore, null)
                }
                AnimatedVisibility(proxyExpanded) {
                    Column(verticalArrangement = Arrangement.spacedBy(Space.sm)) {
                        CredentialRow("HTTP proxy", ui.httpProxy, onCopy = { onCopy("HTTP proxy", ui.httpProxy) })
                        CredentialRow("Auto-proxy (PAC)", ui.pacUrl, onCopy = { onCopy("PAC URL", ui.pacUrl) })
                        CredentialRow("SOCKS5", ui.socksProxy, onCopy = { onCopy("SOCKS5 proxy", ui.socksProxy) })
                        Text(
                            "Set the device's Wi-Fi proxy to ${ui.httpProxy} (or the PAC URL). For step-by-step " +
                                "setup on iPhone, Android, PC, Mac, PlayStation, Switch or Fire TV, open " +
                                "http://${ui.httpProxy} on that device. Roku, Xbox and most smart TVs have no proxy setting.",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }

                FilledTonalButton(onClick = { sheet = HotspotSheet.ADD_DEVICE }, modifier = Modifier.fillMaxWidth()) {
                    Icon(Icons.Rounded.Add, null, Modifier.size(18.dp))
                    Spacer(Modifier.width(Space.sm))
                    Text("Add a device")
                }

                if (!ui.error.isNullOrBlank()) {
                    Text(ui.error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                }
            }
        }
    }

    if (sheet != HotspotSheet.NONE) {
        val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = sheet == HotspotSheet.QR)
        val sheetServiceState = remember(ui) { ui.asServiceState() }
        ModalBottomSheet(onDismissRequest = { sheet = HotspotSheet.NONE }, sheetState = sheetState) {
            Column(
                Modifier
                    .fillMaxWidth()
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = Space.lg)
                    .padding(bottom = Space.xl)
                    .navigationBarsPadding(),
                verticalArrangement = Arrangement.spacedBy(Space.md),
            ) {
                when (sheet) {
                    HotspotSheet.QR -> {
                        if (ui.ssid.isBlank()) {
                            Text("The network name isn't ready yet. Try again in a moment.")
                        } else {
                            JoinQrCard(serviceState = sheetServiceState)
                        }
                    }
                    HotspotSheet.ADD_DEVICE -> AddDeviceCard(serviceState = sheetServiceState)
                    HotspotSheet.NONE -> Unit
                }
            }
        }
    }
}

private fun devicesText(n: Int) = when (n) {
    0 -> "No devices"
    1 -> "1 device"
    else -> "$n devices"
}

@Composable
private fun CredentialRow(
    label: String,
    shown: String,
    onCopy: () -> Unit,
    reveal: Boolean? = null,
    onToggleReveal: (() -> Unit)? = null,
) {
    Surface(
        color = MaterialTheme.colorScheme.surfaceContainerHigh,
        shape = MaterialTheme.shapes.medium,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(Modifier.padding(start = Space.lg, end = Space.xs), verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f).padding(vertical = 10.dp)) {
                Text(label, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(shown, style = MaterialTheme.typography.bodyLarge.merge(MonoCredentialStyle), maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            if (reveal != null && onToggleReveal != null) {
                IconButton(onClick = onToggleReveal) {
                    Icon(
                        if (reveal) Icons.Rounded.VisibilityOff else Icons.Rounded.Visibility,
                        contentDescription = if (reveal) "Hide $label" else "Show $label",
                    )
                }
            }
            IconButton(onClick = onCopy) {
                Icon(Icons.Rounded.ContentCopy, contentDescription = "Copy $label")
            }
        }
    }
}
