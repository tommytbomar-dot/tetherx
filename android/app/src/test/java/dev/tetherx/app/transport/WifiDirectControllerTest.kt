package dev.tetherx.app.transport

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class WifiDirectControllerTest {
    @Test
    fun normalizesSsidToDirectPrefix() {
        assertEquals("DIRECT-TX-TetherX", WifiDirectController.normalizeDirectSsid("DIRECT-TX-TetherX"))
        assertEquals("DIRECT-TX-MyPhone", WifiDirectController.normalizeDirectSsid("My Phone!"))
        assertEquals("DIRECT-TX-TetherX", WifiDirectController.normalizeDirectSsid("   "))
        assertEquals("DIRECT-ab-Thing", WifiDirectController.normalizeDirectSsid("DIRECT-ab-Thing"))
        assertTrue(WifiDirectController.normalizeDirectSsid("x".repeat(80)).length <= 32)
    }

    @Test
    fun passphraseIsWpaValidAndReadable() {
        repeat(20) {
            val p = WifiDirectController.generateReadablePassphrase()
            assertEquals(12, p.length)
            assertTrue(p.none { it in "0O1lI" })
        }
        assertEquals(8, WifiDirectController.generateReadablePassphrase(3).length)
        assertEquals(63, WifiDirectController.generateReadablePassphrase(200).length)
    }

    @Test
    fun wifiQrPayloadEscapes() {
        assertEquals(
            "WIFI:T:WPA;S:DIRECT-TX-a\\;b;P:p\\:w\\,d\\\\;;",
            WifiDirectController.buildWifiQrPayload("DIRECT-TX-a;b", "p:w,d\\"),
        )
    }
}
