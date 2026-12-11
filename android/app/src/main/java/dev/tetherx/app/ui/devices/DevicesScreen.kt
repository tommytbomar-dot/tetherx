package dev.tetherx.app.ui.devices

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Block
import androidx.compose.material.icons.rounded.DataUsage
import androidx.compose.material.icons.rounded.DevicesOther
import androidx.compose.material.icons.rounded.Laptop
import androidx.compose.material.icons.rounded.QrCode2
import androidx.compose.material.icons.rounded.Router
import androidx.compose.material.icons.rounded.Smartphone
import androidx.compose.material.icons.rounded.Speed
import androidx.compose.material.icons.rounded.SportsEsports
import androidx.compose.material.icons.rounded.TabletAndroid
import androidx.compose.material.icons.rounded.Tv
import androidx.compose.material.icons.rounded.WifiTethering
import androidx.compose.material.icons.rounded.WifiTetheringOff
import androidx.compose.material3.ElevatedCard
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.runtime.collectAsState
import dev.tetherx.app.allowance.AllowanceHub
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.ui.AddDeviceCard
import dev.tetherx.app.ui.allowance.currentCycleKey
import dev.tetherx.app.ui.JoinQrCard
import dev.tetherx.app.ui.TetherXActions
import dev.tetherx.app.ui.formatBytes
import java.time.ZoneId

/** Material icon for a client kind. */
fun ClientKind.icon(): ImageVector = when (this) {
    ClientKind.TV -> Icons.Rounded.Tv
    ClientKind.CONSOLE -> Icons.Rounded.SportsEsports
    ClientKind.LAPTOP -> Icons.Rounded.Laptop
    ClientKind.PHONE -> Icons.Rounded.Smartphone
    ClientKind.TABLET -> Icons.Rounded.TabletAndroid
    ClientKind.ROUTER -> Icons.Rounded.Router
    ClientKind.OTHER -> Icons.Rounded.DevicesOther
}

