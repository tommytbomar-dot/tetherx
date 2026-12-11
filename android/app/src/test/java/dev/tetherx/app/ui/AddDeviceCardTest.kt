package dev.tetherx.app.ui

import org.junit.Assert.assertTrue
import org.junit.Test

class AddDeviceCardTest {
    private fun all(kind: DeviceKind) =
        deviceGuide(kind, "DIRECT-TX-Home", "pass1234", "192.168.49.1", 8282, 1081)
            .let { it.steps.joinToString("\n") + "\n" + (it.note ?: "") }

    @Test
    fun everyKindMentionsLiveDetails() {
        for (kind in DeviceKind.entries) {
            val text = all(kind)
            assertTrue("$kind ssid", text.contains("DIRECT-TX-Home"))
            assertTrue("$kind host", text.contains("192.168.49.1"))
        }
    }

    @Test
    fun guidesPointAtTheRightPorts() {
        assertTrue(all(DeviceKind.COMPUTER).contains("http://192.168.49.1:8282/proxy.pac"))
        assertTrue(all(DeviceKind.ROUTER).contains("192.168.49.1:1081"))
        assertTrue(all(DeviceKind.CONSOLE).contains("port 8282"))
        assertTrue(all(DeviceKind.TV).contains("Roku"))
    }

    @Test
    fun blankPasswordIsNotShown() {
        val g = deviceGuide(DeviceKind.PHONE, "DIRECT-TX-Home", "", "192.168.49.1", 8282, 1081)
        assertTrue(g.steps.first() == "Join the Wi-Fi \"DIRECT-TX-Home\".")
    }
}
