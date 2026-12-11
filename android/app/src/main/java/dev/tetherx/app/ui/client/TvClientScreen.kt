package dev.tetherx.app.ui.client

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import dev.tetherx.app.client.ClientController
import dev.tetherx.app.client.ClientPhase
import dev.tetherx.app.client.ClientStatusText
import dev.tetherx.app.client.HostEndpoint
import dev.tetherx.app.client.HostParseResult
import dev.tetherx.app.ui.formatBytes

private val ButtonShape = RoundedCornerShape(36.dp)

/**
 * TV client screen: a big status card and exactly one button, which takes focus on open so the
 * remote's center key works at once. Uses the saved host (default 192.168.49.1:1081); there is
 * no text entry on TV.
 */
@Composable
fun TvClientScreen(
    supported: Boolean,
    androidRelease: String,
    savedHost: String?,
    onConnect: (HostEndpoint) -> Unit,
    onDisconnect: () -> Unit,
    onClose: () -> Unit,
) {
    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(MaterialTheme.colorScheme.background)
            // TV overscan-safe margins.
            .padding(horizontal = 48.dp, vertical = 27.dp),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            modifier = Modifier.widthIn(max = 760.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(24.dp),
        ) {
            Text("TetherX", style = MaterialTheme.typography.headlineMedium, color = MaterialTheme.colorScheme.primary)
            if (supported) {
                SupportedContent(savedHost, onConnect, onDisconnect)
            } else {
                UnsupportedContent(androidRelease, onClose)
            }
        }
    }
}

@Composable
private fun SupportedContent(
    savedHost: String?,
    onConnect: (HostEndpoint) -> Unit,
    onDisconnect: () -> Unit,
) {
    val status by ClientController.status.collectAsState()
    val (role, icon) = statusStyle(status.phase)
    val host = status.host.ifBlank { savedHost ?: HostEndpoint.DEFAULT.display() }
    val sessionActive = status.phase.active || status.phase == ClientPhase.STOPPING

    Surface(shape = MaterialTheme.shapes.extraLarge, color = role.container, modifier = Modifier.fillMaxWidth()) {
        Column(
            modifier = Modifier.padding(32.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Icon(icon, contentDescription = null, tint = role.onContainer, modifier = Modifier.size(64.dp))
            Text(ClientStatusText.title(status), style = MaterialTheme.typography.displaySmall, color = role.onContainer)
            Text(
                ClientStatusText.detail(status),
                style = MaterialTheme.typography.titleLarge,
                color = role.onContainer,
                textAlign = TextAlign.Center,
            )
            Text("Host $host", style = MaterialTheme.typography.titleMedium, color = role.onContainer.copy(alpha = 0.8f))
            if (status.tunnelUp) TvTraffic(role.onContainer)
        }
    }

    TvButton(
        label = when (status.phase) {
            ClientPhase.STOPPING -> "Stopping…"
            ClientPhase.STOPPED, ClientPhase.FAILED -> "Connect"
            else -> "Disconnect"
        },
        onClick = {
            when {
                status.phase == ClientPhase.STOPPING -> Unit // Stays focusable; just ignore.
                sessionActive -> onDisconnect()
                else -> (HostEndpoint.parse(host) as? HostParseResult.Valid)?.let { onConnect(it.endpoint) }
                    ?: onConnect(HostEndpoint.DEFAULT)
            }
        },
    )

    Text(
        "First join the host phone's Wi-Fi (DIRECT-…). If the TV warns about no internet, keep the connection.",
        style = MaterialTheme.typography.bodyLarge,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        textAlign = TextAlign.Center,
    )
}

@Composable
private fun UnsupportedContent(androidRelease: String, onClose: () -> Unit) {
    Surface(shape = MaterialTheme.shapes.extraLarge, color = MaterialTheme.colorScheme.surfaceContainer, modifier = Modifier.fillMaxWidth()) {
        Column(
            modifier = Modifier.padding(32.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text("Client mode isn't available on this TV", style = MaterialTheme.typography.headlineSmall, textAlign = TextAlign.Center)
            Text(
                "It needs Android 10 or newer (Fire OS 8 or newer on Fire TV). This device runs Android $androidRelease.",
                style = MaterialTheme.typography.titleMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                textAlign = TextAlign.Center,
            )
        }
    }
    TvButton(label = "Close", onClick = onClose)
}

/** Large pill button that takes focus on first composition and shows a clear focus ring. */
@Composable
private fun TvButton(label: String, onClick: () -> Unit) {
    val focusRequester = remember { FocusRequester() }
    var focused by remember { mutableStateOf(false) }
    Button(
        onClick = onClick,
        shape = ButtonShape,
        modifier = Modifier
            .focusRequester(focusRequester)
            .onFocusChanged { focused = it.isFocused }
            .border(4.dp, if (focused) MaterialTheme.colorScheme.onSurface else Color.Transparent, ButtonShape)
            .height(72.dp)
            .widthIn(min = 360.dp),
    ) {
        Text(label, style = MaterialTheme.typography.titleLarge)
    }
    LaunchedEffect(Unit) { runCatching { focusRequester.requestFocus() } }
}

@Composable
private fun TvTraffic(color: Color) {
    val traffic by ClientController.traffic.collectAsState()
    Row(
        modifier = Modifier.clearAndSetSemantics { contentDescription = "Upload and download totals" },
        horizontalArrangement = Arrangement.spacedBy(32.dp),
    ) {
        Text("↑ ${formatBytes(traffic.upBytes)}", style = MaterialTheme.typography.titleLarge, color = color)
        Text("↓ ${formatBytes(traffic.downBytes)}", style = MaterialTheme.typography.titleLarge, color = color)
    }
}
