package dev.tetherx.app.ui.home

import android.os.Build
import android.view.HapticFeedbackConstants
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateDpAsState
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.keyframes
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsPressedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.ArrowDownward
import androidx.compose.material.icons.rounded.ArrowUpward
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.PowerSettingsNew
import androidx.compose.material.icons.rounded.Shield
import androidx.compose.material.icons.rounded.SignalCellularAlt
import androidx.compose.material.icons.rounded.Speed
import androidx.compose.material.icons.rounded.Sync
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.rotate
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.util.lerp
import dev.tetherx.app.ui.components.Pill
import dev.tetherx.app.ui.components.Space
import dev.tetherx.app.ui.formatRttMs
import dev.tetherx.app.ui.theme.Motion
import dev.tetherx.app.ui.theme.StatusRole
import dev.tetherx.app.ui.theme.TetherXTheme
import kotlinx.coroutines.delay

/** Everything the hero needs. Equal slices skip recomposition. */
@Immutable
data class HeroUi(
    val conn: ConnState,
    val running: Boolean,
    val headline: String,
    val subtext: String,
    val deviceName: String,
    val transportLabel: String,
    val modeLabel: String,
    val bypassActive: Boolean,
    val phoneInternet: String,
    val tunnelIp: String,
)

@Immutable
data class LiveRates(val rxMbps: Double, val txMbps: Double, val rttMs: Double, val connected: Boolean)

@Composable
fun ConnectHero(
    hero: HeroUi,
    rates: LiveRates,
    reducedMotion: Boolean,
    onToggle: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val status = TetherXTheme.status
    val role = when (hero.conn) {
        ConnState.IDLE -> status.idle
        ConnState.CONNECTING -> status.connecting
        ConnState.CONNECTED -> status.connected
        ConnState.ERROR -> status.error
    }
    val colorSpec = tween<Color>(Motion.DurLong, easing = Motion.Standard)
    val container by animateColorAsState(role.container, colorSpec, label = "heroContainer")
    val onContainer by animateColorAsState(role.onContainer, colorSpec, label = "heroOn")

    // Session timer: wall-clock start of the current CONNECTED stretch (survives tab switches).
    var connectedSince by rememberSaveable { mutableLongStateOf(0L) }
    LaunchedEffect(hero.conn) {
        if (hero.conn == ConnState.CONNECTED) {
            if (connectedSince == 0L) connectedSince = System.currentTimeMillis()
        } else {
            connectedSince = 0L
        }
    }

    Surface(
        color = container,
        contentColor = onContainer,
        shape = MaterialTheme.shapes.extraLarge,
        modifier = modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(horizontal = Space.xl, vertical = Space.xl),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            AnimatedContent(
                targetState = hero.headline,
                transitionSpec = {
                    (fadeIn(tween(Motion.DurMedium, 90)) + scaleIn(tween(Motion.DurMedium, 90), initialScale = 0.92f))
                        .togetherWith(fadeOut(tween(90)))
                },
                label = "headline",
            ) { headline ->
                Text(
                    text = headline,
                    style = MaterialTheme.typography.headlineMedium,
                    color = onContainer,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
            }
            Spacer(Modifier.height(Space.xs))
            Text(
                text = hero.subtext,
                style = MaterialTheme.typography.bodyMedium,
                color = onContainer.copy(alpha = 0.8f),
                textAlign = TextAlign.Center,
            )
            Spacer(Modifier.height(Space.sm))
            Row(horizontalArrangement = Arrangement.spacedBy(Space.sm), verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = buildString {
                        append(hero.transportLabel)
                        append(" · ")
                        append(hero.modeLabel)
                        if (hero.deviceName.isNotBlank()) append(" · ").append(hero.deviceName)
                    },
                    style = MaterialTheme.typography.labelMedium,
                    color = onContainer.copy(alpha = 0.75f),
                )
                if (connectedSince > 0L) SessionTimer(connectedSince, onContainer.copy(alpha = 0.75f))
            }

            Spacer(Modifier.height(Space.xl))
            ConnectButton(conn = hero.conn, running = hero.running, statusRole = role, reducedMotion = reducedMotion, onToggle = onToggle)
            Spacer(Modifier.height(Space.xl))

            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Space.sm)) {
                StatTile("Down", Icons.Rounded.ArrowDownward, rates.rxMbps, onContainer, Modifier.weight(1f))
                StatTile("Up", Icons.Rounded.ArrowUpward, rates.txMbps, onContainer, Modifier.weight(1f))
                LatencyTile(rates.rttMs, rates.connected, onContainer, Modifier.weight(1f))
            }

            Spacer(Modifier.height(Space.md))
            Row(horizontalArrangement = Arrangement.spacedBy(Space.sm), verticalAlignment = Alignment.CenterVertically) {
                Pill(
                    text = hero.phoneInternet,
                    container = onContainer.copy(alpha = 0.10f),
                    content = onContainer,
                    icon = Icons.Rounded.SignalCellularAlt,
                )
                if (hero.tunnelIp.isNotBlank()) {
                    Pill(text = hero.tunnelIp, container = onContainer.copy(alpha = 0.10f), content = onContainer)
                }
            }
            if (hero.bypassActive) {
                Spacer(Modifier.height(Space.sm))
                Pill(
                    text = "Direct tunnel · TTL 64 · Encrypted DNS",
                    container = onContainer.copy(alpha = 0.10f),
                    content = onContainer,
                    icon = Icons.Rounded.Shield,
                )
            }
        }
    }
}

