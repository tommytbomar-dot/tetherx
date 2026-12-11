package dev.tetherx.app.ui.devices

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics

/**
 * Simple vertical bar chart. [fractions] are precomputed 0..1 heights (see [barFractions]) so the
 * draw block only draws. Tapping a bar calls [onSelect] with its index when provided.
 */
@Composable
fun UsageBarChart(
    fractions: List<Float>,
    barColor: Color,
    trackColor: Color,
    modifier: Modifier = Modifier,
    selectedIndex: Int = -1,
    selectedColor: Color = barColor,
    description: String = "Usage chart",
    onSelect: ((Int) -> Unit)? = null,
) {
    val n = fractions.size
    val currentOnSelect by rememberUpdatedState(onSelect)
    val tapModifier = if (onSelect != null && n > 0) {
        Modifier.pointerInput(n) {
            detectTapGestures { pos ->
                val idx = (pos.x / size.width * n).toInt().coerceIn(0, n - 1)
                currentOnSelect?.invoke(idx)
            }
        }
    } else {
        Modifier
    }
    Canvas(modifier.semantics { contentDescription = description }.then(tapModifier)) {
        if (n == 0) return@Canvas
        val slot = size.width / n
        val gap = (slot * 0.25f).coerceAtMost(12f)
        val barW = (slot - gap).coerceAtLeast(1f)
        val radius = CornerRadius(minOf(barW / 2f, 8f))
        val minVisible = 2f
        for (i in 0 until n) {
            val left = i * slot + gap / 2f
            drawRoundRect(trackColor, Offset(left, 0f), Size(barW, size.height), radius)
            val f = fractions[i]
            if (f > 0f) {
                val h = (size.height * f).coerceAtLeast(minVisible)
                drawRoundRect(
                    color = if (i == selectedIndex) selectedColor else barColor,
                    topLeft = Offset(left, size.height - h),
                    size = Size(barW, h),
                    cornerRadius = radius,
                )
            }
        }
    }
}
