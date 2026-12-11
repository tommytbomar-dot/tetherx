package dev.tetherx.app.data

import dev.tetherx.app.service.DeviceProfile
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

class JsonDeviceProfileStoreTest {
    @get:Rule val tmp = TemporaryFolder()

    private fun file() = File(tmp.root, "profiles.json")

    @Test
    fun emptyWhenNoFile() {
        assertTrue(JsonDeviceProfileStore(file()).load().isEmpty())
    }

    @Test
    fun saveReplaceRemoveAndReload() {
        val store = JsonDeviceProfileStore(file())
        store.save(DeviceProfile("192.168.49.10", name = "TV"))
        store.save(DeviceProfile("192.168.49.11", name = "Laptop", dailyCapMb = 500))
        store.save(DeviceProfile("192.168.49.10", name = "Living room TV", blocked = true))

        val reloaded = JsonDeviceProfileStore(file()).load()
        assertEquals(2, reloaded.size)
        assertEquals("Living room TV", reloaded["192.168.49.10"]?.name)
        assertEquals(true, reloaded["192.168.49.10"]?.blocked)
        assertEquals(500, reloaded["192.168.49.11"]?.dailyCapMb)

        store.remove("192.168.49.10")
        store.remove("10.0.0.1") // unknown: no-op
        assertEquals(setOf("192.168.49.11"), JsonDeviceProfileStore(file()).load().keys)
    }

    @Test
    fun blankAddressIgnored() {
        val store = JsonDeviceProfileStore(file())
        store.save(DeviceProfile(""))
        assertTrue(store.load().isEmpty())
    }

    @Test
    fun corruptFileLoadsEmptyAndRecovers() {
        file().writeText("{not json")
        val store = JsonDeviceProfileStore(file())
        assertTrue(store.load().isEmpty())
        store.save(DeviceProfile("192.168.49.12", name = "Phone"))
        assertEquals("Phone", JsonDeviceProfileStore(file()).load()["192.168.49.12"]?.name)
    }
}
