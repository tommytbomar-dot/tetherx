package dev.tetherx.app.ui.activity

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.ArrowDownward
import androidx.compose.material.icons.rounded.ArrowUpward
import androidx.compose.material.icons.rounded.Insights
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.TetherXActions
import dev.tetherx.app.ui.allowance.AllowanceCard
import dev.tetherx.app.ui.devices.UsageBarChart
import dev.tetherx.app.ui.devices.barFractions
import dev.tetherx.app.ui.devices.lastNDays
import dev.tetherx.app.ui.devices.shortDayLabel
import dev.tetherx.app.ui.devices.todayKey
import dev.tetherx.app.ui.devices.withLiveUsage
import dev.tetherx.app.ui.formatBytes
import java.time.ZoneId

/** Activity tab: hotspot allowance, then data used per day and per device over a chosen period. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ActivityScreen(
    state: ServiceState,
    actions: TetherXActions,
    onOpenSettings: () -> Unit,
    modifier: Modifier = Modifier,
) {
    var period by rememberSaveable { mutableStateOf(ActivityPeriod.WEEK) }
    var selectedBar by rememberSaveable(period) { mutableIntStateOf(-1) }

    val today = todayKey(System.currentTimeMillis(), ZoneId.systemDefault())
    val usage = remember(state.usageHistory, state.wifiDirectDevices, today) {
        withLiveUsage(state.usageHistory, state.wifiDirectDevices, today)
    }
    val days = remember(today, period) { lastNDays(today, period.days) }
    val totals = remember(usage, days) { dailyTotals(usage, days) }
    val fractions = remember(totals) { barFractions(totals.map { it.total }) }
    val sumRx = remember(totals) { totals.sumOf { it.rxBytes } }
    val sumTx = remember(totals) { totals.sumOf { it.txBytes } }
    val breakdown = remember(usage, days, state.deviceProfiles) { deviceBreakdown(usage, days, state.deviceProfiles) }

    Scaffold(modifier = modifier, topBar = { TopAppBar(title = { Text("Activity") }) }) { padding ->
        LazyColumn(
            modifier = Modifier.fillMaxSize().padding(padding),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            item(key = "allowance") {
                AllowanceCard(
                    onSavePlan = actions::saveAllowancePlan,
                    onResume = actions::resumeAllowance,
                    onOpenSettings = onOpenSettings,
                )
            }
            item(key = "period") {
                SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                    ActivityPeriod.entries.forEachIndexed { i, p ->
                        SegmentedButton(
                            selected = p == period,
                            onClick = { period = p },
                            shape = SegmentedButtonDefaults.itemShape(i, ActivityPeriod.entries.size),
                            label = { Text(p.label) },
                        )
                    }
                }
            }
            item(key = "totals") {
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    TotalTile("Downloaded", sumRx, Icons.Rounded.ArrowDownward, Modifier.weight(1f))
                    TotalTile("Uploaded", sumTx, Icons.Rounded.ArrowUpward, Modifier.weight(1f))
                }
            }
            item(key = "chart") {
                ChartCard(
                    totals = totals,
                    fractions = fractions,
                    selected = selectedBar,
                    onSelect = { selectedBar = if (selectedBar == it) -1 else it },
                )
            }
            item(key = "by-device-label") {
                Text(
                    "By device",
                    style = MaterialTheme.typography.titleSmall,
                    color = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.padding(start = 4.dp, top = 4.dp),
                )
            }
            if (breakdown.isEmpty()) {
                item(key = "empty") {
                    Text(
                        "No device used data in this period.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(start = 4.dp),
                    )
                }
            } else {
                items(breakdown, key = { it.address }) { DeviceUsageRow(it) }
            }
        }
    }
}

@Composable
private fun TotalTile(label: String, bytes: Long, icon: ImageVector, modifier: Modifier = Modifier) {
    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = modifier) {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                Icon(icon, contentDescription = null, tint = MaterialTheme.colorScheme.primary, modifier = Modifier.size(16.dp))
                Text(label, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Text(formatBytes(bytes), style = MaterialTheme.typography.headlineSmall, fontWeight = FontWeight.SemiBold)
        }
    }
}

@Composable
private fun ChartCard(totals: List<DayTotal>, fractions: List<Float>, selected: Int, onSelect: (Int) -> Unit) {
    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = Modifier.fillMaxWidth()) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            val sel = totals.getOrNull(selected)
            if (sel != null) {
                Text(sel.day, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(
                    "↓ ${formatBytes(sel.rxBytes)}   ↑ ${formatBytes(sel.txBytes)}",
                    style = MaterialTheme.typography.titleMedium,
                )
            } else {
                Text("Daily total", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(
                    if (totals.size > 1) "Tap a bar for details" else formatBytes(totals.firstOrNull()?.total ?: 0L),
                    style = MaterialTheme.typography.titleMedium,
                )
            }
            if (totals.all { it.total == 0L }) {
                Column(
                    Modifier.fillMaxWidth().height(140.dp),
                    verticalArrangement = Arrangement.Center,
                    horizontalAlignment = Alignment.CenterHorizontally,
                ) {
                    Icon(Icons.Rounded.Insights, contentDescription = null, tint = MaterialTheme.colorScheme.outline, modifier = Modifier.size(40.dp))
                    Text(
                        "No data yet. Usage shows up here once devices connect.",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        textAlign = TextAlign.Center,
                    )
                }
            } else {
                UsageBarChart(
                    fractions = fractions,
                    barColor = MaterialTheme.colorScheme.primary,
                    trackColor = MaterialTheme.colorScheme.surfaceVariant,
                    selectedIndex = selected,
                    selectedColor = MaterialTheme.colorScheme.tertiary,
                    description = "Data used per day",
                    onSelect = onSelect,
                    modifier = Modifier.fillMaxWidth().height(140.dp),
                )
                AxisLabels(totals)
            }
        }
    }
}

@Composable
private fun AxisLabels(totals: List<DayTotal>) {
    if (totals.isEmpty()) return
    val first = totals.first().day
    val last = totals.last().day
    Row(Modifier.fillMaxWidth()) {
        val style = MaterialTheme.typography.labelSmall
        val color = MaterialTheme.colorScheme.onSurfaceVariant
        if (totals.size <= 7) {
            totals.forEach {
                Text(shortDayLabel(it.day), style = style, color = color, textAlign = TextAlign.Center, modifier = Modifier.weight(1f))
            }
        } else {
            Text(first, style = style, color = color, modifier = Modifier.weight(1f))
            Text(last, style = style, color = color, textAlign = TextAlign.End, modifier = Modifier.weight(1f))
        }
    }
}

@Composable
private fun DeviceUsageRow(d: DeviceUsage) {
    Column(Modifier.fillMaxWidth().padding(horizontal = 4.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f)) {
                Text(d.name, style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
                Text(
                    "↓ ${formatBytes(d.rxBytes)}  ↑ ${formatBytes(d.txBytes)}",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Text(formatBytes(d.total), style = MaterialTheme.typography.labelLarge)
        }
        LinearProgressIndicator(
            progress = { d.share },
            modifier = Modifier.fillMaxWidth().height(6.dp),
            trackColor = MaterialTheme.colorScheme.surfaceVariant,
            strokeCap = StrokeCap.Round,
            gapSize = 0.dp,
            drawStopIndicator = {},
        )
    }
}
