package dev.tetherx.app.client

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ClientStatusTextTest {

    private val host = "192.168.49.1:1081"

    @Test
    fun titlesMatchTheFourUserFacingStates() {
        assertEquals("Connecting", ClientStatusText.title(ClientSnapshot(ClientPhase.CONNECTING, host)))
        assertEquals("Connected", ClientStatusText.title(ClientSnapshot(ClientPhase.CONNECTED, host)))
        assertEquals("Host unreachable", ClientStatusText.title(ClientSnapshot(ClientPhase.HOST_UNREACHABLE, host)))
        assertEquals("Stopped", ClientStatusText.title(ClientSnapshot(ClientPhase.STOPPED)))
        assertEquals("Stopped", ClientStatusText.title(ClientSnapshot(ClientPhase.FAILED, detail = "x")))
        assertEquals("Stopping", ClientStatusText.title(ClientSnapshot(ClientPhase.STOPPING)))
    }

    @Test
    fun unreachableDetailNamesHostReasonAndRetry() {
        val s = ClientSnapshot(ClientPhase.HOST_UNREACHABLE, host, detail = "no answer", attempt = 3, retryInMs = 4_000L)
        assertEquals("Can't reach 192.168.49.1:1081 (no answer). Trying again in 4 s.", ClientStatusText.detail(s))
    }

    @Test
    fun retrySecondsRoundUpAndNeverShowZero() {
        val s = ClientSnapshot(ClientPhase.HOST_UNREACHABLE, host, retryInMs = 1_500L)
        assertTrue(ClientStatusText.detail(s).endsWith("Trying again in 2 s."))
        assertTrue(ClientStatusText.detail(s.copy(retryInMs = 0L)).endsWith("Trying again in 1 s."))
    }

    @Test
    fun failedShowsTheReason() {
        assertEquals("VPN permission wasn't granted", ClientStatusText.detail(ClientSnapshot(ClientPhase.FAILED, detail = "VPN permission wasn't granted")))
        assertEquals("Stopped after an error", ClientStatusText.detail(ClientSnapshot(ClientPhase.FAILED)))
    }

    @Test
    fun connectedAndConnectingDetails() {
        assertEquals("All traffic goes through $host", ClientStatusText.detail(ClientSnapshot(ClientPhase.CONNECTED, host)))
        assertEquals("Reaching $host…", ClientStatusText.detail(ClientSnapshot(ClientPhase.CONNECTING, host)))
        assertEquals("Reaching the host…", ClientStatusText.detail(ClientSnapshot(ClientPhase.CONNECTING)))
    }

    @Test
    fun notificationTextWarnsWhenAppsArePaused() {
        val s = ClientSnapshot(ClientPhase.HOST_UNREACHABLE, host, retryInMs = 8_000L, tunnelUp = true)
        assertEquals("TetherX client: host unreachable", ClientStatusText.notificationTitle(s))
        assertEquals("Retrying $host in 8 s • apps are paused until it answers", ClientStatusText.notificationText(s))
        assertEquals("Retrying $host in 8 s", ClientStatusText.notificationText(s.copy(tunnelUp = false)))
        assertEquals("All traffic goes through $host", ClientStatusText.notificationText(ClientSnapshot(ClientPhase.CONNECTED, host)))
    }
}
