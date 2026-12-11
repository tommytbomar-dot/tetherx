package dev.tetherx.app.ui.settings

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.DataUsage
import androidx.compose.material.icons.rounded.Event
import androidx.compose.material.icons.rounded.History
import androidx.compose.material.icons.rounded.NotificationsActive
import androidx.compose.material.icons.rounded.PauseCircle
import androidx.compose.material.icons.rounded.Public
import androidx.compose.material.icons.rounded.SignalCellularAlt
import androidx.compose.material.icons.rounded.Tune
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import dev.tetherx.app.allowance.AllowanceHub
import dev.tetherx.app.allowance.AllowancePlan
import dev.tetherx.app.allowance.AutoPauseMode
import dev.tetherx.app.ui.allowance.CARRIER_PRESETS
import dev.tetherx.app.ui.allowance.PRESETS_NOTE
import dev.tetherx.app.ui.allowance.anchorLabel
import dev.tetherx.app.ui.allowance.calibrationLabel
import dev.tetherx.app.ui.allowance.capLabel
import dev.tetherx.app.ui.allowance.currentCycleKey
import dev.tetherx.app.ui.allowance.gbFieldText
import dev.tetherx.app.ui.allowance.parseGb
import dev.tetherx.app.ui.allowance.rekeySeed
import dev.tetherx.app.ui.allowance.seedLabel
import dev.tetherx.app.ui.allowance.thresholdsLabel
import dev.tetherx.app.ui.components.GroupedCard
import java.time.ZoneId

private enum class AllowanceDialog { CAP, DAY, ALERTS, SEED }

/**
 * "Hotspot allowance" settings group: plan size, reset day, time zone, alert thresholds,
 * "already used" seed and the guest auto-pause (off by default). Reads only [AllowanceHub.plan];
 * editing waits until the persisted plan has been loaded.
 */
