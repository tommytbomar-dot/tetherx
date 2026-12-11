package dev.tetherx.app.ui.components

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.unit.dp
import dev.tetherx.app.service.SpeedSample
import dev.tetherx.app.ui.theme.Motion

/** Down/up series as primitive arrays, built once per new sample list (not per frame). */
@Immutable
class SparkSeries(val rx: FloatArray, val tx: FloatArray, val max: Float) {
    val isEmpty: Boolean get() = rx.isEmpty()

    companion object {
        val EMPTY = SparkSeries(FloatArray(0), FloatArray(0), ChartMath.MIN_SCALE_MBPS)

        fun of(samples: List<SpeedSample>): SparkSeries {
            if (samples.isEmpty()) return EMPTY
            val rx = FloatArray(samples.size) { samples[it].rxMbps.toFloat() }
            val tx = FloatArray(samples.size) { samples[it].txMbps.toFloat() }
            return SparkSeries(rx, tx, ChartMath.niceMax(rx, tx))
        }
    }
}

/**
 * Live throughput sparkline drawn with Canvas. Download = gradient-filled smooth line with a
 * "live head" dot; upload = dashed line. [capacity] fixes the x step so the chart fills from the
 * right as samples arrive. Paths are cached and rewound each frame; the scale animates so it
 * never snaps. Empty-safe: draws a dashed baseline.
 */
@Composable
fun ThroughputSparkline(
    series: SparkSeries,
    downColor: Color,
    upColor: Color,
    baselineColor: Color,
    modifier: Modifier = Modifier,
    capacity: Int = 60,
) {
    val animatedMax by animateFloatAsState(
        targetValue = series.max,
        animationSpec = tween(400, easing = Motion.EmphasizedDecelerate),
        label = "sparkMax",
    )
    val downLine = remember { Path() }
    val downFill = remember { Path() }
    val upLine = remember { Path() }
    val dash = remember { PathEffect.dashPathEffect(floatArrayOf(12f, 10f)) }

    Canvas(modifier) {
        val w = size.width
        val h = size.height
        val strokeDown = 2.5.dp.toPx()
        val strokeUp = 1.5.dp.toPx()
        val pad = strokeDown
        val chartH = h - pad * 2

        if (series.isEmpty) {
            drawLine(
                color = baselineColor,
                start = Offset(0f, h - pad),
                end = Offset(w, h - pad),
                strokeWidth = 1.dp.toPx(),
                pathEffect = dash,
            )
            return@Canvas
        }

        val max = animatedMax.coerceAtLeast(ChartMath.MIN_SCALE_MBPS)
        val n = series.rx.size
        val slots = maxOf(capacity, n)
        val stepX = w / (slots - 1).coerceAtLeast(1)
        val startX = w - (n - 1) * stepX

        buildSmoothPath(downLine, series.rx, startX, stepX, max, pad, chartH)
        downFill.rewind()
        downFill.addPath(downLine)
        downFill.lineTo(w, h)
        downFill.lineTo(startX, h)
        downFill.close()
        drawPath(
            path = downFill,
            brush = Brush.verticalGradient(
                0f to downColor.copy(alpha = 0.35f),
                1f to downColor.copy(alpha = 0f),
                startY = 0f,
                endY = h,
            ),
        )
        buildSmoothPath(upLine, series.tx, startX, stepX, max, pad, chartH)
        drawPath(
            path = upLine,
            color = upColor,
            style = Stroke(width = strokeUp, cap = StrokeCap.Round, join = StrokeJoin.Round, pathEffect = dash),
        )
        drawPath(
            path = downLine,
            color = downColor,
            style = Stroke(width = strokeDown, cap = StrokeCap.Round, join = StrokeJoin.Round),
        )
        val headY = yOf(series.rx[n - 1], max, pad, chartH)
        drawCircle(downColor.copy(alpha = 0.25f), radius = 7.dp.toPx(), center = Offset(w, headY))
        drawCircle(downColor, radius = 3.5.dp.toPx(), center = Offset(w, headY))
    }
}

private fun yOf(v: Float, max: Float, pad: Float, chartH: Float): Float {
    val f = if (!v.isFinite() || v <= 0f) 0f else (v / max).coerceIn(0f, 1f)
    return pad + chartH - f * chartH
}

/** Smooth line through the samples (cubic through midpoints). No allocations. */
private fun DrawScope.buildSmoothPath(
    path: Path,
    s: FloatArray,
    startX: Float,
    stepX: Float,
    max: Float,
    pad: Float,
    chartH: Float,
) {
    path.rewind()
    if (s.isEmpty()) return
    path.moveTo(startX, yOf(s[0], max, pad, chartH))
    if (s.size == 1) {
        path.lineTo(size.width, yOf(s[0], max, pad, chartH))
        return
    }
    for (i in 1 until s.size) {
        val x0 = startX + (i - 1) * stepX
        val x1 = startX + i * stepX
        val mx = (x0 + x1) / 2f
        val y0 = yOf(s[i - 1], max, pad, chartH)
        val y1 = yOf(s[i], max, pad, chartH)
        path.cubicTo(mx, y0, mx, y1, x1, y1)
    }
}
