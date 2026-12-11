package dev.tetherx.app.client

import android.os.Build
import hev.htproxy.TProxyService

/**
 * The only place that touches `hev.htproxy.TProxyService`. That class loads
 * libhev-socks5-tunnel.so in its static initializer, so it is first referenced from
 * [load], which runs only in the `:client` process, on the supervisor thread, on API 29+.
 */
internal object HevNative {

    /** Native library loaded and natives registered. */
    @Volatile
    var loaded: Boolean = false
        private set

    /**
     * hev was started at least once in this process. Its globals were not audited for a
     * second start (research gap), so a process with this set is exited instead of reused.
     */
    @Volatile
    var usedInThisProcess: Boolean = false
        private set

    /** Loads the library. False on API < 29 or when the device can't load it. Never throws. */
    fun load(): Boolean {
        if (loaded) return true
        if (Build.VERSION.SDK_INT < 29) return false
        return try {
            TProxyService.TProxyIsRunning() // Triggers class init -> System.loadLibrary.
            loaded = true
            true
        } catch (_: Throwable) { // UnsatisfiedLinkError, ExceptionInInitializerError, NoClassDefFoundError.
            false
        }
    }

    /** Returns at once; hev runs on its own pthread. The caller keeps [tunFd] open until after [stop]. */
    fun start(configPath: String, tunFd: Int): Boolean {
        if (!loaded) return false
        usedInThisProcess = true
        return TProxyService.TProxyStartService(configPath, tunFd)
    }

    fun isRunning(): Boolean = loaded && runCatching { TProxyService.TProxyIsRunning() }.getOrDefault(false)

    /** Blocks until hev's thread has exited. Never call on the main thread. */
    fun stop() {
        if (loaded) runCatching { TProxyService.TProxyStopService() }
    }

    /** {txPackets, txBytes, rxPackets, rxBytes}: tx = read from the TUN (upload), rx = written to it (download). */
    fun stats(): LongArray? =
        if (loaded) runCatching { TProxyService.TProxyGetStats() }.getOrNull()?.takeIf { it.size >= 4 } else null
}