@Composable
internal fun AllowanceSettingsGroup(onSave: (AllowancePlan) -> Unit) {
    val plan by AllowanceHub.plan.collectAsState()
    val loaded by AllowanceHub.loaded.collectAsState()
    var dialog by rememberSaveable { mutableStateOf<AllowanceDialog?>(null) }
    val systemZone = remember { ZoneId.systemDefault() }

    fun save(next: AllowancePlan) = onSave(next)

    val rows = buildList<@Composable () -> Unit> {
        add {
            SettingRow(
                icon = Icons.Rounded.DataUsage,
                title = "Track hotspot allowance",
                subtitle = when {
                    !loaded -> "Loading…"
                    plan.enabled && plan.capBytes > 0L -> "${capLabel(plan.capBytes)} · resets on day ${plan.anchorDay}"
                    plan.enabled -> "Set your plan's hotspot data below"
                    else -> "Alerts before you use up your plan's hotspot data"
                },
                trailing = {
                    Switch(
                        checked = plan.enabled,
                        enabled = loaded,
                        onCheckedChange = { on ->
                            save(plan.copy(enabled = on))
                            if (on && plan.capBytes <= 0L) dialog = AllowanceDialog.CAP
                        },
                        modifier = Modifier.semantics { contentDescription = "Track hotspot allowance" },
                    )
                },
                onClick = if (loaded) ({
                    val on = !plan.enabled
                    save(plan.copy(enabled = on))
                    if (on && plan.capBytes <= 0L) dialog = AllowanceDialog.CAP
                }) else null,
            )
        }
        if (plan.enabled && loaded) {
            add {
                SettingRow(
                    icon = Icons.Rounded.SignalCellularAlt,
                    title = "Hotspot data in your plan",
                    subtitle = capLabel(plan.capBytes),
                    onClick = { dialog = AllowanceDialog.CAP },
                )
            }
            add {
                SettingRow(
                    icon = Icons.Rounded.Event,
                    title = "Cycle resets on",
                    subtitle = anchorLabel(plan.anchorDay),
                    onClick = { dialog = AllowanceDialog.DAY },
                )
            }
            add {
                val locked = plan.timeZoneId.isNotBlank()
                fun toggle(lock: Boolean) {
                    val next = plan.copy(timeZoneId = if (lock) ZoneId.systemDefault().id else "")
                    save(rekeySeed(plan, next, System.currentTimeMillis(), systemZone))
                }
                SettingRow(
                    icon = Icons.Rounded.Public,
                    title = "Lock reset to this time zone",
                    subtitle = if (locked) {
                        "Locked to ${plan.timeZoneId}: travel won't move your reset"
                    } else {
                        "Follows the phone (${ZoneId.systemDefault().id})"
                    },
                    trailing = {
                        Switch(
                            checked = locked,
                            onCheckedChange = ::toggle,
                            modifier = Modifier.semantics { contentDescription = "Lock reset to this time zone" },
                        )
                    },
                    onClick = { toggle(!locked) },
                )
            }
            add {
                SettingRow(
                    icon = Icons.Rounded.NotificationsActive,
                    title = "Alerts at",
                    subtitle = thresholdsLabel(plan.thresholds),
                    onClick = { dialog = AllowanceDialog.ALERTS },
                )
            }
            add {
                SettingRow(
                    icon = Icons.Rounded.History,
                    title = "Already used this cycle",
                    subtitle = seedLabel(plan, System.currentTimeMillis(), systemZone),
                    onClick = { dialog = AllowanceDialog.SEED },
                )
            }
            add {
                val on = plan.autoPause == AutoPauseMode.GUESTS
                fun set(v: Boolean) = save(plan.copy(autoPause = if (v) AutoPauseMode.GUESTS else AutoPauseMode.OFF))
                SettingRow(
                    icon = Icons.Rounded.PauseCircle,
                    title = "Pause guest devices at 100%",
                    subtitle = "Wi-Fi Direct guests only, with a resume button. USB sharing to your computer is never paused; it only gets alerts.",
                    trailing = {
                        Switch(
                            checked = on,
                            onCheckedChange = ::set,
                            modifier = Modifier.semantics { contentDescription = "Pause guest devices at 100 percent" },
                        )
                    },
                    onClick = { set(!on) },
                )
            }
            calibrationLabel(plan.calibrationRatio)?.let { label ->
                add {
                    SettingRow(
                        icon = Icons.Rounded.Tune,
                        title = "Carrier calibration",
                        subtitle = label.replaceFirstChar { it.uppercase() },
                        trailing = { TextButton(onClick = { save(plan.copy(calibrationRatio = 1.0)) }) { Text("Reset") } },
                    )
                }
            }
        }
    }
    GroupedCard(rows = rows)

    when (dialog) {
        AllowanceDialog.CAP -> CapDialog(plan, onDismiss = { dialog = null }) { save(it); dialog = null }
        AllowanceDialog.DAY -> DayDialog(plan, onDismiss = { dialog = null }) {
            save(rekeySeed(plan, it, System.currentTimeMillis(), systemZone))
            dialog = null
        }
        AllowanceDialog.ALERTS -> AlertsDialog(plan, onDismiss = { dialog = null }) { save(it); dialog = null }
        AllowanceDialog.SEED -> SeedDialog(plan, systemZone, onDismiss = { dialog = null }) { save(it); dialog = null }
        null -> Unit
    }
}

