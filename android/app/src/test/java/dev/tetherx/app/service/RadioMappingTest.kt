package dev.tetherx.app.service

import dev.tetherx.app.proto.TxProto
import dev.tetherx.app.service.RadioMapping.Leg
import dev.tetherx.app.service.RadioMapping.Serving
import dev.tetherx.app.service.RadioMapping.UNAVAILABLE
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RadioMappingTest {
    @Test
    fun lteWithServingCell() {
        val c = RadioMapping.buildCellStats(
            legs = listOf(Leg("lte", rsrp = -97, rsrq = -11, sinr = 9, rssi = -70, level = 3)),
            serving = listOf(Serving("lte", pci = 312, arfcn = 66786, bands = listOf(66), cellId = 123456L)),
            carrier = "T-Mobile",
            hasLocation = true,
        )!!
        assertEquals("lte", c.rat)
        assertEquals("none", c.nrState)
        assertEquals(-97, c.rsrp)
        assertEquals(-11, c.rsrq)
        assertEquals(9, c.sinr)
        assertEquals(-70, c.rssi)
        assertEquals(3, c.level)
        assertEquals("b66", c.band)
        assertEquals(66786, c.arfcn)
        assertEquals(312, c.pci)
        assertEquals(123456L, c.cellId)
        assertEquals("T-Mobile", c.carrier)
        assertNull(c.note)
        assertNull(c.nrRsrp)
    }

    @Test
    fun nsaHasBothLegsAndUsesLteAnchorCell() {
        val c = RadioMapping.buildCellStats(
            legs = listOf(
                Leg("lte", rsrp = -105, sinr = 2, level = 2),
                Leg("nr", rsrp = -92, rsrq = -12, sinr = 14, level = 3),
            ),
            serving = listOf(Serving("lte", pci = 40, arfcn = 5035, bands = listOf(71))),
            carrier = "T-Mobile",
            hasLocation = true,
        )!!
        assertEquals("lte", c.rat)
        assertEquals("nsa", c.nrState)
        assertEquals(-92, c.nrRsrp)
        assertEquals(14, c.nrSinr)
        assertEquals(3, c.level) // NR leg's bars
        assertEquals("b71", c.band)
        assertEquals(40, c.pci)
    }

    @Test
    fun standaloneNr() {
        val c = RadioMapping.buildCellStats(
            legs = listOf(Leg("nr", rsrp = -88, sinr = 20, level = 4)),
            serving = listOf(Serving("nr", pci = 900, arfcn = 520110, bands = listOf(41), cellId = 0x1234_5678_9L)),
            carrier = null,
            hasLocation = true,
        )!!
        assertEquals("nr", c.rat)
        assertEquals("sa", c.nrState)
        assertEquals("n41", c.band)
        assertEquals(900, c.pci) // NR PCI goes to 1007
        assertEquals(520110, c.arfcn)
        assertNull(c.carrier)
    }

    @Test
    fun unavailableAndOutOfRangeValuesDropped() {
        val c = RadioMapping.buildCellStats(
            legs = listOf(Leg("lte", rsrp = -100, rsrq = UNAVAILABLE, sinr = 300, rssi = UNAVAILABLE, level = 9)),
            serving = listOf(Serving("lte", pci = 600, arfcn = UNAVAILABLE, cellId = UNAVAILABLE.toLong())),
            carrier = " ",
            hasLocation = true,
        )!!
        assertEquals(-100, c.rsrp)
        assertNull(c.rsrq)
        assertNull(c.sinr) // RSSNR range is -20..30 dB
        assertNull(c.rssi)
        assertNull(c.level)
        assertNull(c.pci) // LTE PCI is 0..503
        assertNull(c.arfcn)
        assertNull(c.cellId)
        assertNull(c.carrier)
        assertNull(c.band)
    }

    @Test
    fun withoutLocationKeepsSignalAndNotes() {
        val c = RadioMapping.buildCellStats(
            legs = listOf(Leg("lte", rsrp = -90, sinr = 12)),
            serving = emptyList(),
            carrier = "T-Mobile",
            hasLocation = false,
        )!!
        assertEquals(-90, c.rsrp)
        assertNull(c.pci)
        assertEquals("no_location_permission", c.note)
    }

    @Test
    fun nothingKnownGivesNull() {
        assertNull(RadioMapping.buildCellStats(listOf(Leg("lte")), emptyList(), "x", hasLocation = true))
        assertNull(RadioMapping.buildCellStats(emptyList(), emptyList(), null, hasLocation = false))
    }

    @Test
    fun batteryTemperature() {
        assertEquals(41.5, RadioMapping.tenthsToCelsius(415)!!, 1e-9)
        assertNull(RadioMapping.tenthsToCelsius(Int.MIN_VALUE))
        assertNull(RadioMapping.tenthsToCelsius(5000))
    }

    @Test
    fun statsJsonOmitsUnsetSignalFieldsAndEncodesSetOnes() {
        val plain = String(TxProto.encodeStats(TxProto.StatsPayload(batteryPct = 50)).payload)
        assertFalse(plain.contains("cell"))
        assertFalse(plain.contains("battery_temp_c"))
        assertFalse(plain.contains("charging"))
        val full = TxProto.StatsPayload(
            batteryPct = 50,
            cell = TxProto.CellStats(rat = "lte", rsrp = -95, sinr = 0, pci = 0, nrState = "nsa"),
            batteryTempC = 38.5,
            charging = true,
            thermalStatus = 1,
        )
        val json = String(TxProto.encodeStats(full).payload)
        assertTrue(json, json.contains("\"cell\":{"))
        assertTrue(json, json.contains("\"sinr\":0"))
        assertTrue(json, json.contains("\"pci\":0"))
        assertTrue(json, json.contains("\"nr_state\":\"nsa\""))
        assertTrue(json, json.contains("\"battery_temp_c\":38.5"))
        assertTrue(json, json.contains("\"thermal_status\":1"))
        assertFalse(json, json.contains("nr_rsrp"))
        assertEquals(full, TxProto.decodeStats(TxProto.encodeStats(full).payload))
    }
}