@Composable
private fun SessionTimer(sinceMs: Long, color: Color) {
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(sinceMs) {
        while (true) {
            now = System.currentTimeMillis()
            delay(1000)
        }
    }
    Text(
        text = "· " + formatDuration(now - sinceMs),
        style = MaterialTheme.typography.labelMedium.copy(fontFeatureSettings = "tnum"),
        color = color,
        modifier = Modifier.clearAndSetSemantics { },
    )
}

private val ButtonSize = 132.dp
private val RingBoxSize = 184.dp

@Composable
private fun ConnectButton(
    conn: ConnState,
    running: Boolean,
    statusRole: StatusRole,
    reducedMotion: Boolean,
    onToggle: () -> Unit,
) {
    val haptics = LocalHapticFeedback.current
    val view = LocalView.current
    val interaction = remember { MutableInteractionSource() }
    val pressed by interaction.collectIsPressedAsState()
    val pressScale by animateFloatAsState(if (pressed) 0.92f else 1f, Motion.springSpatialFast(), label = "press")
    val corner by animateDpAsState(
        targetValue = when (conn) {
            ConnState.IDLE, ConnState.ERROR -> ButtonSize / 2
            ConnState.CONNECTING -> 44.dp
            ConnState.CONNECTED -> 36.dp
        },
        animationSpec = Motion.springSpatialDefault(),
        label = "corner",
    )
    val buttonColor by animateColorAsState(statusRole.button, tween(Motion.DurLong, easing = Motion.Standard), label = "btn")
    val iconColor by animateColorAsState(statusRole.onButton, tween(Motion.DurLong, easing = Motion.Standard), label = "btnIcon")

    // Transition effects fire only on a real state change, not when the screen first appears.
    val shake = remember { Animatable(0f) }
    var showCheck by remember { mutableStateOf(false) }
    var previous by remember { mutableStateOf<ConnState?>(null) }
    LaunchedEffect(conn) {
        val changed = previous != null && previous != conn
        previous = conn
        if (!changed) return@LaunchedEffect
        when (conn) {
            ConnState.ERROR -> if (!reducedMotion) {
                shake.animateTo(0f, keyframes {
                    durationMillis = 400
                    -12f at 50
                    12f at 150
                    -8f at 250
                    0f at 400
                })
            }
            ConnState.CONNECTED -> {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                    view.performHapticFeedback(HapticFeedbackConstants.CONFIRM)
                }
                // Check mark for 1.2 s after connecting, then back to the power glyph.
                showCheck = true
                try {
                    delay(1200)
                } finally {
                    showCheck = false
                }
            }
            else -> Unit
        }
    }
    val icon: ImageVector = when {
        conn == ConnState.CONNECTED && showCheck -> Icons.Rounded.Check
        conn == ConnState.CONNECTING -> Icons.Rounded.Sync
        conn == ConnState.ERROR -> Icons.Rounded.ErrorOutline
        else -> Icons.Rounded.PowerSettingsNew
    }
    val actionLabel = if (running) "Stop sharing" else "Start sharing"
    val stateLabel = when (conn) {
        ConnState.IDLE -> "Not sharing"
        ConnState.CONNECTING -> "Waiting for a connection"
        ConnState.CONNECTED -> "Sharing"
        ConnState.ERROR -> "Connection problem"
    }

    Box(Modifier.size(RingBoxSize), contentAlignment = Alignment.Center) {
        if (!reducedMotion) {
            when (conn) {
                ConnState.CONNECTED -> HaloRings(statusRole.halo, periodMs = 2400, rings = 2)
                ConnState.CONNECTING -> {
                    HaloRings(statusRole.halo, periodMs = 1600, rings = 1)
                    SpinnerArc(statusRole.button)
                }
                else -> Unit
            }
        } else if (conn == ConnState.CONNECTED || conn == ConnState.CONNECTING) {
            StaticRing(statusRole.button)
        }
        Surface(
            onClick = {
                haptics.performHapticFeedback(HapticFeedbackType.LongPress)
                onToggle()
            },
            interactionSource = interaction,
            shape = RoundedCornerShape(corner),
            color = buttonColor,
            contentColor = iconColor,
            shadowElevation = 6.dp,
            modifier = Modifier
                .size(ButtonSize)
                .graphicsLayer {
                    scaleX = pressScale
                    scaleY = pressScale
                    translationX = shake.value * density
                }
                .semantics {
                    role = Role.Button
                    contentDescription = actionLabel
                    stateDescription = stateLabel
                },
        ) {
            Box(contentAlignment = Alignment.Center) {
                AnimatedContent(
                    targetState = icon,
                    transitionSpec = {
                        (fadeIn(tween(Motion.DurShort)) + scaleIn(tween(Motion.DurShort), initialScale = 0.7f))
                            .togetherWith(fadeOut(tween(90)))
                    },
                    label = "icon",
                ) { target ->
                    val spin = target == Icons.Rounded.Sync && !reducedMotion
                    if (spin) SpinningIcon(target, iconColor) else Icon(target, null, Modifier.size(52.dp), tint = iconColor)
                }
            }
        }
    }
}