@Composable
private fun CapDialog(plan: AllowancePlan, onDismiss: () -> Unit, onSave: (AllowancePlan) -> Unit) {
    var text by rememberSaveable { mutableStateOf(gbFieldText(plan.capBytes)) }
    val gb = parseGb(text)
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Hotspot data in your plan") },
        text = {
            Column(
                Modifier.heightIn(max = 420.dp).verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    "The hotspot (tethering) allowance from your plan, per billing cycle. Many \"unlimited\" plans have a separate, smaller hotspot amount.",
                    style = MaterialTheme.typography.bodyMedium,
                )
                OutlinedTextField(
                    value = text,
                    onValueChange = { text = it.take(8) },
                    label = { Text("GB per cycle") },
                    singleLine = true,
                    isError = text.isNotBlank() && gb == null,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
                    modifier = Modifier.fillMaxWidth(),
                )
                HorizontalDivider(Modifier.padding(vertical = 4.dp))
                Text("Common plans", style = MaterialTheme.typography.titleSmall)
                Text(PRESETS_NOTE, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                CARRIER_PRESETS.forEach { p ->
                    Text(
                        p.label,
                        style = MaterialTheme.typography.bodyMedium,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { text = p.hotspotGb.toString() }
                            .padding(vertical = 8.dp),
                    )
                }
            }
        },
        confirmButton = {
            TextButton(enabled = gb != null, onClick = {
                gb?.let { onSave(plan.copy(enabled = true, capBytes = AllowancePlan.gbToBytes(it))) }
            }) { Text("Save") }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun DayDialog(plan: AllowancePlan, onDismiss: () -> Unit, onSave: (AllowancePlan) -> Unit) {
    var day by rememberSaveable { mutableIntStateOf(plan.anchorDay) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Cycle resets on day") },
        text = {
            Column(
                Modifier.heightIn(max = 420.dp).verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    "Your bill's cycle start day (see your carrier's app). Days 29–31 use the last day in shorter months.",
                    style = MaterialTheme.typography.bodyMedium,
                )
                FlowRow(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    (1..31).forEach { d ->
                        FilterChip(selected = d == day, onClick = { day = d }, label = { Text("$d") })
                    }
                }
            }
        },
        confirmButton = { TextButton(onClick = { onSave(plan.copy(cycleAnchorDay = day)) }) { Text("Save") } },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun AlertsDialog(plan: AllowancePlan, onDismiss: () -> Unit, onSave: (AllowancePlan) -> Unit) {
    var selected by rememberSaveable { mutableStateOf(plan.activeThresholds) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Alert me at") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    "Each alert fires once per cycle, on the \"Data allowance\" notification channel.",
                    style = MaterialTheme.typography.bodyMedium,
                )
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    AllowancePlan.THRESHOLD_CHOICES.forEach { t ->
                        FilterChip(
                            selected = t in selected,
                            onClick = { selected = if (t in selected) selected - t else (selected + t).sorted() },
                            label = { Text("$t%") },
                        )
                    }
                }
            }
        },
        confirmButton = { TextButton(onClick = { onSave(plan.copy(thresholds = selected)) }) { Text("Save") } },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

@Composable
private fun SeedDialog(plan: AllowancePlan, systemZone: ZoneId, onDismiss: () -> Unit, onSave: (AllowancePlan) -> Unit) {
    val key = remember(plan) { currentCycleKey(plan, System.currentTimeMillis(), systemZone) }
    var text by rememberSaveable { mutableStateOf(gbFieldText(plan.seedFor(key))) }
    val gb = parseGb(text)
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Already used this cycle") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    "Hotspot data used this cycle before TetherX counted it. It is added to TetherX's count and cleared at the next reset.",
                    style = MaterialTheme.typography.bodyMedium,
                )
                OutlinedTextField(
                    value = text,
                    onValueChange = { text = it.take(8) },
                    label = { Text("GB") },
                    singleLine = true,
                    isError = text.isNotBlank() && gb == null,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            TextButton(enabled = gb != null, onClick = {
                gb?.let { onSave(plan.copy(seedBytes = AllowancePlan.gbToBytes(it), seedCycleStart = key)) }
            }) { Text("Save") }
        },
        dismissButton = {
            TextButton(onClick = { onSave(plan.copy(seedBytes = 0L, seedCycleStart = "")) }) { Text("Clear") }
        },
    )
}
