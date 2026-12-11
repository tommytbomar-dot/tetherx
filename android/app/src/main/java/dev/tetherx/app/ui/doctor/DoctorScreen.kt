package dev.tetherx.app.ui.doctor

import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.BugReport
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.Error
import androidx.compose.material.icons.rounded.Healing
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.RemoveCircle
import androidx.compose.material.icons.rounded.Schedule
import androidx.compose.material.icons.rounded.Share
import androidx.compose.material.icons.rounded.Warning
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.tetherx.app.diag.CheckStatus
import dev.tetherx.app.diag.ClientRow
import dev.tetherx.app.diag.DiagLog
import dev.tetherx.app.diag.DiagnosticsHub
import dev.tetherx.app.diag.DoctorChecks
import dev.tetherx.app.diag.DoctorReport
import dev.tetherx.app.diag.DoctorRow
import dev.tetherx.app.diag.ExitRecord
import dev.tetherx.app.diag.FixAction
import dev.tetherx.app.diag.ReportShare
import dev.tetherx.app.diag.SelfHealSupervisor
import dev.tetherx.app.service.TetherXService
import dev.tetherx.app.ui.TetherXActions
import dev.tetherx.app.ui.components.SectionHeader
import dev.tetherx.app.ui.components.Space
import dev.tetherx.app.ui.components.TxCard
import dev.tetherx.app.ui.formatBytes
import dev.tetherx.app.ui.theme.TetherXTheme
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.util.Calendar
import java.util.Locale