/** Devices tab: hotspot summary, add-device sheet, merged device list and per-device detail sheet. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DevicesScreen(state: ServiceState, actions: TetherXActions, modifier: Modifier = Modifier) {
    val nowMs = System.currentTimeMillis()
    val today = todayKey(nowMs, ZoneId.systemDefault())
    val usage = remember(state.usageHistory, state.wifiDirectDevices, today) {
        withLiveUsage(state.usageHistory, state.wifiDirectDevices, today)
    }
    val devices = remember(state.wifiDirectDevices, state.deviceProfiles, usage, today) {
        mergeDevices(state.wifiDirectDevices, state.deviceProfiles, usage, today, System.currentTimeMillis())
    }
    val online = remember(devices) { devices.filter { it.online } }
    val offline = remember(devices) { devices.filterNot { it.online } }

    var showAdd by rememberSaveable { mutableStateOf(false) }
    var selectedAddress by rememberSaveable { mutableStateOf<String?>(null) }

    Scaffold(
        modifier = modifier,
        topBar = { TopAppBar(title = { Text("Devices") }) },
    ) { padding ->
        LazyColumn(
            modifier = Modifier.fillMaxSize().padding(padding),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            item(key = "header", contentType = "header") {
                HotspotHeader(
                    state = state,
                    onlineCount = maxOf(online.size, state.wifiDirectClientCount),
                    onAdd = { showAdd = true },
                )
            }
            if (devices.isEmpty()) {
                item(key = "empty", contentType = "empty") { EmptyDevices(onScan = { showAdd = true }) }
            }
            if (online.isNotEmpty()) {
                item(key = "h-online", contentType = "section") { SectionLabel("Online · ${online.size}") }
                items(online, key = { "d-" + it.address }, contentType = { "device" }) { d ->
                    DeviceListRow(d, nowMs, today, onClick = { selectedAddress = d.address })
                }
            }
            if (offline.isNotEmpty()) {
                item(key = "h-offline", contentType = "section") { SectionLabel("Saved devices") }
                items(offline, key = { "d-" + it.address }, contentType = { "device" }) { d ->
                    DeviceListRow(d, nowMs, today, onClick = { selectedAddress = d.address })
                }
            }
        }
    }

    if (showAdd) {
        ModalBottomSheet(
            onDismissRequest = { showAdd = false },
            sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
        ) {
            AddDeviceSheetContent(state)
        }
    }

    val selected = selectedAddress?.let { a -> devices.firstOrNull { it.address == a } }
    LaunchedEffect(selectedAddress != null && selected == null) {
        // Device vanished (forgotten and offline): drop the selection.
        if (selectedAddress != null && selected == null) selectedAddress = null
    }
    if (selected != null) {
        val series = remember(usage, selected.address, today) {
            val days = lastNDays(today, 7)
            days to deviceDailySeries(usage, selected.address, days)
        }
        // Per-device cycle caps follow the allowance plan's reset day (default: the 1st).
        val plan by AllowanceHub.plan.collectAsState()
        val cycleKey = remember(plan, today) { currentCycleKey(plan, System.currentTimeMillis(), ZoneId.systemDefault()) }
        val cycleBytes = remember(usage, selected.address, cycleKey) { deviceBytesSince(usage, selected.address, cycleKey) }
        val cycleNote = "Cycle started $cycleKey and resets on day ${plan.anchorDay} " +
            "(Settings > Hotspot allowance). Counted per device by TetherX."
        ModalBottomSheet(
            onDismissRequest = { selectedAddress = null },
            sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
        ) {
            DeviceDetailSheet(
                device = selected,
                days = series.first,
                dailyBytes = series.second,
                nowMs = nowMs,
                today = today,
                cycleBytes = cycleBytes,
                cycleNote = cycleNote,
                onSave = actions::setDeviceProfile,
                onForget = {
                    actions.forgetDevice(selected.address)
                    selectedAddress = null
                },
            )
        }
    }
}

@Composable
private fun HotspotHeader(state: ServiceState, onlineCount: Int, onAdd: () -> Unit) {
    val on = state.wifiDirectActive && !state.hotspotPaused
    val title = when {
        state.wifiDirectActive && state.hotspotPaused -> "Sharing paused"
        state.wifiDirectActive -> "Sharing on"
        else -> "Sharing off"
    }
    val subtitle = when {
        state.wifiDirectActive -> buildString {
            if (state.wifiDirectSsid.isNotBlank()) append(state.wifiDirectSsid).append(" · ")
            append("$onlineCount online")
        }
        else -> "Turn on \"Share without hotspot\" on Home to let devices join."
    }
    ElevatedCard(shape = RoundedCornerShape(20.dp), modifier = Modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier.padding(16.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Surface(
                shape = CircleShape,
                color = if (on) MaterialTheme.colorScheme.primaryContainer else MaterialTheme.colorScheme.surfaceVariant,
                modifier = Modifier.size(44.dp),
            ) {
                Box(contentAlignment = Alignment.Center) {
                    Icon(
                        if (on) Icons.Rounded.WifiTethering else Icons.Rounded.WifiTetheringOff,
                        contentDescription = null,
                        tint = if (on) MaterialTheme.colorScheme.onPrimaryContainer else MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            Column(Modifier.weight(1f)) {
                Text(title, style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
                Text(
                    subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            FilledTonalButton(onClick = onAdd, contentPadding = PaddingValues(horizontal = 14.dp)) {
                Icon(Icons.Rounded.Add, contentDescription = null, modifier = Modifier.size(18.dp))
                Spacer(Modifier.size(6.dp))
                Text("Add device")
            }
        }
    }
}

@Composable
private fun SectionLabel(text: String) {
    Text(
        text,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.primary,
        modifier = Modifier.padding(start = 4.dp, top = 8.dp, bottom = 2.dp),
    )
}

@Composable
internal fun DeviceAvatar(kind: ClientKind, online: Boolean, size: Int = 40) {
    Box {
        Surface(
            shape = CircleShape,
            color = MaterialTheme.colorScheme.secondaryContainer,
            modifier = Modifier.size(size.dp),
        ) {
            Box(contentAlignment = Alignment.Center) {
                Icon(
                    kind.icon(),
                    contentDescription = kind.label,
                    tint = MaterialTheme.colorScheme.onSecondaryContainer,
                    modifier = Modifier.size((size * 0.55f).dp),
                )
            }
        }
        Box(
            Modifier
                .align(Alignment.BottomEnd)
                .size(12.dp)
                .border(2.dp, MaterialTheme.colorScheme.surface, CircleShape)
                .background(
                    if (online) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outline,
                    CircleShape,
                ),
        )
    }
}

@Composable
private fun DeviceListRow(d: DeviceItem, nowMs: Long, today: String, onClick: () -> Unit) {
    val supporting = buildString {
        if (d.displayName != d.address) append(d.address).append(" · ")
        if (d.online) {
            append(if (d.activeConnections == 1) "1 connection" else "${d.activeConnections} connections")
        } else {
            append(lastSeenLabel(d, nowMs, today))
        }
    }
    ElevatedCard(shape = RoundedCornerShape(16.dp), modifier = Modifier.fillMaxWidth()) {
        ListItem(
            modifier = Modifier
                .clickable(onClick = onClick)
                .alpha(if (d.online) 1f else 0.6f),
            colors = ListItemDefaults.colors(containerColor = Color.Transparent),
            leadingContent = { DeviceAvatar(d.kind, d.online) },
            headlineContent = {
                Text(d.displayName, maxLines = 1, overflow = TextOverflow.Ellipsis, fontWeight = FontWeight.Medium)
            },
            supportingContent = {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(supporting, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    val p = d.profile
                    if (p.blocked || p.speedLimitKbps > 0 || p.dailyCapMb > 0) {
                        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                            if (p.blocked) InfoBadge(Icons.Rounded.Block, "Blocked", error = true)
                            if (p.speedLimitKbps > 0) InfoBadge(Icons.Rounded.Speed, speedLimitLabel(p.speedLimitKbps))
                            if (p.dailyCapMb > 0) InfoBadge(Icons.Rounded.DataUsage, dailyCapLabel(p.dailyCapMb) + "/day")
                        }
                    }
                }
            },
            trailingContent = {
                Column(horizontalAlignment = Alignment.End) {
                    Text(formatBytes(d.todayTotal), style = MaterialTheme.typography.labelLarge)
                    Text("today", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            },
        )
    }
}

@Composable
private fun InfoBadge(icon: ImageVector, text: String, error: Boolean = false) {
    val bg = if (error) MaterialTheme.colorScheme.errorContainer else MaterialTheme.colorScheme.surfaceVariant
    val fg = if (error) MaterialTheme.colorScheme.onErrorContainer else MaterialTheme.colorScheme.onSurfaceVariant
    Row(
        modifier = Modifier.background(bg, RoundedCornerShape(6.dp)).padding(horizontal = 6.dp, vertical = 2.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(3.dp),
    ) {
        Icon(icon, contentDescription = null, tint = fg, modifier = Modifier.size(12.dp))
        Text(text, style = MaterialTheme.typography.labelSmall, color = fg)
    }
}

@Composable
private fun EmptyDevices(onScan: () -> Unit) {
    Column(
        modifier = Modifier.fillMaxWidth().padding(vertical = 32.dp, horizontal = 24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Box(contentAlignment = Alignment.Center) {
            Surface(shape = CircleShape, color = MaterialTheme.colorScheme.primaryContainer, modifier = Modifier.size(120.dp)) {}
            Row(horizontalArrangement = Arrangement.spacedBy((-6).dp), verticalAlignment = Alignment.Bottom) {
                Icon(Icons.Rounded.Tv, null, tint = MaterialTheme.colorScheme.onPrimaryContainer, modifier = Modifier.size(40.dp))
                Icon(Icons.Rounded.Laptop, null, tint = MaterialTheme.colorScheme.primary, modifier = Modifier.size(32.dp))
                Icon(Icons.Rounded.SportsEsports, null, tint = MaterialTheme.colorScheme.onPrimaryContainer, modifier = Modifier.size(28.dp))
            }
        }
        Text("No devices yet", style = MaterialTheme.typography.titleLarge)
        Text(
            "Turn on sharing, then join from your TV, console or laptop.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
        FilledTonalButton(onClick = onScan) {
            Icon(Icons.Rounded.QrCode2, contentDescription = null, modifier = Modifier.size(18.dp))
            Spacer(Modifier.size(8.dp))
            Text("Scan to join")
        }
    }
}

@Composable
private fun AddDeviceSheetContent(state: ServiceState) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .verticalScroll(rememberScrollState())
            .padding(horizontal = 16.dp)
            .padding(bottom = 24.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text("Add a device", style = MaterialTheme.typography.titleLarge)
        if (state.wifiDirectSsid.isBlank()) {
            Text(
                "Turn on sharing first; the QR code appears once the network is up.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        } else {
            JoinQrCard(state)
        }
        AddDeviceCard(state)
        Spacer(Modifier.height(8.dp))
    }
}
