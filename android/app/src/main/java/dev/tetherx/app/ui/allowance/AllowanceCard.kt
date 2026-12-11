package dev.tetherx.app.ui.allowance

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.DataUsage
import androidx.compose.material.icons.rounded.PauseCircle
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import dev.tetherx.app.allowance.AllowanceHub
import dev.tetherx.app.allowance.AllowancePlan
import dev.tetherx.app.allowance.AllowanceStatus
import dev.tetherx.app.allowance.AllowanceText
import dev.tetherx.app.allowance.Calibration
import dev.tetherx.app.ui.theme.TetherXTheme
import java.time.LocalDate
import java.time.ZoneId

/**
 * Activity-tab card: allowance progress, days left, forecast, sources and the carrier
 * calibration entry. Collects only the allowance flows (updated at most every ~30 s), never the
 * 1 s service state, so it skips the stats tick.
 */
@Composable
fun AllowanceCard(
    onSavePlan: (AllowancePlan) -> Unit,
    onResume: (forCycle: Boolean) -> Unit,
    onOpenSettings: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val plan by AllowanceHub.plan.collectAsState()
    val status by AllowanceHub.status.collectAsState()
    val s = status
    if (!plan.isTracking || s == null || !s.tracking) {
        SetupCard(onOpenSettings, modifier)
        return
    }
    var showCalibrate by rememberSaveable { mutableStateOf(false) }

    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = modifier.fillMaxWidth()) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(Icons.Rounded.DataUsage, contentDescription = null, tint = MaterialTheme.colorScheme.primary, modifier = Modifier.size(18.dp))
                Spacer(Modifier.width(6.dp))
                Text("Hotspot allowance", style = MaterialTheme.typography.titleSmall, modifier = Modifier.weight(1f))
                Text(resetLabel(s), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            UsageMeter(s)
            Text(
                forecastText(s),
                style = MaterialTheme.typography.bodyMedium,
            )
            Text(
                sourceLabel(s),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.clearAndSetSemantics { contentDescription = sourceLabel(s) },
            )
            if (s.guestsPaused) PausedPanel(onResume)
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    "Only traffic through TetherX is counted.",
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.weight(1f),
                )
                TextButton(onClick = { showCalibrate = true }) { Text("Carrier says…") }
            }
        }
    }

    if (showCalibrate) {
        CalibrationDialog(
            plan = plan,
            status = s,
            onDismiss = { showCalibrate = false },
            onSave = {
                onSavePlan(it)
                showCalibrate = false
            },
        )
    }
}

@Composable
private fun UsageMeter(s: AllowanceStatus) {
    val level = allowanceLevel(s.percent)
    val barColor: Color = when (level) {
        AllowanceLevel.OK -> MaterialTheme.colorScheme.primary
        AllowanceLevel.WARN -> TetherXTheme.status.warn
        AllowanceLevel.CRITICAL -> MaterialTheme.colorScheme.error
    }
    val used = AllowanceText.gb(s.usedBytes)
    val cap = AllowanceText.gb(s.capBytes)
    val pct = percentLabel(s.percent)
    // Live numbers: one merged, cleared description so TalkBack doesn't re-read every update.
    Column(
        verticalArrangement = Arrangement.spacedBy(8.dp),
        modifier = Modifier.clearAndSetSemantics { contentDescription = "$used of $cap used, $pct" },
    ) {
        Row(verticalAlignment = Alignment.Bottom) {
            Text(used, style = MaterialTheme.typography.headlineSmall, fontWeight = FontWeight.SemiBold)
            Text(
                " of $cap",
                style = MaterialTheme.typography.titleMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.weight(1f).padding(bottom = 2.dp),
            )
            Text(pct, style = MaterialTheme.typography.titleMedium, color = barColor)
        }
        LinearProgressIndicator(
            progress = { progressFraction(s.percent) },
            color = barColor,
            trackColor = MaterialTheme.colorScheme.surfaceVariant,
            strokeCap = StrokeCap.Round,
            gapSize = 0.dp,
            drawStopIndicator = {},
            modifier = Modifier.fillMaxWidth().height(8.dp),
        )
    }
}

