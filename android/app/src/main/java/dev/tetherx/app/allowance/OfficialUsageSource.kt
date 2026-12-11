package dev.tetherx.app.allowance

import android.app.usage.NetworkStats
import android.app.usage.NetworkStatsManager
import android.content.Context
import android.net.ConnectivityManager
import android.os.Process

/** Android's own count of TetherX's mobile bytes in a time range; null when unavailable. */
fun interface OfficialUsageSource {
    /** BLOCKING (may take seconds): call only from a background scheduler thread. */
    fun queryBytes(startMs: Long, endMs: Long): Long?
}

/**
 * [OfficialUsageSource] backed by `NetworkStatsManager.queryDetailsForUid` for TetherX's own UID.
 *
 * The proxy and the USB forward engine open every upstream socket themselves, so the kernel
 * charges guest and USB traffic to TetherX's UID; reading one's own UID needs no permission on
 * API 24+ (minSdk is 26). `subscriberId = null` asks for all mobile networks, which is what
 * non-privileged apps get on API 29+. The public API takes the legacy network type at every API
 * level (`ConnectivityManager.TYPE_MOBILE`, numerically equal to
 * `NetworkCapabilities.TRANSPORT_CELLULAR`); the NetworkTemplate overloads are system-only.
 *
 * Any SecurityException / RemoteException / missing service yields null, so the tracker falls back
 * to TetherX's own live counters. Bucket granularity is hours, so this lags the live count.
 */
class NetworkStatsUsageSource(context: Context) : OfficialUsageSource {

    private val appContext = context.applicationContext

    override fun queryBytes(startMs: Long, endMs: Long): Long? {
        if (endMs <= startMs) return null
        val nsm = runCatching { appContext.getSystemService(NetworkStatsManager::class.java) }.getOrNull()
            ?: return null
        val stats: NetworkStats = try {
            nsm.queryDetailsForUid(NETWORK_TYPE_MOBILE, null, startMs, endMs, Process.myUid())
        } catch (_: SecurityException) {
            return null
        } catch (_: Exception) {
            return null
        } ?: return null
        return try {
            val bucket = NetworkStats.Bucket()
            var total = 0L
            while (stats.hasNextBucket()) {
                if (!stats.getNextBucket(bucket)) break
                total += bucket.rxBytes.coerceAtLeast(0L) + bucket.txBytes.coerceAtLeast(0L)
            }
            total
        } catch (_: Exception) {
            null
        } finally {
            runCatching { stats.close() }
        }
    }

    private companion object {
        @Suppress("DEPRECATION")
        const val NETWORK_TYPE_MOBILE = ConnectivityManager.TYPE_MOBILE
    }
}
