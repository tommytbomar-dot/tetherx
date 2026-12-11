package dev.tetherx.app.ui.components

import dev.tetherx.app.service.SpeedSample
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ChartMathTest {

    @Test
    fun niceMax_emptyAndQuietUseMinimumScale() {
        assertEquals(ChartMath.MIN_SCALE_MBPS, ChartMath.niceMax(), 0f)
        assertEquals(ChartMath.MIN_SCALE_MBPS, ChartMath.niceMax(floatArrayOf(0f, 0.1f)), 0f)
    }

    @Test
    fun niceMax_roundsUpWithHeadroom() {
        assertEquals(20f, ChartMath.niceMax(floatArrayOf(12f)), 0.001f) // 13.8 -> 20
        assertEquals(50f, ChartMath.niceMax(floatArrayOf(30f), floatArrayOf(5f)), 0.001f) // 34.5 -> 50
        assertEquals(100f, ChartMath.niceMax(floatArrayOf(80f)), 0.001f) // 92 -> 100
        assertEquals(200f, ChartMath.niceMax(floatArrayOf(90f)), 0.001f) // 103.5 -> 200
    }

    @Test
    fun niceMax_ignoresNonFinite() {
        assertEquals(10f, ChartMath.niceMax(floatArrayOf(Float.NaN, Float.POSITIVE_INFINITY, 5f)), 0.001f)
    }

    @Test
    fun niceMax_alwaysAboveEverySample() {
        for (v in listOf(0.9f, 1.7f, 4.4f, 9.99f, 47f, 333f, 1234f)) {
            assertTrue("$v", ChartMath.niceMax(floatArrayOf(v)) >= v)
        }
    }

    @Test
    fun normalize_clampsAndZeroesBadValues() {
        val out = ChartMath.normalize(floatArrayOf(0f, 5f, 10f, 20f, -1f, Float.NaN), 10f)
        assertArrayEquals(floatArrayOf(0f, 0.5f, 1f, 1f, 0f, 0f), out, 0.0001f)
    }

    @Test
    fun normalize_emptyAndBadMax() {
        assertEquals(0, ChartMath.normalize(FloatArray(0), 10f).size)
        assertArrayEquals(floatArrayOf(0.5f), ChartMath.normalize(floatArrayOf(0.5f), 0f), 0.0001f)
    }

    @Test
    fun sparkSeries_fromSamples() {
        val s = SparkSeries.of(listOf(SpeedSample(1, 3.0, 1.0), SpeedSample(2, 6.0, 2.0)))
        assertArrayEquals(floatArrayOf(3f, 6f), s.rx, 0f)
        assertArrayEquals(floatArrayOf(1f, 2f), s.tx, 0f)
        assertEquals(10f, s.max, 0.001f)
        assertTrue(SparkSeries.of(emptyList()).isEmpty)
    }
}
