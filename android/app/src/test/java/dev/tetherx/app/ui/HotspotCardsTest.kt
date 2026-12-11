package dev.tetherx.app.ui

import com.google.zxing.BinaryBitmap
import com.google.zxing.RGBLuminanceSource
import com.google.zxing.common.HybridBinarizer
import com.google.zxing.qrcode.QRCodeReader
import dev.tetherx.app.net.ProxyClientStats
import dev.tetherx.app.transport.WifiDirectController
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test

class HotspotCardsTest {
    private fun decode(payload: String): String {
        val m = assertNotNullAndGet(encodeQrMatrix(payload))
        val scale = 4
        val w = m.width * scale
        val h = m.height * scale
        val px = IntArray(w * h) { i ->
            val x = (i % w) / scale
            val y = (i / w) / scale
            if (m[x, y]) 0xFF000000.toInt() else 0xFFFFFFFF.toInt()
        }
        val bmp = BinaryBitmap(HybridBinarizer(RGBLuminanceSource(w, h, px)))
        return QRCodeReader().decode(bmp).text
    }

    private fun <T> assertNotNullAndGet(v: T?): T { assertNotNull(v); return v!! }

    @Test
    fun wifiQrRoundTripsWithSpecialCharacters() {
        val payload = WifiDirectController.buildWifiQrPayload("DIRECT-TX-Tom's;TV", "pa:ss,wo\\rd")
        assertEquals(payload, decode(payload))
        assertTrue(payload.startsWith("WIFI:T:WPA;S:DIRECT-TX-Tom's\\;TV;"))
    }

    @Test
    fun deviceRowsShowUsageThenJoinedOnly() {
        val now = 1_000_000L
        val rows = buildDeviceRows(
            usage = listOf(
                ProxyClientStats("192.168.49.20", 5_000_000, 100_000, 2, now),
                ProxyClientStats("192.168.49.31", 1_000, 500, 0, now - 120_000),
                ProxyClientStats("127.0.0.1", 9, 9, 0, now),
            ),
            joinedNames = listOf("Pixel Tablet", "Fire TV", "Laptop"),
            nowMs = now,
        )
        assertEquals(3, rows.size)
        assertEquals("192.168.49.20", rows[0].title)
        assertTrue(rows[0].active)
        assertTrue(rows[0].detail.contains("2 active"))
        assertFalse(rows[1].active)
        assertTrue(rows[1].detail.contains("idle 2m"))
        assertTrue(rows[2].detail.contains("no proxy traffic"))
    }

    @Test
    fun noDevicesMeansNoRows() {
        assertTrue(buildDeviceRows(emptyList(), emptyList(), 0L).isEmpty())
    }
}
