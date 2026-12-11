package dev.tetherx.app.data

import android.content.Context
import dev.tetherx.app.service.DeviceProfile
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.Json
import java.io.File

/**
 * [DeviceProfileStore] backed by one JSON file (a list of [DeviceProfile]) written atomically.
 * The whole map is cached in memory; every mutation rewrites the (tiny) file.
 */
class JsonDeviceProfileStore(file: File) : DeviceProfileStore {

    constructor(context: Context) : this(File(context.applicationContext.filesDir, FILE_NAME))

    private val store = AtomicJsonFile(file)
    private val lock = Any()
    private var cache: Map<String, DeviceProfile>? = null

    override fun load(): Map<String, DeviceProfile> = synchronized(lock) { loadLocked() }

    override fun save(p: DeviceProfile) {
        if (p.address.isBlank()) return
        synchronized(lock) {
            val next = loadLocked() + (p.address to p)
            cache = next
            persistLocked(next)
        }
    }

    override fun remove(address: String) {
        synchronized(lock) {
            val cur = loadLocked()
            if (address !in cur) return
            val next = cur - address
            cache = next
            persistLocked(next)
        }
    }

    private fun loadLocked(): Map<String, DeviceProfile> {
        cache?.let { return it }
        val text = store.read()
        val parsed = if (text.isNullOrBlank()) {
            emptyMap()
        } else {
            runCatching {
                json.decodeFromString(LIST, text)
                    .filter { it.address.isNotBlank() }
                    .associateBy { it.address }
            }.getOrElse {
                AtomicJsonFile.logW("corrupt device profiles; starting empty", it)
                emptyMap()
            }
        }
        cache = parsed
        return parsed
    }

    private fun persistLocked(map: Map<String, DeviceProfile>) {
        store.write(json.encodeToString(LIST, map.values.sortedBy { it.address }))
    }

    companion object {
        const val FILE_NAME = "device_profiles.json"
        private val LIST = ListSerializer(DeviceProfile.serializer())
        private val json = Json { ignoreUnknownKeys = true }
    }
}
