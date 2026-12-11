package dev.tetherx.app.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.ServiceState

/** Kinds of device a user can pick in "Add a device". */
enum class DeviceKind(val label: String) {
    TV("TV / streaming stick"),
    CONSOLE("Game console"),
    COMPUTER("Laptop / PC"),
    PHONE("Phone / tablet"),
    ROUTER("Travel router"),
    OTHER("Something else"),
}

/** One device's setup guide: numbered steps plus an optional warning. */
data class DeviceGuide(val steps: List<String>, val note: String? = null)

/**
 * Plain-language setup steps for [kind], filled in with the live network details.
 * Pure function so it can be unit tested without Compose.
 */
fun deviceGuide(
    kind: DeviceKind,
    ssid: String,
    passphrase: String,
    host: String,
    httpPort: Int,
    socksPort: Int,
): DeviceGuide {
    val join = if (passphrase.isNotBlank()) {
        "Join the Wi-Fi \"$ssid\" with password $passphrase."
    } else {
        "Join the Wi-Fi \"$ssid\"."
    }
    val proxy = "$host:$httpPort"
    val pac = "http://$proxy/proxy.pac"
    return when (kind) {
        DeviceKind.TV -> DeviceGuide(
            steps = listOf(
                join,
                "Fire TV / Google TV: from a computer with adb, run  adb shell settings put global http_proxy $proxy  (undo later with  adb shell settings put global http_proxy :0 ).",
                "Or open http://$proxy in the TV's browser for more options.",
            ),
            note = "Roku, Samsung and LG TVs have no proxy setting. Use a travel router (below) or a laptop running  tetherx gateway on .",
        )
        DeviceKind.CONSOLE -> DeviceGuide(
            steps = listOf(
                join,
                "PlayStation: Settings → Network → Set Up Internet Connection → your Wi-Fi → Advanced → Proxy Server: Use, address $host, port $httpPort.",
                "Switch: System Settings → Internet → your Wi-Fi → Change Settings → Proxy Settings: On, server $host, port $httpPort.",
            ),
            note = "Xbox has no proxy setting. Use a travel router or a laptop gateway. Online game voice/matchmaking may be limited through a proxy.",
        )
        DeviceKind.COMPUTER -> DeviceGuide(
            steps = listOf(
                join,
                "Windows: Settings → Network → Proxy → Use setup script: $pac",
                "Mac: System Settings → Wi-Fi → Details → Proxies → Automatic proxy configuration: $pac",
                "Linux: Settings → Network → Proxy → Automatic: $pac",
            ),
            note = "For the whole computer (games, every app), install TetherX desktop instead.",
        )
        DeviceKind.PHONE -> DeviceGuide(
            steps = listOf(
                join,
                "iPhone/iPad: Settings → Wi-Fi → ⓘ next to \"$ssid\" → Configure Proxy → Automatic → URL $pac",
                "Android: long-press \"$ssid\" → Modify → Advanced → Proxy: Manual, host $host, port $httpPort.",
            ),
        )
        DeviceKind.ROUTER -> DeviceGuide(
            steps = listOf(
                "Set the router (GL.iNet/OpenWrt) to repeater mode and join \"$ssid\"${if (passphrase.isNotBlank()) " with password $passphrase" else ""}.",
                "Install hev-socks5-tunnel on it and point it at SOCKS5 $host:$socksPort (TCP and UDP).",
                "Connect TVs and consoles to the router's own Wi-Fi. They need no setup.",
            ),
            note = "This is the way to reach Roku, Xbox and smart TVs without a laptop.",
        )
        DeviceKind.OTHER -> DeviceGuide(
            steps = listOf(
                join,
                "If the device has a proxy setting, use HTTP proxy $proxy or auto-config URL $pac.",
                "Apps that ask for SOCKS5 can use $host:$socksPort.",
                "Open http://$proxy on the device for step-by-step help.",
            ),
        )
    }
}

@Composable
fun AddDeviceCard(serviceState: ServiceState) {
    var selected by rememberSaveable { mutableStateOf<DeviceKind?>(null) }
    val host = serviceState.wifiDirectHost.ifBlank { "192.168.49.1" }

    ElevatedCard(
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = "Add a device",
                style = MaterialTheme.typography.titleSmall,
                fontWeight = FontWeight.SemiBold,
            )
            Text(
                text = "What are you connecting?",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            DeviceKind.entries.chunked(2).forEach { pair ->
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth()) {
                    pair.forEach { kind ->
                        FilterChip(
                            selected = selected == kind,
                            onClick = { selected = if (selected == kind) null else kind },
                            label = { Text(kind.label) },
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
            }

            val kind = selected
            if (kind != null) {
                val guide = deviceGuide(
                    kind = kind,
                    ssid = serviceState.wifiDirectSsid,
                    passphrase = serviceState.wifiDirectPassphrase,
                    host = host,
                    httpPort = serviceState.wifiDirectHttpProxyPort,
                    socksPort = serviceState.wifiDirectSocksPort,
                )
                Surface(
                    color = MaterialTheme.colorScheme.surfaceVariant,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        modifier = Modifier.padding(12.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        guide.steps.forEachIndexed { i, step ->
                            Text(
                                text = "${i + 1}. $step",
                                style = MaterialTheme.typography.bodySmall,
                            )
                        }
                        guide.note?.let {
                            Text(
                                text = it,
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.tertiary,
                                fontWeight = FontWeight.SemiBold,
                            )
                        }
                    }
                }
            }
        }
    }
}