/**
 * Doctor: the seven checks as a traffic-light list in dependency order (first red row = root
 * cause), freeze/crash cards, auto-repair status and "Share report". Collects only the Doctor
 * report and exit records, never the 1 s service state, so live ticks don't recompose it.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DoctorScreen(actions: TetherXActions, onBack: () -> Unit, modifier: Modifier = Modifier) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val report by DiagnosticsHub.doctor.report.collectAsState()
    val exits by DiagnosticsHub.exitRecords.collectAsState()
    val snackbar = remember { SnackbarHostState() }
    var preview by remember { mutableStateOf<String?>(null) }
    var building by remember { mutableStateOf(false) }
    var viewing by remember { mutableStateOf<ExitRecord?>(null) }

    LaunchedEffect(Unit) { DiagnosticsHub.doctor.runIfStale(System.currentTimeMillis(), maxAgeMs = 30_000L) }

    val openShare: (ExitRecord?) -> Unit = { focus ->
        if (!building) {
            building = true
            scope.launch {
                preview = withContext(DiagnosticsHub.ioDispatcher) {
                    runCatching { ReportShare.buildReport(context, focus) }.getOrNull()
                }
                building = false
                if (preview == null) snackbar.showSnackbar("Couldn't build the report")
            }
        }
    }

    val onFix: (FixAction) -> Unit = { fix ->
        when (fix) {
            // Only ever starts: toggleService() would stop a running service.
            FixAction.START_SHARING -> if (!TetherXService.stateFlow.value.running) actions.toggleService()
            FixAction.TURN_ON_HOTSPOT -> actions.toggleWifiDirectHotspot(true)
            FixAction.RESUME_HOTSPOT -> actions.pauseHotspot(false)
            FixAction.BATTERY_EXEMPTION -> actions.requestBatteryExemption()
            FixAction.OPEN_DEVELOPER_OPTIONS -> actions.openDeveloperOptions()
            FixAction.SHARE_REPORT -> openShare(null)
            FixAction.RESTART_PROXY, FixAction.RECREATE_GROUP -> {
                val action = if (fix == FixAction.RESTART_PROXY) {
                    SelfHealSupervisor.Action.RESTART_PROXY
                } else {
                    SelfHealSupervisor.Action.RECREATE_GROUP
                }
                DiagnosticsHub.manualRepair(action) { ok ->
                    scope.launch {
                        snackbar.showSnackbar(if (ok) "${fix.label}: done" else "Couldn't do that now (hotspot off or a repair is running)")
                    }
                }
            }
            else -> openSystemSettings(context, fix)
        }
        if (fix in RERUN_AFTER) {
            scope.launch {
                delay(4_000L)
                DiagnosticsHub.doctor.run()
            }
        }
    }

    Scaffold(
        modifier = modifier,
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            TopAppBar(
                title = { Text("Doctor") },
                navigationIcon = {
                    IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, contentDescription = "Back") }
                },
                actions = {
                    IconButton(onClick = { DiagnosticsHub.doctor.run() }, enabled = report?.running != true) {
                        Icon(Icons.Rounded.Refresh, contentDescription = "Run again")
                    }
                },
            )
        },
    ) { inner ->
        val r = report
        val root = r?.rootCause
        val unacked = exits.filter { !it.acknowledged && it.kind != null }
        LazyColumn(
            modifier = Modifier.fillMaxSize().padding(inner),
            contentPadding = PaddingValues(horizontal = Space.screen, vertical = Space.sm),
            verticalArrangement = Arrangement.spacedBy(Space.sm),
        ) {
            unacked.firstOrNull()?.let { latest ->
                item(key = "exit-${latest.key}") {
                    ExitCard(
                        record = latest,
                        more = unacked.size - 1,
                        onView = { viewing = latest },
                        onShare = { openShare(latest) },
                        onDismiss = { DiagnosticsHub.acknowledgeExit(null) },
                    )
                }
            }
            item(key = "summary") { SummaryCard(r, onFix) }
            if (r != null) {
                item(key = "h-checks") { SectionHeader("Checks, in order") }
                items(r.rows, key = { it.id.name }) { row ->
                    CheckRowCard(row = row, isRoot = row.id == root?.id, onFix = onFix)
                }
                item(key = "health") { HealthCard(r) }
            }
            item(key = "actions") {
                Row(Modifier.fillMaxWidth().padding(top = Space.sm), horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                    OutlinedButton(
                        onClick = { DiagnosticsHub.doctor.run() },
                        enabled = r?.running != true,
                        modifier = Modifier.weight(1f),
                    ) {
                        Icon(Icons.Rounded.Refresh, null, Modifier.size(18.dp))
                        Spacer(Modifier.width(Space.sm))
                        Text("Run again")
                    }
                    Button(onClick = { openShare(null) }, enabled = !building, modifier = Modifier.weight(1f)) {
                        Icon(Icons.Rounded.Share, null, Modifier.size(18.dp))
                        Spacer(Modifier.width(Space.sm))
                        Text("Share report")
                    }
                }
            }
            item(key = "bottom") { Spacer(Modifier.height(Space.xl)) }
        }
    }

    preview?.let { text ->
        ReportPreviewDialog(
            text = text,
            onDismiss = { preview = null },
            onShare = {
                preview = null
                scope.launch {
                    val intent = withContext(DiagnosticsHub.ioDispatcher) {
                        runCatching { ReportShare.prepareShareIntent(context, text) }.getOrNull()
                    }
                    val started = intent != null && runCatching { context.startActivity(intent) }.isSuccess
                    if (!started) snackbar.showSnackbar("No app available to share the report")
                }
            },
        )
    }
    viewing?.let { rec ->
        ExitDetailDialog(
            record = rec,
            onDismiss = { viewing = null },
            onShare = {
                viewing = null
                openShare(rec)
            },
        )
    }
}

private val RERUN_AFTER = setOf(
    FixAction.START_SHARING,
    FixAction.TURN_ON_HOTSPOT,
    FixAction.RESUME_HOTSPOT,
    FixAction.RESTART_PROXY,
    FixAction.RECREATE_GROUP,
)

@Composable
private fun statusColor(status: CheckStatus): Color = when (status) {
    CheckStatus.OK -> TetherXTheme.status.good
    CheckStatus.WARN -> TetherXTheme.status.warn
    CheckStatus.FAIL -> MaterialTheme.colorScheme.error
    else -> MaterialTheme.colorScheme.outline
}

private fun statusIcon(status: CheckStatus): ImageVector = when (status) {
    CheckStatus.OK -> Icons.Rounded.CheckCircle
    CheckStatus.WARN -> Icons.Rounded.Warning
    CheckStatus.FAIL -> Icons.Rounded.Error
    CheckStatus.SKIPPED -> Icons.Rounded.RemoveCircle
    else -> Icons.Rounded.Schedule
}

private fun statusWord(status: CheckStatus): String = when (status) {
    CheckStatus.OK -> "OK"
    CheckStatus.WARN -> "Warning"
    CheckStatus.FAIL -> "Problem"
    CheckStatus.SKIPPED -> "Skipped"
    CheckStatus.RUNNING -> "Checking"
    CheckStatus.PENDING -> "Waiting"
}

@Composable
private fun StatusMark(status: CheckStatus) {
    Box(Modifier.size(24.dp), contentAlignment = Alignment.Center) {
        if (status == CheckStatus.RUNNING) {
            CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp)
        } else {
            Icon(statusIcon(status), contentDescription = null, tint = statusColor(status), modifier = Modifier.size(24.dp))
        }
    }
}

@Composable
private fun SummaryCard(report: DoctorReport?, onFix: (FixAction) -> Unit) {
    val (status, headline) = report?.headline() ?: (CheckStatus.RUNNING to "Starting checks…")
    val root = report?.rootCause
    val container = when (status) {
        CheckStatus.FAIL -> TetherXTheme.status.error.container
        CheckStatus.WARN -> TetherXTheme.status.connecting.container
        CheckStatus.OK -> TetherXTheme.status.connected.container
        else -> MaterialTheme.colorScheme.surfaceContainerHigh
    }
    val onContainer = when (status) {
        CheckStatus.FAIL -> TetherXTheme.status.error.onContainer
        CheckStatus.WARN -> TetherXTheme.status.connecting.onContainer
        CheckStatus.OK -> TetherXTheme.status.connected.onContainer
        else -> MaterialTheme.colorScheme.onSurface
    }
    Surface(color = container, contentColor = onContainer, shape = MaterialTheme.shapes.large, modifier = Modifier.fillMaxWidth()) {
        Column(Modifier.padding(Space.lg), verticalArrangement = Arrangement.spacedBy(Space.xs)) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                // One stable announcement instead of re-reading every row as results land.
                modifier = Modifier.clearAndSetSemantics {
                    heading()
                    contentDescription = headline + (root?.let { ". ${it.cause} ${it.nextStep}" } ?: "")
                },
            ) {
                StatusMark(status)
                Spacer(Modifier.width(Space.md))
                Column(Modifier.weight(1f)) {
                    Text(headline, style = MaterialTheme.typography.titleMedium)
                    root?.let {
                        Text(it.cause, style = MaterialTheme.typography.bodyMedium)
                        if (it.nextStep.isNotBlank()) {
                            Text("Next: ${it.nextStep}", style = MaterialTheme.typography.bodySmall)
                        }
                    }
                    if (report == null || (report.running && root == null)) {
                        Text("Phone data, service, link, internet, DNS, IPv4/IPv6, devices", style = MaterialTheme.typography.bodySmall)
                    }
                }
            }
            root?.fix?.let { fix ->
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                    FilledTonalButton(onClick = { onFix(fix) }) { Text(fix.label) }
                }
            }
        }
    }
}

@Composable
private fun CheckRowCard(row: DoctorRow, isRoot: Boolean, onFix: (FixAction) -> Unit) {
    TxCard(
        containerColor = if (isRoot) TetherXTheme.status.error.container.copy(alpha = 0.55f) else MaterialTheme.colorScheme.surfaceContainerLow,
        contentPadding = PaddingValues(Space.md),
    ) {
        Row(
            verticalAlignment = Alignment.Top,
            modifier = Modifier.clearAndSetSemantics {
                contentDescription = buildString {
                    append(row.id.ordinal + 1).append(". ").append(row.id.title).append(": ").append(statusWord(row.status)).append(". ")
                    append(row.cause)
                    if (row.nextStep.isNotBlank()) append(" Next: ").append(row.nextStep)
                    if (isRoot) append(" This is the root cause.")
                }
            },
        ) {
            StatusMark(row.status)
            Spacer(Modifier.width(Space.md))
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text("${row.id.ordinal + 1}. ${row.id.title}", style = MaterialTheme.typography.titleSmall)
                Text(row.cause, style = MaterialTheme.typography.bodyMedium)
                if (row.nextStep.isNotBlank() && row.status != CheckStatus.OK) {
                    Text(
                        "Next: ${row.nextStep}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                if (row.detail.isNotBlank()) {
                    Text(
                        row.detail,
                        style = MaterialTheme.typography.labelSmall,
                        fontFamily = FontFamily.Monospace,
                        color = MaterialTheme.colorScheme.outline,
                    )
                }
            }
        }
        row.fix?.let { fix ->
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                FilledTonalButton(onClick = { onFix(fix) }) { Text(fix.label) }
            }
        }
        if (row.clients.isNotEmpty()) {
            Spacer(Modifier.height(Space.sm))
            ClientTable(row.clients)
        }
    }
}

@Composable
private fun ClientTable(clients: List<ClientRow>) {
    Column(Modifier.fillMaxWidth().horizontalScroll(rememberScrollState())) {
        clients.forEachIndexed { i, c ->
            if (i > 0) HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant.copy(alpha = 0.6f))
            val label = c.name.ifBlank { c.address }
            Row(
                Modifier.padding(vertical = Space.xs).clearAndSetSemantics {
                    contentDescription = "$label: ${c.note}, ${c.activeConnections} connections, " +
                        "${formatBytes(c.rxBytes)} down, ${formatBytes(c.txBytes)} up"
                },
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Icon(statusIcon(c.status), null, tint = statusColor(c.status), modifier = Modifier.size(16.dp))
                Spacer(Modifier.width(Space.sm))
                Column(Modifier.width(150.dp)) {
                    Text(label, style = MaterialTheme.typography.bodyMedium, maxLines = 1)
                    if (c.name.isNotBlank()) {
                        Text(c.address, style = MaterialTheme.typography.labelSmall, fontFamily = FontFamily.Monospace, color = MaterialTheme.colorScheme.outline)
                    }
                }
                Text(c.note, style = MaterialTheme.typography.bodySmall, modifier = Modifier.width(110.dp))
                Text(
                    "${c.activeConnections} conn · ↓${formatBytes(c.rxBytes)} ↑${formatBytes(c.txBytes)}",
                    style = MaterialTheme.typography.bodySmall.copy(fontFeatureSettings = "tnum"),
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun HealthCard(report: DoctorReport) {
    val ctx = report.context
    TxCard(contentPadding = PaddingValues(Space.md)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(Icons.Rounded.Healing, null, tint = MaterialTheme.colorScheme.primary)
            Spacer(Modifier.width(Space.md))
            Text("Auto-repair and app health", style = MaterialTheme.typography.titleSmall)
        }
        Spacer(Modifier.height(Space.xs))
        val heal = ctx.selfHeal
        Text(
            when {
                heal == null -> "Auto-repair runs while TetherX is sharing."
                !heal.watching -> "Auto-repair watches the Wi-Fi Direct hotspot while it's on. It never restarts USB sharing."
                else -> DoctorChecks.selfHealLine(heal)
            },
            style = MaterialTheme.typography.bodySmall,
        )
        val t = ctx.threads
        if (t.sampledAtMs > 0L) {
            Text(
                "Threads: ${DoctorChecks.fmtInt(t.current)} (budget ${DoctorChecks.fmtInt(t.threshold)}, peak ${DoctorChecks.fmtInt(t.peak)})" +
                    if (t.overCount > 0) " · over budget ${t.overCount}×" else "",
                style = MaterialTheme.typography.bodySmall,
                color = if (t.over) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        ctx.lastStall?.let { s ->
            Text(
                "Last freeze of the screen: ${DoctorChecks.fmtSeconds(s.durationMs)} at ${DoctorChecks.fmtClock(s.atMs)}",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

@Composable
private fun ExitCard(record: ExitRecord, more: Int, onView: () -> Unit, onShare: () -> Unit, onDismiss: () -> Unit) {
    val title = "TetherX ${record.kind?.verb ?: "stopped"} at ${whenText(record.timestampMs)}"
    Surface(
        color = MaterialTheme.colorScheme.errorContainer,
        contentColor = MaterialTheme.colorScheme.onErrorContainer,
        shape = MaterialTheme.shapes.large,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Space.lg)) {
            Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.semantics(mergeDescendants = true) {}) {
                Icon(Icons.Rounded.BugReport, null)
                Spacer(Modifier.width(Space.md))
                Column(Modifier.weight(1f)) {
                    Text(title, style = MaterialTheme.typography.titleSmall)
                    Text(
                        record.reasonLabel + if (more > 0) " · ${more} earlier" else "",
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
            }
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                TextButton(onClick = onDismiss) { Text("Dismiss") }
                TextButton(onClick = onView) { Text("View") }
                TextButton(onClick = onShare) { Text("Share details") }
            }
        }
    }
}

@Composable
private fun ExitDetailDialog(record: ExitRecord, onDismiss: () -> Unit, onShare: () -> Unit) {
    val trace by produceState<String?>(null, record.key) {
        value = withContext(DiagnosticsHub.ioDispatcher) {
            DiagnosticsHub.readTrace(record, 8_000)?.let { DiagLog.redactor.redact(it) }
        }
    }
    AlertDialog(
        onDismissRequest = onDismiss,
        icon = { Icon(Icons.Rounded.BugReport, null) },
        title = { Text("TetherX ${record.kind?.verb ?: "stopped"} at ${whenText(record.timestampMs)}") },
        text = {
            Column(Modifier.heightIn(max = 420.dp).verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(Space.xs)) {
                Text("Reason: ${record.reasonLabel}", style = MaterialTheme.typography.bodyMedium)
                if (record.description.isNotBlank()) Text(DiagLog.redactor.redact(record.description), style = MaterialTheme.typography.bodySmall)
                Text("Memory: ${record.pssKb / 1024} MB PSS, ${record.rssKb / 1024} MB RSS", style = MaterialTheme.typography.bodySmall)
                if (record.stateSummary.isNotBlank()) {
                    Text("Just before: ${record.stateSummary}", style = MaterialTheme.typography.bodySmall, fontFamily = FontFamily.Monospace)
                }
                Text(
                    when {
                        record.traceFile == null -> "No thread dump was saved for this event."
                        trace == null -> "Loading thread dump…"
                        else -> "Thread dump (start):"
                    },
                    style = MaterialTheme.typography.labelLarge,
                )
                trace?.let {
                    Text(it, style = MaterialTheme.typography.bodySmall.copy(fontSize = 10.sp), fontFamily = FontFamily.Monospace)
                }
            }
        },
        confirmButton = { TextButton(onClick = onShare) { Text("Share details") } },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Close") } },
    )
}

@Composable
private fun ReportPreviewDialog(text: String, onDismiss: () -> Unit, onShare: () -> Unit) {
    AlertDialog(
        onDismissRequest = onDismiss,
        icon = { Icon(Icons.Rounded.Share, null) },
        title = { Text("Share diagnostics report") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(Space.sm)) {
                Text(
                    "Check what you're sending. IP and MAC addresses are replaced by codes; web addresses, " +
                        "your Wi-Fi name and password and device names are left out. Nothing is sent until you pick an app.",
                    style = MaterialTheme.typography.bodySmall,
                )
                Surface(color = MaterialTheme.colorScheme.surfaceContainerHigh, shape = MaterialTheme.shapes.medium) {
                    Text(
                        text.take(PREVIEW_CHARS) + if (text.length > PREVIEW_CHARS) "\n… (${text.length / 1024} KB in total)" else "",
                        style = MaterialTheme.typography.bodySmall.copy(fontSize = 10.sp),
                        fontFamily = FontFamily.Monospace,
                        modifier = Modifier.heightIn(max = 360.dp).verticalScroll(rememberScrollState()).padding(Space.sm),
                    )
                }
            }
        },
        confirmButton = { TextButton(onClick = onShare) { Text("Share") } },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

private const val PREVIEW_CHARS = 12_000

private fun whenText(epochMs: Long): String {
    val now = Calendar.getInstance()
    val then = Calendar.getInstance().apply { timeInMillis = epochMs }
    val clock = DoctorChecks.fmtClock(epochMs)
    val sameDay = now.get(Calendar.YEAR) == then.get(Calendar.YEAR) && now.get(Calendar.DAY_OF_YEAR) == then.get(Calendar.DAY_OF_YEAR)
    if (sameDay) return clock
    val month = then.getDisplayName(Calendar.MONTH, Calendar.SHORT, Locale.getDefault()) ?: ""
    return "$clock on $month ${then.get(Calendar.DAY_OF_MONTH)}"
}

/** Opens the system screen for fixes the app can't do itself, with fallbacks for OEM builds. */
private fun openSystemSettings(context: Context, fix: FixAction) {
    val pkg = Uri.parse("package:${context.packageName}")
    val candidates = when (fix) {
        FixAction.OPEN_INTERNET_SETTINGS -> listOfNotNull(
            if (Build.VERSION.SDK_INT >= 29) Intent(Settings.Panel.ACTION_INTERNET_CONNECTIVITY) else null,
            Intent(Settings.ACTION_DATA_ROAMING_SETTINGS),
            Intent(Settings.ACTION_WIRELESS_SETTINGS),
        )
        FixAction.ALLOW_BACKGROUND_DATA -> listOf(
            Intent(Settings.ACTION_IGNORE_BACKGROUND_DATA_RESTRICTIONS_SETTINGS, pkg),
            Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, pkg),
        )
        FixAction.OPEN_SIGN_IN -> listOf(
            Intent(Intent.ACTION_VIEW, Uri.parse("http://connectivitycheck.gstatic.com/generate_204")),
            Intent(Settings.ACTION_WIFI_SETTINGS),
        )
        FixAction.OPEN_NETWORK_SETTINGS -> listOf(Intent(Settings.ACTION_WIRELESS_SETTINGS), Intent(Settings.ACTION_SETTINGS))
        else -> emptyList()
    }
    for (intent in candidates) {
        val ok = runCatching { context.startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }.isSuccess
        if (ok) return
    }
}
