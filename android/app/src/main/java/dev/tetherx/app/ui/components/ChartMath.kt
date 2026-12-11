package dev.tetherx.app.ui.components

import kotlin.math.ceil
import kotlin.math.log10
import kotlin.math.pow

/**
 * Pure chart math (no Compose), unit-tested.
 */
object ChartMath {
    /** Smallest top-of-scale in Mbps, so a quiet link doesn't render noise as full-height spikes. */
    const val MIN_SCALE_MBPS = 1f

    /**
     * Top of the Y axis for a set of series: the max sample, plus 15% headroom, rounded up to a
     * "nice" 1/2/5 x 10^n step. Never below [MIN_SCALE_MBPS]. NaN/negative samples are ignored.
     */
    fun niceMax(vararg series: FloatArray): Float {
        var max = 0f
        for (s in series) for (v in s) if (v.isFinite() && v > max) max = v
        val raw = (max * 1.15f).coerceAtLeast(MIN_SCALE_MBPS)
        val exp = 10.0.pow(kotlin.math.floor(log10(raw.toDouble())))
        val f = raw / exp
        val nice = when {
            f <= 1.0 -> 1.0
            f <= 2.0 -> 2.0
            f <= 5.0 -> 5.0
            else -> 10.0
        }
        return (ceil(nice * 1000.0) / 1000.0 * exp).toFloat()
    }

    /**
     * Maps samples to 0..1 of [max] (clamped). Non-finite or negative samples become 0.
     * Empty input gives an empty array.
     */
    fun normalize(samples: FloatArray, max: Float): FloatArray {
        if (samples.isEmpty()) return FloatArray(0)
        val m = if (max.isFinite() && max > 0f) max else 1f
        return FloatArray(samples.size) { i ->
            val v = samples[i]
            if (!v.isFinite() || v <= 0f) 0f else (v / m).coerceIn(0f, 1f)
        }
    }
}
