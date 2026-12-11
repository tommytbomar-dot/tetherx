package dev.tetherx.app.service

import dev.tetherx.app.net.ClientPolicy
import dev.tetherx.app.net.PolicyDecision
import dev.tetherx.app.net.ProxyClientStats
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

class HotspotFeaturesTest {

    private fun stat(addr: String, rx: Long, tx: Long) = ProxyClientStats(addr, rx, tx, 0, 0L)

    // --- usage delta accounting ---

    @Test
    fun deltaTrackerComputesDeltasAndSkipsIdle() {
        val t = UsageDeltaTracker()
        assertEquals(listOf(UsageDelta("a", 100, 10)), t.update(listOf(stat("a", 100, 10))))
        assertEquals(
            listOf(UsageDelta("a", 50, 0), UsageDelta("b", 5, 5)),
            t.update(listOf(stat("a", 150, 10), stat("b", 5, 5))),
        )
        assertTrue(t.update(listOf(stat("a", 150, 10), stat("b", 5, 5))).isEmpty())
    }

    @Test
    fun deltaTrackerHandlesCounterResetAndDisappearance() {
        val t = UsageDeltaTracker()
        t.update(listOf(stat("a", 1000, 1000)))
        // Proxy restarted: counters went backwards -> count the new value, never negative.
        assertEquals(listOf(UsageDelta("a", 20, 30)), t.update(listOf(stat("a", 20, 30))))
        // Client vanished, then comes back from zero.
        assertTrue(t.update(emptyList()).isEmpty())
        assertEquals(listOf(UsageDelta("a", 40, 0)), t.update(listOf(stat("a", 40, 0))))
        t.reset()
        assertEquals(listOf(UsageDelta("a", 40, 0)), t.update(listOf(stat("a", 40, 0))))
    }

    // --- auto-pause decisions ---

    @Test
    fun autoPauseThermal() {
        assertEquals(AutoPauseMonitor.REASON_THERMAL, AutoPauseMonitor.decide(null, 3, 80, false))
        assertEquals(AutoPauseMonitor.REASON_THERMAL, AutoPauseMonitor.decide(null, 5, 80, true))
        assertNull(AutoPauseMonitor.decide(AutoPauseMonitor.REASON_THERMAL, 2, 80, false))
        // Thermal wins over battery.
        assertEquals(AutoPauseMonitor.REASON_THERMAL, AutoPauseMonitor.decide(null, 4, 5, false))
    }

    @Test
    fun autoPauseBatteryWithHysteresis() {
        assertNull(AutoPauseMonitor.decide(null, 0, 11, false))
        assertEquals(AutoPauseMonitor.REASON_BATTERY, AutoPauseMonitor.decide(null, 0, 10, false))
        assertNull("charging never pauses", AutoPauseMonitor.decide(null, 0, 5, true))
        assertNull("unknown battery never pauses", AutoPauseMonitor.decide(null, 0, -1, false))
        // Once paused, stay paused until 15% or charging.
        assertEquals(AutoPauseMonitor.REASON_BATTERY, AutoPauseMonitor.decide(AutoPauseMonitor.REASON_BATTERY, 0, 14, false))
        assertNull(AutoPauseMonitor.decide(AutoPauseMonitor.REASON_BATTERY, 0, 15, false))
        assertNull(AutoPauseMonitor.decide(AutoPauseMonitor.REASON_BATTERY, 0, 12, true))
        // Thermal cleared while battery low: falls back to battery reason.
        assertEquals(AutoPauseMonitor.REASON_BATTERY, AutoPauseMonitor.decide(AutoPauseMonitor.REASON_THERMAL, 1, 8, false))
    }

    // --- pause policy ---

    @Test
    fun pausablePolicyBlocksWhilePausedAndDelegatesOtherwise() {
        var paused = false
        val inner = object : ClientPolicy {
            override fun decide(clientIp: String, host: String?) =
                if (host == "ads.example") PolicyDecision.BLOCK_HOST else PolicyDecision.ALLOW
            override fun bytesPerSecondLimit(clientIp: String) = 1234L
        }
        val p = PausablePolicy(inner = { inner }, paused = { paused })
        assertEquals(PolicyDecision.ALLOW, p.decide("192.168.49.10", "example.com"))
        assertEquals(PolicyDecision.BLOCK_HOST, p.decide("192.168.49.10", "ads.example"))
        paused = true
        assertEquals(PolicyDecision.BLOCK_DEVICE, p.decide("192.168.49.10", "example.com"))
        assertEquals(1234L, p.bytesPerSecondLimit("192.168.49.10"))

        val broken = PausablePolicy(inner = { error("boom") }, paused = { false })
        assertEquals(PolicyDecision.ALLOW, broken.decide("x", null))
        assertEquals(0L, broken.bytesPerSecondLimit("x"))
    }

    // --- profile name defaults ---

