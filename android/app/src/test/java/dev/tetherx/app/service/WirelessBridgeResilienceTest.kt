package dev.tetherx.app.service

import android.net.wifi.WifiManager
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** PC wireless bridge on a weak link: timeouts, Wi-Fi locks, restore and p2p-group decisions. */
class WirelessBridgeResilienceTest {

    @Test
    fun wifiSessionRidesOutLongSilenceButUsbKeepsDefaults() {
        val (wifiPing, wifiDead) = SessionEngine.timeoutsFor("wifi")
        assertEquals(3_000L, wifiPing)
        assertEquals(30_000L, wifiDead)
        assertTrue("dead window must cover several missed pings", wifiDead >= wifiPing * 5)

        for (t in listOf("adb", "aoa", "usb", "")) {
            assertEquals(
                SessionEngine.DEFAULT_KEEPALIVE_INTERVAL_MS to SessionEngine.DEFAULT_DEAD_TIMEOUT_MS,
                SessionEngine.timeoutsFor(t),
            )
        }
    }

    @Test
    @Suppress("DEPRECATION")
    fun bridgeWifiLockUsesLowLatencyWhereAvailable() {
        assertEquals(
            listOf(WifiManager.WIFI_MODE_FULL_LOW_LATENCY, WifiManager.WIFI_MODE_FULL_HIGH_PERF),
            TetherXService.bridgeWifiLockModes(37),
        )
        assertEquals(
            listOf(WifiManager.WIFI_MODE_FULL_LOW_LATENCY, WifiManager.WIFI_MODE_FULL_HIGH_PERF),
            TetherXService.bridgeWifiLockModes(29),
        )
        assertEquals(listOf(WifiManager.WIFI_MODE_FULL_HIGH_PERF), TetherXService.bridgeWifiLockModes(28))
    }

    @Test
    fun bridgeRestoresOnlyWhenLeftOnAndNotStoppedByUser() {
        assertTrue(TetherXService.shouldRestoreWirelessBridge(bridgeOn = true, userStopped = false))
        assertFalse(TetherXService.shouldRestoreWirelessBridge(bridgeOn = true, userStopped = true))
        assertFalse(TetherXService.shouldRestoreWirelessBridge(bridgeOn = false, userStopped = false))
        assertFalse(TetherXService.shouldRestoreWirelessBridge(bridgeOn = false, userStopped = true))
    }

    @Test
    fun bootRestoreSendsOneIntentPreferringTheBridge() {
        assertEquals(
            TetherXService.ACTION_START_WIRELESS,
            BootReceiver.restoreAction(restoreBridge = true, restoreHotspot = true),
        )
        assertEquals(
            TetherXService.ACTION_START_WIRELESS,
            BootReceiver.restoreAction(restoreBridge = true, restoreHotspot = false),
        )
        assertEquals(
            TetherXService.ACTION_START_WIFI_DIRECT,
            BootReceiver.restoreAction(restoreBridge = false, restoreHotspot = true),
        )
        assertNull(BootReceiver.restoreAction(restoreBridge = false, restoreHotspot = false))
    }

    @Test
    fun idleBridgeOnlyP2pGroupIsDroppedOnceWifiJoined() {
        fun drop(
            bridgeOn: Boolean = true,
            hotspotOn: Boolean = false,
            stationIp: String = "10.42.0.123",
            groupActive: Boolean = true,
            clients: Int = 0,
        ) = TetherXService.shouldDropBridgeOnlyP2pGroup(bridgeOn, hotspotOn, stationIp, groupActive, clients)

        assertTrue(drop())
        assertFalse("hotspot feature owns the group", drop(hotspotOn = true))
        assertFalse("someone is connected to the group", drop(clients = 1))
        assertFalse("not joined to any Wi-Fi", drop(stationIp = ""))
        assertFalse("CLAT address is not a Wi-Fi join", drop(stationIp = "192.0.0.4"))
        assertFalse("no group to drop", drop(groupActive = false))
        assertFalse("bridge off", drop(bridgeOn = false))
    }
}
