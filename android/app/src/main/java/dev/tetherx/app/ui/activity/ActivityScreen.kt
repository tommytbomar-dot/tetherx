package dev.tetherx.app.ui.activity

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.ServiceState

/** Activity tab. Placeholder: owned and replaced by the Devices/Activity engineer. */
@Composable
fun ActivityScreen(state: ServiceState, modifier: Modifier = Modifier) {
    Column(modifier.padding(16.dp)) { Text("Days of history: ${state.usageHistory.size}") }
}
