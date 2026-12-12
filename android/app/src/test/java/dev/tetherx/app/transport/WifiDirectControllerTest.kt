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

class WirelessEndpointSelectionTest {
    private val withGroup = listOf(
        "rmnet_data0" to "10.80.1.2",
        "p2p-wlan0-0" to "192.168.49.1",
        "wlan0" to "10.42.0.123",
    )

    @Test
    fun stationIpWinsOverWifiDirectGroup() {
        val picked = WifiDirectController.selectBestWirelessEndpoint(withGroup, stationIp = "10.42.0.123")
        assertEquals("10.42.0.123", picked.ip)
        assertEquals("wifi", picked.kind)
    }

    @Test
    fun stationIpWinsEvenBeforeInterfaceListShowsIt() {
        val picked = WifiDirectController.selectBestWirelessEndpoint(
            listOf("p2p-wlan0-0" to "192.168.49.1"),
            stationIp = " 10.42.0.123 ",
        )
        assertEquals("10.42.0.123", picked.ip)
        assertEquals("wifi", picked.kind)
    }

    @Test
    fun withoutStationIpOldOrderIsKept() {
        val picked = WifiDirectController.selectBestWirelessEndpoint(withGroup)
        assertEquals("192.168.49.1", picked.ip)
        assertEquals("wifi_direct", picked.kind)

        val hotspot = WifiDirectController.selectBestWirelessEndpoint(
            listOf("p2p-wlan0-0" to "192.168.49.1", "swlan0" to "10.17.84.1"),
        )
        assertEquals("hotspot", hotspot.kind)
    }

    @Test
    fun unusableStationIpIsIgnored() {
        for (bad in listOf("", "garbage", "127.0.0.1", "169.254.3.4", "192.0.0.4", "0.0.0.0", "224.0.0.1", "10.0.0")) {
            val picked = WifiDirectController.selectBestWirelessEndpoint(withGroup, stationIp = bad)
            assertEquals(bad, "192.168.49.1", picked.ip)
        }
        assertTrue(WifiDirectController.isUsableStationIpv4("10.42.0.1"))
        assertTrue(WifiDirectController.isUsableStationIpv4("192.168.1.20"))
    }
}
