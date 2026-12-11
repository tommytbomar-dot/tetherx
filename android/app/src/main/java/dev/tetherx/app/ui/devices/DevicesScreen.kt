package dev.tetherx.app.ui.devices

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.TetherXActions

/** Devices tab. Placeholder: owned and replaced by the Devices/Activity engineer. */
@Composable
fun DevicesScreen(state: ServiceState, actions: TetherXActions, modifier: Modifier = Modifier) {
    Column(modifier.padding(16.dp)) { Text("Devices: ${state.wifiDirectDevices.size}") }
}
