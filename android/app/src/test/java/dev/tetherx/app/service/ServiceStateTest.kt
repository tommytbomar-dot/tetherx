package dev.tetherx.app.service

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ServiceStateTest {
    @Test
    fun newFieldsDefaultToInert() {
        val s = ServiceState()
        assertTrue(s.deviceProfiles.isEmpty())
        assertFalse(s.adBlockEnabled)
        assertEquals(0L, s.adBlockedCount)
        assertTrue(s.speedHistory.isEmpty())
        assertNull(s.autoPauseReason)
        assertFalse(s.hotspotPaused)
    }

    @Test
    fun deviceProfileJsonRoundTrips() {
        val p = DeviceProfile("192.168.49.12", name = "TV", kind = "tv", blocked = true, speedLimitKbps = 500, dailyCapMb = 2048)
        assertEquals(p, TetherXService.decodeDeviceProfile(TetherXService.encodeDeviceProfile(p)))
    }

    @Test
    fun malformedDeviceProfileJsonIsIgnored() {
        assertNull(TetherXService.decodeDeviceProfile(null))
        assertNull(TetherXService.decodeDeviceProfile(""))
        assertNull(TetherXService.decodeDeviceProfile("{not json"))
        assertNull(TetherXService.decodeDeviceProfile("{\"name\":\"x\"}")) // address required
    }
}
