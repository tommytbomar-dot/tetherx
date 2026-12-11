package dev.tetherx.app.data

import android.util.Log
import java.io.File

/**
 * Minimal crash-safe text file: writes go to `<name>.tmp` then rename over the target, so a
 * crash mid-write leaves the previous version intact. Pure java.io (works in JVM unit tests,
 * unlike android.util.AtomicFile). Never throws.
 */
internal class AtomicJsonFile(val file: File) {

    fun read(): String? = runCatching {
        if (file.isFile) file.readText(Charsets.UTF_8) else null
    }.getOrElse {
        logW("read failed: ${file.name}", it)
        null
    }

    // Writers for the same file are serialized (one shared `.tmp`): without this, two threads
    // flushing at once could rename each other's temp file and then delete the real file.
    fun write(text: String): Boolean = runCatching {
        synchronized(lockFor(file)) {
            file.parentFile?.mkdirs()
            val tmp = File(file.parentFile, file.name + ".tmp")
            tmp.writeText(text, Charsets.UTF_8)
            if (!tmp.renameTo(file)) {
                // Some filesystems refuse rename-over; fall back to delete + rename, but never
                // delete the target unless our temp file is really there to replace it.
                if (!tmp.isFile) error("temp file missing")
                file.delete()
                if (!tmp.renameTo(file)) error("rename failed")
            }
        }
        true
    }.getOrElse {
        logW("write failed: ${file.name}", it)
        false
    }

    companion object {
        private const val TAG = "TetherX.Store"
        private val locks = java.util.concurrent.ConcurrentHashMap<String, Any>()

        private fun lockFor(f: File): Any = locks.getOrPut(f.absolutePath) { Any() }

        internal fun logW(msg: String, t: Throwable? = null) {
            // android.util.Log is a stub in JVM unit tests; never let logging throw.
            runCatching { Log.w(TAG, msg, t) }
        }
    }
}