    @Test
    fun mergeProfileNamesNeverOverwritesUserNames() {
        val stored = mapOf(
            "192.168.49.10" to DeviceProfile("192.168.49.10", name = "My TV"),
            "192.168.49.11" to DeviceProfile("192.168.49.11", name = "", dailyCapMb = 100),
        )
        val auto = mapOf("192.168.49.10" to "SAMSUNG-TV", "192.168.49.11" to "Pixel 9", "192.168.49.12" to "Laptop")
        val merged = TetherXService.mergeProfileNames(stored, auto)
        assertEquals("My TV", merged["192.168.49.10"]?.name)
        assertEquals("Pixel 9", merged["192.168.49.11"]?.name)
        assertEquals(100, merged["192.168.49.11"]?.dailyCapMb)
        assertEquals(DeviceProfile("192.168.49.12", name = "Laptop"), merged["192.168.49.12"])
        assertSame(stored, TetherXService.mergeProfileNames(stored, emptyMap()))
    }

    // --- speed history ---

    @Test
    fun speedHistoryKeepsLast60AndCollapsesIdle() {
        var h = emptyList<SpeedSample>()
        for (i in 1..70) h = TetherXService.appendSpeedSample(h, SpeedSample(i.toLong(), i.toDouble(), 0.5))
        assertEquals(ServiceState.SPEED_HISTORY_SIZE, h.size)
        assertEquals(11L, h.first().atMs)
        assertEquals(70L, h.last().atMs)

        h = TetherXService.appendSpeedSample(h, SpeedSample(71, 0.0, 0.0))
        assertEquals(71L, h.last().atMs)
        val same = TetherXService.appendSpeedSample(h, SpeedSample(72, 0.0, 0.0))
        assertSame("repeated idle samples don't republish state", h, same)
    }

    // --- notification text ---

    @Test
    fun formatSpeed() {
        assertEquals("0 kbps", NotificationBuilder.formatSpeed(0.0))
        assertEquals("0 kbps", NotificationBuilder.formatSpeed(Double.NaN))
        assertEquals("250 kbps", NotificationBuilder.formatSpeed(0.25))
        assertEquals("4.2 Mbps", NotificationBuilder.formatSpeed(4.24))
        assertEquals("37 Mbps", NotificationBuilder.formatSpeed(36.6))
    }

    @Test
    fun notificationForHotspot() {
        val base = ServiceState(
            running = true,
            wifiDirectHotspotEnabled = true,
            wifiDirectActive = true,
            wifiDirectSsid = "DIRECT-TX-TetherX",
            wifiDirectClientCount = 2,
            rxMbps = 12.0,
            txMbps = 0.5,
        )
        val c = NotificationBuilder.content(base)
        assertEquals("Hotspot on • DIRECT-TX-TetherX", c.title)
        assertEquals("↓ 12 Mbps • ↑ 500 kbps • 2 devices", c.text)
        assertTrue(c.hotspotActions)
        assertFalse(c.hotspotPaused)

        val paused = NotificationBuilder.content(base.copy(hotspotPaused = true, autoPauseReason = "Battery low"))
        assertEquals("Hotspot paused: Battery low", paused.title)
        assertEquals("DIRECT-TX-TetherX • 2 devices connected", paused.text)
        assertTrue(paused.hotspotPaused)

        val manual = NotificationBuilder.content(base.copy(hotspotPaused = true, wifiDirectClientCount = 1))
        assertEquals("Hotspot paused", manual.title)
        assertEquals("DIRECT-TX-TetherX • 1 device connected", manual.text)

        val starting = NotificationBuilder.content(base.copy(wifiDirectActive = false, wifiDirectError = "Turn on Wi-Fi"))
        assertEquals("Hotspot starting…", starting.title)
        assertEquals("Turn on Wi-Fi", starting.text)
    }

    @Test
    fun notificationForPcSessionsAndIdle() {
        val wifiPc = NotificationBuilder.content(
            ServiceState(running = true, connected = true, transport = "wifi", rxMbps = 1.5, txMbps = 0.0),
        )
        assertEquals("Sharing with PC over Wi-Fi", wifiPc.title)
        assertEquals("↓ 1.5 Mbps • ↑ 0 kbps", wifiPc.text)
        assertFalse(wifiPc.hotspotActions)

        val usbPlusHotspot = NotificationBuilder.content(
            ServiceState(running = true, connected = true, transport = "adb", wifiDirectHotspotEnabled = true, wifiDirectClientCount = 3),
        )
        assertEquals("Sharing with PC over USB (ADB)", usbPlusHotspot.title)
        assertEquals("↓ 0 kbps • ↑ 0 kbps • hotspot 3 devices", usbPlusHotspot.text)
        assertTrue(usbPlusHotspot.hotspotActions)

        assertEquals("Waiting for PC over Wi-Fi", NotificationBuilder.content(ServiceState(running = true, wirelessEnabled = true)).title)
        assertEquals("Waiting for PC over USB", NotificationBuilder.content(ServiceState(running = true)).title)
        assertEquals(
            "TetherX: VPN approval needed",
            NotificationBuilder.content(ServiceState(running = true, connected = true, vpnConsentRequired = true)).title,
        )
    }
}