@Composable
private fun SpinningIcon(icon: ImageVector, tint: Color) {
    val t = rememberInfiniteTransition(label = "spinIcon")
    val angle by t.animateFloat(0f, 360f, infiniteRepeatable(tween(1600, easing = LinearEasing)), label = "a")
    Icon(icon, null, Modifier.size(52.dp).graphicsLayer { rotationZ = -angle }, tint = tint)
}

/** Expanding, fading rings. Animated value is read only inside the draw lambda (no recomposition). */
@Composable
private fun HaloRings(color: Color, periodMs: Int, rings: Int) {
    val t = rememberInfiniteTransition(label = "halo")
    val phase by t.animateFloat(
        initialValue = 0f,
        targetValue = 1f,
        animationSpec = infiniteRepeatable(tween(periodMs, easing = LinearEasing), RepeatMode.Restart),
        label = "phase",
    )
    Canvas(Modifier.fillMaxSize()) {
        val minR = ButtonSize.toPx() / 2f
        val maxR = size.minDimension / 2f
        for (i in 0 until rings) {
            val p = (phase + i.toFloat() / rings) % 1f
            drawCircle(
                color = color.copy(alpha = color.alpha * (1f - p)),
                radius = lerp(minR, maxR, p),
                center = Offset(size.width / 2f, size.height / 2f),
            )
        }
    }
}

@Composable
private fun SpinnerArc(color: Color) {
    val t = rememberInfiniteTransition(label = "arc")
    val angle by t.animateFloat(0f, 360f, infiniteRepeatable(tween(1200, easing = LinearEasing)), label = "angle")
    Canvas(Modifier.size(ButtonSize + 18.dp)) {
        val stroke = 4.dp.toPx()
        rotate(angle) {
            drawArc(
                color = color,
                startAngle = 0f,
                sweepAngle = 90f,
                useCenter = false,
                topLeft = Offset(stroke / 2, stroke / 2),
                size = androidx.compose.ui.geometry.Size(size.width - stroke, size.height - stroke),
                style = Stroke(width = stroke, cap = StrokeCap.Round),
            )
        }
    }
}

@Composable
private fun StaticRing(color: Color) {
    Canvas(Modifier.size(ButtonSize + 18.dp)) {
        val stroke = 4.dp.toPx()
        drawCircle(color.copy(alpha = 0.6f), radius = size.minDimension / 2f - stroke / 2, style = Stroke(stroke))
    }
}

@Composable
private fun StatTile(label: String, icon: ImageVector, mbps: Double, color: Color, modifier: Modifier) {
    // No count-up tween: animating the text changes semantics every frame, and with any
    // accessibility service enabled Compose then re-diffs the whole semantics tree on the
    // main thread continuously (caused ANRs on a phone with a shopping-assistant service).
    val value = if (mbps.isFinite()) mbps.coerceAtLeast(0.0) else 0.0
    val (num, unit) = splitRate(value)
    TileFrame(label, icon, num, unit, color, modifier, a11y = "$label $num $unit")
}

@Composable
private fun LatencyTile(rttMs: Double, connected: Boolean, color: Color, modifier: Modifier) {
    val text = formatRttMs(if (rttMs.isFinite()) rttMs.coerceAtLeast(0.0) else 0.0, connected)
    val num = text.removeSuffix(" ms")
    TileFrame("Latency", Icons.Rounded.Speed, num, if (num == "--") "" else "ms", color, modifier, a11y = "Latency $text")
}

@Composable
private fun TileFrame(
    label: String,
    icon: ImageVector,
    number: String,
    unit: String,
    color: Color,
    modifier: Modifier,
    a11y: String,
    minHeight: Dp = 88.dp,
) {
    Surface(
        color = color.copy(alpha = 0.08f),
        contentColor = color,
        shape = MaterialTheme.shapes.large,
        modifier = modifier
            .height(minHeight)
            .clip(MaterialTheme.shapes.large)
            // Stable label only: live numbers in semantics are re-diffed every second on the
            // main thread whenever any accessibility service is on (caused ANRs).
            .clearAndSetSemantics { contentDescription = label },
    ) {
        Column(Modifier.padding(horizontal = Space.md, vertical = 10.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(icon, null, Modifier.size(14.dp), tint = color.copy(alpha = 0.8f))
                Spacer(Modifier.size(4.dp))
                Text(label, style = MaterialTheme.typography.labelMedium, color = color.copy(alpha = 0.8f))
            }
            Spacer(Modifier.weight(1f))
            Text(number, style = MaterialTheme.typography.headlineSmall.copy(fontFeatureSettings = "tnum"), color = color, maxLines = 1)
            Text(unit, style = MaterialTheme.typography.labelSmall, color = color.copy(alpha = 0.7f))
        }
    }
}
