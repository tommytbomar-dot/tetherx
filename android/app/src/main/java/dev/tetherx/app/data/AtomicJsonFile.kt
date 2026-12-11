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

    fun write(text: String): Boolean = runCatching {
        file.parentFile?.mkdirs()
        val tmp = File(file.parentFile, file.name + ".tmp")
        tmp.writeText(text, Charsets.UTF_8)
        if (!tmp.renameTo(file)) {
            // Some filesystems refuse rename-over; fall back to delete + rename.
            file.delete()
            if (!tmp.renameTo(file)) error("rename failed")
        }
        true
    }.getOrElse {
        logW("write failed: ${file.name}", it)
        false
    }

    companion object {
        private const val TAG = "TetherX.Store"

        internal fun logW(msg: String, t: Throwable? = null) {
            // android.util.Log is a stub in JVM unit tests; never let logging throw.
            runCatching { Log.w(TAG, msg, t) }
        }
    }
}
