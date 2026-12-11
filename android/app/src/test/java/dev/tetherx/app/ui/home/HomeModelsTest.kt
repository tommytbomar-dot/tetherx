package dev.tetherx.app.ui.home

import dev.tetherx.app.service.ServiceState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class HomeModelsTest {

    @Test
    fun connState_idleWhenNotRunning() {
        assertEquals(ConnState.IDLE, connStateOf(ServiceState()))
    }

    @Test
    fun connState_connectingWhenRunningButNotConnected() {
        assertEquals(ConnState.CONNECTING, connStateOf(ServiceState(running = true, status = "listening")))
    }

    @Test
    fun connState_connectedWhenTunnelUp() {
        assertEquals(ConnState.CONNECTED, connStateOf(ServiceState(running = true, connected = true)))
    }

    @Test
    fun connState_connectedWhenHotspotBroadcasting() {
        val s = ServiceState(running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = true)
        assertEquals(ConnState.CONNECTED, connStateOf(s))
    }

    @Test
    fun connState_hotspotStartingIsConnecting() {
        val s = ServiceState(running = true, wifiDirectHotspotEnabled = true, wifiDirectActive = false)
        assertEquals(ConnState.CONNECTING, connStateOf(s))
    }

    @Test
    fun connState_errorWinsOverConnectingButNotOverConnected() {
        assertEquals(ConnState.ERROR, connStateOf(ServiceState(running = true, lastError = "boom")))
        assertEquals(ConnState.ERROR, connStateOf(ServiceState(running = true, status = "error")))
        assertEquals(ConnState.CONNECTED, connStateOf(ServiceState(running = true, connected = true, lastError = "old")))
    }

    @Test
    fun connState_blankErrorIgnored() {
        assertEquals(ConnState.CONNECTING, connStateOf(ServiceState(running = true, lastError = "  ")))
    }

    @Test
    fun formatDuration_minutesAndHours() {
        assertEquals("0:00", formatDuration(0))
        assertEquals("0:00", formatDuration(-5000))
        assertEquals("4:09", formatDuration(249_000))
        assertEquals("1:04:09", formatDuration(3_849_000))
    }

    @Test
    fun maskSecret_fixedLength() {
        assertEquals("", maskSecret(""))
        assertEquals(maskSecret("ab"), maskSecret("a-much-longer-password"))
        assertTrue(maskSecret("x").isNotEmpty())
    }

    @Test
    fun splitRate_units() {
        assertEquals("0" to "Mbps", splitRate(0.0))
        assertEquals("0" to "Mbps", splitRate(Double.NaN))
        assertEquals("850" to "Kbps", splitRate(0.85))
        assertEquals("2.50" to "Mbps", splitRate(2.5))
        assertEquals("12.4" to "Mbps", splitRate(12.4))
        assertEquals("250" to "Mbps", splitRate(250.0))
    }

    @Test
    fun modeChoices_coverAllModesInOrder() {
        assertEquals(listOf("forward", "reverse", "both", "lan"), MODE_CHOICES.map { it.key })
    }
}
