package dev.tetherx.app.allowance

import dev.tetherx.app.data.FileUsageHistoryStore
import dev.tetherx.app.data.JsonDeviceProfileStore
import dev.tetherx.app.net.HostBlocklist
import dev.tetherx.app.net.PolicyDecision
import dev.tetherx.app.net.ProxyPolicyEngine
import dev.tetherx.app.service.DeviceProfile
import dev.tetherx.app.service.TetherXService
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.time.ZoneId
import java.time.ZonedDateTime

/** Persistence of the plan/state and the DeviceProfile.cycleCapMb migration. */
class AllowanceStoreTest {
    @get:Rule val tmp = TemporaryFolder()

    private val gb = AllowancePlan.BYTES_PER_GB

    @Test
    fun planRoundTripAndSafeDefaults() {
        val p = AllowancePlan(
            enabled = true, cycleAnchorDay = 31, timeZoneId = "America/Chicago", capBytes = 30 * gb,
            seedBytes = gb, seedCycleStart = "2026-12-01", calibrationRatio = 1.05,
            thresholds = listOf(75, 90, 100), autoPause = AutoPauseMode.GUESTS,
        )
        assertEquals(p, AllowanceStore.decodePlan(AllowanceStore.encodePlan(p)))
        assertEquals(AllowancePlan(), AllowanceStore.decodePlan(null))
        assertEquals(AllowancePlan(), AllowanceStore.decodePlan("{garbage"))
        // Partial JSON (older version) fills defaults; auto-pause stays off.
        val partial = AllowanceStore.decodePlan("""{"enabled":true,"capBytes":5}""")
        assertTrue(partial.enabled)
        assertEquals(AutoPauseMode.OFF, partial.autoPause)
        assertEquals(AllowancePlan.DEFAULT_THRESHOLDS, partial.thresholds)
        // An unknown enum value from a newer version falls back to the default (OFF).
        assertEquals(AutoPauseMode.OFF, AllowanceStore.decodePlan("""{"autoPause":"ALL_DEVICES","extra":1}""").autoPause)
    }

    @Test
    fun snapshotRoundTripAndCorruption() {
        val t = AllowanceTracker()
        val now = ZonedDateTime.parse("2026-12-10T10:00Z").toInstant().toEpochMilli()
        t.record(gb, 2 * gb, now, ZoneId.of("UTC"))
        t.evaluate(AllowancePlan(enabled = true, capBytes = 4 * gb), now, ZoneId.of("UTC"))
        val snap = t.snapshot()
        assertEquals(snap, AllowanceStore.decodeSnapshot(AllowanceStore.encodeSnapshot(snap)))
        assertEquals(listOf(50, 75), snap.fired)
        assertEquals(AllowanceSnapshot(), AllowanceStore.decodeSnapshot("not json"))
        assertEquals(AllowanceSnapshot(), AllowanceStore.decodeSnapshot(""))
    }

    @Test
    fun oldDeviceProfilesMigrateWithCycleCapOff() {
        // A profiles file written before cycleCapMb existed.
        val file = File(tmp.root, "device_profiles.json")
        file.writeText(
            """[{"address":"192.168.49.10","name":"TV","dailyCapMb":500},""" +
                """{"address":"192.168.49.11","blocked":true,"speedLimitKbps":1000}]""",
        )
        val loaded = JsonDeviceProfileStore(file).load()
        assertEquals(0, loaded["192.168.49.10"]?.cycleCapMb)
        assertEquals(500, loaded["192.168.49.10"]?.dailyCapMb)
        assertEquals(true, loaded["192.168.49.11"]?.blocked)

        // Defaults are not written back, so older app versions still read the file.
        val store = JsonDeviceProfileStore(file)
        store.save(loaded.getValue("192.168.49.10").copy(name = "Living room TV"))
        assertFalse(file.readText().contains("cycleCapMb"))
        store.save(DeviceProfile("192.168.49.12", cycleCapMb = 10_240))
        assertEquals(10_240, JsonDeviceProfileStore(file).load()["192.168.49.12"]?.cycleCapMb)

        // The service intent payload decodes old JSON too.
        assertEquals(0, TetherXService.decodeDeviceProfile("""{"address":"1.2.3.4","dailyCapMb":5}""")?.cycleCapMb)
    }

    @Test
    fun policyChecksCycleCapLikeDailyCap() {
        val mb = ProxyPolicyEngine.BYTES_PER_MB
        val profiles = mapOf(
            "192.168.49.2" to DeviceProfile("192.168.49.2", cycleCapMb = 100),
            "192.168.49.3" to DeviceProfile("192.168.49.3", dailyCapMb = 10, cycleCapMb = 100),
            "192.168.49.4" to DeviceProfile("192.168.49.4", cycleCapMb = -5),
        )
        val cycle = mapOf("192.168.49.2" to 100 * mb, "192.168.49.3" to 100 * mb, "192.168.49.4" to 1_000 * mb)
        val today = mapOf("192.168.49.3" to 10 * mb)
        val engine = ProxyPolicyEngine(
            profiles = { profiles },
            todayBytes = { today[it] ?: 0L },
            adBlockEnabled = { false },
            blocklist = HostBlocklist.of(emptyList()),
            cycleBytes = { cycle[it] ?: 0L },
        )
        assertEquals(PolicyDecision.CYCLE_CAP_REACHED, engine.decide("192.168.49.2", "example.com"))
        assertEquals("daily cap checked first", PolicyDecision.CAP_REACHED, engine.decide("192.168.49.3", null))
        assertEquals("negative = off", PolicyDecision.ALLOW, engine.decide("192.168.49.4", null))
        assertTrue(PolicyDecision.CYCLE_CAP_REACHED.refusesDevice)
        assertFalse(PolicyDecision.BLOCK_HOST.refusesDevice)
        val under = ProxyPolicyEngine({ profiles }, { 0L }, { false }, HostBlocklist.of(emptyList()), { 100 * mb - 1 })
        assertEquals(PolicyDecision.ALLOW, under.decide("192.168.49.2", null))
        // Existing call sites without cycleBytes never hit a cycle cap.
        val legacy = ProxyPolicyEngine({ profiles }, { 0L }, { false }, HostBlocklist.of(emptyList()))
        assertEquals(PolicyDecision.ALLOW, legacy.decide("192.168.49.2", null))
    }

    @Test
    fun usageStoreBytesSinceCycleStart() {
        val utc = ZoneId.of("UTC")
        var now = ZonedDateTime.parse("2026-12-10T12:00Z").toInstant().toEpochMilli()
        val store = FileUsageHistoryStore(File(tmp.root, "u.json"), zoneProvider = { utc }, nowMs = { now })
        val day = 24L * 3600 * 1000
        store.record("192.168.49.2", 100, 50, now - 15 * day) // Nov 25: previous cycle
        store.record("192.168.49.2", 10, 5, now - 9 * day) // Dec 1
        store.record("192.168.49.2", 20, 0, now) // Dec 10
        store.record("192.168.49.3", 999, 0, now)
        assertEquals(35L, store.bytesSince("192.168.49.2", "2026-12-01"))
        assertEquals(185L, store.bytesSince("192.168.49.2", "2026-11-01"))
        assertEquals(0L, store.bytesSince("192.168.49.9", "2026-12-01"))
        now += day
        assertEquals(35L, store.bytesSince("192.168.49.2", "2026-12-01"))
    }
}
