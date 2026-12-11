package dev.tetherx.app.ui

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.common.BitMatrix
import com.google.zxing.qrcode.QRCodeWriter
import com.google.zxing.qrcode.decoder.ErrorCorrectionLevel
import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.net.SetupProfiles
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.transport.WifiDirectController

/** Encodes [payload] as a QR module matrix (1 module per bit, 2-module quiet zone). */
fun encodeQrMatrix(payload: String): BitMatrix? = runCatching {
    QRCodeWriter().encode(
        payload,
        BarcodeFormat.QR_CODE,
        0,
        0,
        mapOf(
            EncodeHintType.ERROR_CORRECTION to ErrorCorrectionLevel.M,
            EncodeHintType.MARGIN to 2,
            EncodeHintType.CHARACTER_SET to "UTF-8",
        ),
    )
}.getOrNull()

/**
 * "Scan to join, then scan to set up" card: a standard Wi-Fi QR code any phone camera
 * understands, then a QR for the setup page the phone's proxy serves, which sets the
 * guest's proxy in one tap where the OS allows it (Apple profile, Windows/Linux paste line).
 */
@Composable
fun JoinQrCard(serviceState: ServiceState) {
    val ssid = serviceState.wifiDirectSsid
    val pass = serviceState.wifiDirectPassphrase
    if (ssid.isBlank()) return
    val payload = WifiDirectController.buildWifiQrPayload(ssid, pass)
    val matrix = remember(payload) { encodeQrMatrix(payload) } ?: return
    val setupUrl = SetupProfiles.setupPageUrl(
        host = serviceState.wifiDirectHost.ifBlank { WifiDirectController.DEFAULT_OWNER_IP },
        httpPort = serviceState.wifiDirectHttpProxyPort,
    )
    val setupMatrix = remember(setupUrl) { encodeQrMatrix(setupUrl) }

    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = Modifier.fillMaxWidth()) {
        Column(
            modifier = Modifier.padding(16.dp).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(10.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Text(
                text = "Scan to join, then scan to set up",
                style = MaterialTheme.typography.titleSmall,
                fontWeight = FontWeight.SemiBold,
                modifier = Modifier.fillMaxWidth(),
            )
            QrStepLabel("1. Join the Wi-Fi")
            QrTile(matrix, description = "Wi-Fi QR code")
            Text(
                text = "Point a phone or tablet camera here to join \"$ssid\".",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (setupMatrix != null) {
                QrStepLabel("2. Set up the proxy")
                QrTile(setupMatrix, description = "Setup page QR code")
                Text(
                    text = setupUrl,
                    style = MaterialTheme.typography.bodyMedium,
                    fontWeight = FontWeight.SemiBold,
                    color = MaterialTheme.colorScheme.primary,
                )
                Text(
                    text = "Once joined, scan this on the same device (or type the address). iPhone, iPad " +
                        "and Mac get a one-tap profile; Windows and Linux get a line to paste; other " +
                        "devices get short steps.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

@Composable
private fun QrStepLabel(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelLarge,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.fillMaxWidth(),
    )
}

/** White QR tile. Screen readers get a fixed label, never the payload (it holds the password). */
@Composable
private fun QrTile(matrix: BitMatrix, description: String) {
    Box(
        modifier = Modifier
            .size(220.dp)
            .background(Color.White, RoundedCornerShape(8.dp))
            .clearAndSetSemantics { contentDescription = description },
    ) {
        Canvas(modifier = Modifier.size(220.dp)) {
            val cell = size.width / matrix.width
            for (y in 0 until matrix.height) {
                for (x in 0 until matrix.width) {
                    if (matrix[x, y]) {
                        drawRect(
                            color = Color.Black,
                            topLeft = Offset(x * cell, y * cell),
                            size = Size(cell + 0.5f, cell + 0.5f),
                        )
                    }
                }
            }
        }
    }
}

/** One row of the connected-devices list. */
data class DeviceRow(val title: String, val detail: String, val active: Boolean)

/**
 * Builds the device list: devices that used the proxy (with data used), then Wi-Fi
 * Direct clients that joined but haven't sent traffic yet. Pure for testing.
 */
fun buildDeviceRows(
    usage: List<ProxyClientStats>,
    joinedNames: List<String>,
    nowMs: Long,
): List<DeviceRow> {
    val rows = usage
        .filter { it.address != "127.0.0.1" && it.address != "::1" }
        .map { u ->
            val active = u.activeConnections > 0
            val status = when {
                active -> "${u.activeConnections} active"
                else -> "idle ${formatAgo(nowMs - u.lastSeenMs)}"
            }
            DeviceRow(
                title = u.address,
                detail = "↓ ${formatBytes(u.rxBytes)}  ↑ ${formatBytes(u.txBytes)}  •  $status",
                active = active,
            )
        }
        .toMutableList()
    val extraJoined = (joinedNames.size - rows.size).coerceAtLeast(0)
    if (extraJoined > 0) {
        val names = joinedNames.filter { it.isNotBlank() }
        rows += DeviceRow(
            title = if (names.isNotEmpty()) names.joinToString(", ") else "$extraJoined device(s)",
            detail = "On the Wi-Fi • no proxy traffic yet. Check its proxy setting.",
            active = false,
        )
    }
    return rows
}

private fun formatAgo(ms: Long): String {
    val s = (ms / 1000).coerceAtLeast(0)
    return when {
        s < 60 -> "${s}s"
        s < 3600 -> "${s / 60}m"
        else -> "${s / 3600}h"
    }
}

@Composable
fun ConnectedDevicesCard(serviceState: ServiceState) {
    val rows = buildDeviceRows(
        usage = serviceState.wifiDirectDevices,
        joinedNames = serviceState.wifiDirectClientNames,
        nowMs = System.currentTimeMillis(),
    )
    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = Modifier.fillMaxWidth()) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = "Connected devices",
                style = MaterialTheme.typography.titleSmall,
                fontWeight = FontWeight.SemiBold,
            )
            if (rows.isEmpty()) {
                Text(
                    text = "No devices yet. Scan the QR code or pick a device below.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            rows.forEach { row ->
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Box(
                        modifier = Modifier
                            .size(8.dp)
                            .background(
                                if (row.active) MaterialTheme.colorScheme.secondary else MaterialTheme.colorScheme.outline,
                                RoundedCornerShape(4.dp),
                            ),
                    )
                    Column(modifier = Modifier.padding(start = 10.dp)) {
                        Text(text = row.title, style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.SemiBold)
                        Text(
                            text = row.detail,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
        }
    }
}
