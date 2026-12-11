package dev.tetherx.app.ui.client

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.CloudOff
import androidx.compose.material.icons.rounded.PowerSettingsNew
import androidx.compose.material.icons.rounded.Sync
import androidx.compose.material.icons.rounded.VpnKey
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import dev.tetherx.app.client.ClientController
import dev.tetherx.app.client.ClientPhase
import dev.tetherx.app.client.ClientSnapshot
import dev.tetherx.app.client.ClientStatusText
import dev.tetherx.app.client.HostEndpoint
import dev.tetherx.app.client.HostParseResult
import dev.tetherx.app.service.TetherXService
import dev.tetherx.app.ui.components.Banner
import dev.tetherx.app.ui.components.SectionHeader
import dev.tetherx.app.ui.components.Space
import dev.tetherx.app.ui.components.StepLine
import dev.tetherx.app.ui.components.TxCard
import dev.tetherx.app.ui.formatBytes
import dev.tetherx.app.ui.theme.StatusRole
import dev.tetherx.app.ui.theme.TetherXTheme
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map

/** Phone/tablet screen for client mode: host field, Connect/Disconnect, status and traffic. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ClientScreen(
    savedHost: String?,
    onBack: () -> Unit,
    onConnect: (HostEndpoint) -> Unit,
    onDisconnect: () -> Unit,
) {
    val status by ClientController.status.collectAsState()
    // Only the one boolean this screen needs from the host service's state.
    val hostVpnActive by remember {
        TetherXService.stateFlow.map { it.running && it.vpnActive }.distinctUntilChanged()
    }.collectAsState(initial = false)

    var hostText by rememberSaveable { mutableStateOf("") }
    var edited by rememberSaveable { mutableStateOf(false) }
    var error by rememberSaveable { mutableStateOf<String?>(null) }
    LaunchedEffect(savedHost) {
        if (savedHost != null && !edited) hostText = savedHost
    }

    val sessionActive = status.phase.active || status.phase == ClientPhase.STOPPING
    val submit = {
        when (val parsed = HostEndpoint.parse(hostText)) {
            is HostParseResult.Invalid -> error = parsed.message
            is HostParseResult.Valid -> {
                error = null
                hostText = parsed.endpoint.display()
                onConnect(parsed.endpoint)
            }
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Use this device as a client") },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back")
                    }
                },
            )
        },
    ) { inner ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(inner)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Space.screen, vertical = Space.sm),
            verticalArrangement = Arrangement.spacedBy(Space.md),
        ) {
            StatusCard(status)

            Banner(
                visible = hostVpnActive,
                icon = Icons.Rounded.VpnKey,
                title = "Sharing on this device is using the VPN",
                body = "Android allows one VPN at a time. Connecting here replaces it.",
                container = MaterialTheme.colorScheme.tertiaryContainer,
                onContainer = MaterialTheme.colorScheme.onTertiaryContainer,
            )

            SectionHeader("Host phone")
            OutlinedTextField(
                value = hostText,
                onValueChange = {
                    hostText = it
                    edited = true
                    error = null
                },
                modifier = Modifier.fillMaxWidth(),
                label = { Text("Host address") },
                placeholder = { Text(HostEndpoint.DEFAULT.display()) },
                singleLine = true,
                enabled = !sessionActive,
                isError = error != null,
                supportingText = {
                    Text(error ?: "Address and SOCKS port of the phone running TetherX sharing")
                },
                textStyle = MaterialTheme.typography.bodyLarge.copy(fontFamily = FontFamily.Monospace),
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri, imeAction = ImeAction.Go),
                keyboardActions = KeyboardActions(onGo = { if (!sessionActive) submit() }),
            )

            Button(
                onClick = { if (sessionActive) onDisconnect() else submit() },
                enabled = status.phase != ClientPhase.STOPPING,
                modifier = Modifier.fillMaxWidth().height(52.dp),
            ) {
                Text(
                    when (status.phase) {
                        ClientPhase.STOPPING -> "Stopping…"
                        ClientPhase.CONNECTING, ClientPhase.CONNECTED, ClientPhase.HOST_UNREACHABLE -> "Disconnect"
                        ClientPhase.STOPPED, ClientPhase.FAILED -> "Connect"
                    },
                )
            }

            SectionHeader("How it works")
            TxCard {
                Column(verticalArrangement = Arrangement.spacedBy(Space.sm)) {
                    StepLine(1, "On the host phone, open TetherX and turn on the Wi-Fi Direct hotspot.")
                    StepLine(2, "On this device, join that Wi-Fi network (DIRECT-…). If Android says it has no internet, choose to stay connected.")
                    StepLine(3, "Tap Connect and allow the VPN request. Every app on this device then uses the host phone's connection.")
                }
            }
            Spacer(Modifier.height(Space.xl))
        }
    }
}

@Composable
private fun StatusCard(status: ClientSnapshot) {
    val (role, icon) = statusStyle(status.phase)
    TxCard(containerColor = role.container) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(icon, contentDescription = null, tint = role.onContainer)
            Spacer(Modifier.width(Space.md))
            Column(Modifier.weight(1f)) {
                Text(ClientStatusText.title(status), style = MaterialTheme.typography.titleLarge, color = role.onContainer)
                Text(ClientStatusText.detail(status), style = MaterialTheme.typography.bodyMedium, color = role.onContainer)
            }
        }
        if (status.tunnelUp) {
            Spacer(Modifier.height(Space.md))
            TrafficLine(role)
        }
    }
}

/** Collects only the traffic flow, so the 2 s tick recomposes just this line. */
@Composable
private fun TrafficLine(role: StatusRole) {
    val traffic by ClientController.traffic.collectAsState()
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clearAndSetSemantics { contentDescription = "Upload and download totals" },
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Text("↑ Up ${formatBytes(traffic.upBytes)}", style = MaterialTheme.typography.labelLarge, color = role.onContainer)
        Text("↓ Down ${formatBytes(traffic.downBytes)}", style = MaterialTheme.typography.labelLarge, color = role.onContainer)
    }
}

@Composable
internal fun statusStyle(phase: ClientPhase): Pair<StatusRole, ImageVector> {
    val colors = TetherXTheme.status
    return when (phase) {
        ClientPhase.CONNECTED -> colors.connected to Icons.Rounded.CheckCircle
        ClientPhase.CONNECTING, ClientPhase.STOPPING -> colors.connecting to Icons.Rounded.Sync
        ClientPhase.HOST_UNREACHABLE, ClientPhase.FAILED -> colors.error to Icons.Rounded.CloudOff
        ClientPhase.STOPPED -> colors.idle to Icons.Rounded.PowerSettingsNew
    }
}