private fun forecastText(s: AllowanceStatus): String {
    val reset = runCatching { LocalDate.parse(s.resetDate) }.getOrNull() ?: return ""
    val zone = runCatching { ZoneId.of(s.zoneId) }.getOrDefault(ZoneId.systemDefault())
    return AllowanceText.forecast(s.forecast, reset, zone)
}

@Composable
private fun PausedPanel(onResume: (Boolean) -> Unit) {
    val role = TetherXTheme.status.connecting
    Surface(color = role.container, contentColor = role.onContainer, shape = RoundedCornerShape(12.dp)) {
        Column(Modifier.fillMaxWidth().padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(Icons.Rounded.PauseCircle, contentDescription = null, modifier = Modifier.size(18.dp))
                Spacer(Modifier.width(8.dp))
                Text(
                    "Guest devices are paused. USB sharing to your computer keeps working.",
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                FilledTonalButton(onClick = { onResume(false) }) { Text("Resume 1 hour") }
                OutlinedButton(onClick = { onResume(true) }) { Text("Resume this cycle") }
            }
        }
    }
}

@Composable
private fun SetupCard(onOpenSettings: () -> Unit, modifier: Modifier) {
    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = modifier.fillMaxWidth()) {
        Row(Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Icon(Icons.Rounded.DataUsage, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
            Spacer(Modifier.width(12.dp))
            Column(Modifier.weight(1f)) {
                Text("Hotspot allowance", style = MaterialTheme.typography.titleSmall)
                Text(
                    "Stay within your plan's hotspot data: alerts at 50, 75, 90 and 100%.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Spacer(Modifier.width(8.dp))
            FilledTonalButton(onClick = onOpenSettings) { Text("Set up") }
        }
    }
}

/** "Carrier says X GB": stores carrier / TetherX as the calibration ratio. */
@Composable
private fun CalibrationDialog(
    plan: AllowancePlan,
    status: AllowanceStatus,
    onDismiss: () -> Unit,
    onSave: (AllowancePlan) -> Unit,
) {
    var text by rememberSaveable { mutableStateOf("") }
    val measured = status.measuredBytes + status.seedBytes
    val carrierGb = parseGb(text)
    val carrierBytes = carrierGb?.let { AllowancePlan.gbToBytes(it) } ?: 0L
    val ratio = if (carrierGb != null) Calibration.ratioFor(carrierBytes, measured) else null
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("What does your carrier say?") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    "Enter the hotspot data your carrier's app or account page shows for this cycle. " +
                        "TetherX counted ${AllowanceText.gb(measured)}.",
                    style = MaterialTheme.typography.bodyMedium,
                )
                OutlinedTextField(
                    value = text,
                    onValueChange = { text = it.take(8) },
                    label = { Text("Carrier says (GB)") },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Decimal),
                    modifier = Modifier.fillMaxWidth(),
                )
                val hint = when {
                    text.isBlank() -> "Carrier figures can lag by up to a few days."
                    carrierGb == null -> "Enter a number of GB."
                    ratio == null -> "Use the hotspot a bit more first (at least 256 MB) so the ratio is meaningful."
                    Calibration.wasClamped(carrierBytes, measured) ->
                        String.format("Very different from TetherX's count (other traffic or billing lag); limited to ×%.2f.", ratio)
                    else -> String.format("TetherX will scale its count by ×%.2f.", ratio)
                }
                Text(hint, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
        confirmButton = {
            TextButton(enabled = ratio != null, onClick = { ratio?.let { onSave(plan.copy(calibrationRatio = it)) } }) {
                Text("Save")
            }
        },
        dismissButton = {
            Row {
                if (calibrationLabel(plan.calibrationRatio) != null) {
                    TextButton(onClick = { onSave(plan.copy(calibrationRatio = 1.0)) }) { Text("Reset") }
                }
                TextButton(onClick = onDismiss) { Text("Cancel") }
            }
        },
    )
}
