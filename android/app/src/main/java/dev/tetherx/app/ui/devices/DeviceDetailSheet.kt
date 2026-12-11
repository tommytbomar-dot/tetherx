package dev.tetherx.app.ui.devices

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.ButtonDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.ui.formatBytes

/**
 * Per-device settings. Changes are applied optimistically to a local copy and sent through
 * [onSave] immediately (the name is sent on Done / when the sheet closes).
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun DeviceDetailSheet(
    device: DeviceItem,
    days: List<String>,
    dailyBytes: List<Long>,
    nowMs: Long,
    today: String,
    /** Bytes this device used since the billing cycle started. */
    cycleBytes: Long,
    /** "Resets on day N…" explanation under the cycle-cap chips. */
    cycleNote: String,
    onSave: (DeviceProfile) -> Unit,
    onForget: () -> Unit,
) {
    var profile by remember(device.address) { mutableStateOf(device.profile) }
    LaunchedEffect(device.profile) { profile = device.profile }
    var nameText by rememberSaveable(device.address) { mutableStateOf(device.profile.name) }
    val focus = LocalFocusManager.current
    var forgotten by remember(device.address) { mutableStateOf(false) }

    fun update(p: DeviceProfile) {
        profile = p
        onSave(p)
    }

    fun commitName() {
        if (forgotten) return
        val trimmed = nameText.trim()
        if (trimmed != profile.name) update(profile.copy(name = trimmed))
    }

    // Save a pending rename when the sheet goes away.
    val latestCommit by rememberUpdatedState(::commitName)
    DisposableEffect(device.address) { onDispose { latestCommit() } }

    val kind = ClientKind.parse(profile.kind) ?: ClientKind.guess(profile.name)
    val fractions = remember(dailyBytes) { barFractions(dailyBytes) }
    val dayLabels = remember(days) { days.map(::shortDayLabel) }
    val weekTotal = remember(dailyBytes) { dailyBytes.sum() }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .verticalScroll(rememberScrollState())
            .padding(horizontal = 20.dp)
            .padding(bottom = 24.dp),
        verticalArrangement = Arrangement.spacedBy(14.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(14.dp)) {
            DeviceAvatar(kind, device.online, size = 56)
            Column(Modifier.weight(1f)) {
                Text(
                    profile.name.ifBlank { device.address },
                    style = MaterialTheme.typography.titleLarge,
                )
                Text(
                    buildString {
                        append(device.address).append(" · ")
                        append(if (device.online) "Online" else lastSeenLabel(device, nowMs, today))
                    },
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }

        OutlinedTextField(
            value = nameText,
            onValueChange = { nameText = it.take(40) },
            label = { Text("Name") },
            placeholder = { Text(device.address) },
            singleLine = true,
            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
            keyboardActions = KeyboardActions(onDone = {
                commitName()
                focus.clearFocus()
            }),
            trailingIcon = {
                if (nameText.trim() != profile.name) {
                    IconButton(onClick = { commitName(); focus.clearFocus() }) {
                        Icon(Icons.Rounded.Check, contentDescription = "Save name")
                    }
                }
            },
            modifier = Modifier.fillMaxWidth(),
        )

        SheetLabel("Type")
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            ClientKind.entries.forEach { k ->
                FilterChip(
                    selected = k == kind,
                    onClick = { if (k.key != profile.kind) update(profile.copy(kind = k.key)) },
                    label = { Text(k.label) },
                    leadingIcon = { Icon(k.icon(), contentDescription = null, modifier = Modifier.size(18.dp)) },
                )
            }
        }

        HorizontalDivider()
        ListItem(
            colors = ListItemDefaults.colors(containerColor = Color.Transparent),
            headlineContent = { Text("Block internet") },
            supportingContent = { Text("Stops this device from using your connection.") },
            trailingContent = {
                Switch(checked = profile.blocked, onCheckedChange = { update(profile.copy(blocked = it)) })
            },
        )

        SheetLabel("Speed limit")
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            SPEED_LIMIT_OPTIONS_KBPS.forEach { kbps ->
                FilterChip(
                    selected = profile.speedLimitKbps == kbps,
                    onClick = { update(profile.copy(speedLimitKbps = kbps)) },
                    label = { Text(speedLimitLabel(kbps)) },
                )
            }
        }

        SheetLabel("Daily data cap")
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            DAILY_CAP_OPTIONS_MB.forEach { mb ->
                FilterChip(
                    selected = profile.dailyCapMb == mb,
                    onClick = { update(profile.copy(dailyCapMb = mb)) },
                    label = { Text(dailyCapLabel(mb)) },
                )
            }
        }

        Row(verticalAlignment = Alignment.Bottom) {
            SheetLabel("Billing-cycle cap", Modifier.weight(1f))
            Text(
                "This cycle ${formatBytes(cycleBytes)}",
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            CYCLE_CAP_OPTIONS_MB.forEach { mb ->
                FilterChip(
                    selected = profile.cycleCapMb.coerceAtLeast(0) == mb,
                    onClick = { update(profile.copy(cycleCapMb = mb)) },
                    label = { Text(dailyCapLabel(mb)) },
                )
            }
        }
        Text(
            cycleNote,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )

        HorizontalDivider()
        Row(verticalAlignment = Alignment.Bottom) {
            SheetLabel("Last 7 days", Modifier.weight(1f))
            Text(
                "Today ${formatBytes(device.todayTotal)} · Week ${formatBytes(weekTotal)}",
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        UsageBarChart(
            fractions = fractions,
            barColor = MaterialTheme.colorScheme.primary,
            trackColor = MaterialTheme.colorScheme.surfaceVariant,
            description = "Data used each of the last 7 days",
            modifier = Modifier.fillMaxWidth().height(72.dp),
        )
        Row(Modifier.fillMaxWidth()) {
            dayLabels.forEach {
                Text(
                    it,
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.weight(1f),
                )
            }
        }

        Spacer(Modifier.height(4.dp))
        OutlinedButton(
            onClick = {
                forgotten = true
                onForget()
            },
            colors = ButtonDefaults.outlinedButtonColors(contentColor = MaterialTheme.colorScheme.error),
            modifier = Modifier.fillMaxWidth(),
        ) {
            Icon(Icons.Rounded.Delete, contentDescription = null, modifier = Modifier.size(18.dp))
            Spacer(Modifier.size(8.dp))
            Text("Forget device")
        }
    }
}

@Composable
private fun SheetLabel(text: String, modifier: Modifier = Modifier) {
    Text(text, style = MaterialTheme.typography.titleSmall, modifier = modifier)
}
