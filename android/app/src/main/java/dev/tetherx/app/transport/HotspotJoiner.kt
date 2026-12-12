package dev.tetherx.app.transport

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.wifi.WifiManager
import android.net.wifi.WifiNetworkSpecifier
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.util.Log
import androidx.core.content.ContextCompat
import java.net.Inet4Address

/**
 * The laptop's hotspot (e.g. NetworkManager "LaptopTV"), entered once. Blank SSID = feature off.
 * [bssid] comes from the companion-device association: Wi-Fi checks the association against the
 * request's BSSID, so silent approval needs it (and a laptop AP MAC that never changes).
 */
data class LaptopHotspotConfig(val ssid: String = "", val passphrase: String = "", val bssid: String = "") {
    val configured: Boolean get() = ssid.isNotBlank()

    companion object {
        private const val PREFS = "tetherx_laptop_hotspot"
        private const val KEY_SSID = "ssid"
        private const val KEY_PSK = "psk"
        private const val KEY_BSSID = "bssid"
        private val BSSID_RE = Regex("^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$")

        fun load(context: Context): LaptopHotspotConfig = runCatching {
            val p = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            LaptopHotspotConfig(
                p.getString(KEY_SSID, "").orEmpty(),
                p.getString(KEY_PSK, "").orEmpty(),
                p.getString(KEY_BSSID, "").orEmpty(),
            )
        }.getOrDefault(LaptopHotspotConfig())

        fun save(context: Context, config: LaptopHotspotConfig) {
            runCatching {
                context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit()
                    .putString(KEY_SSID, config.ssid.trim())
                    .putString(KEY_PSK, config.passphrase)
                    .putString(KEY_BSSID, normalizeBssid(config.bssid))
                    .apply()
            }
        }

        /** Lower-case aa:bb:cc:dd:ee:ff, or "" if not a unicast MAC. */
        fun normalizeBssid(raw: String?): String {
            val b = raw.orEmpty().trim().lowercase()
            if (!BSSID_RE.matches(b) || b == "00:00:00:00:00:00" || b == "ff:ff:ff:ff:ff:ff") return ""
            return b
        }

        /** WPA2 passphrase rules (8..63 chars) or blank for an open network. */
        fun isValid(ssid: String, passphrase: String): Boolean =
            ssid.isNotBlank() && ssid.toByteArray().size <= 32 &&
                (passphrase.isEmpty() || passphrase.length in 8..63)
    }
}

/** Joiner status for the UI / notification. [ip] is the phone's IPv4 on the laptop hotspot. */
data class HotspotJoinStatus(
    val phase: HotspotJoinPolicy.Phase = HotspotJoinPolicy.Phase.IDLE,
    val ssid: String = "",
    val ip: String = "",
    val network: Network? = null,
    val failures: Int = 0,
) {
    fun label(): String = when (phase) {
        HotspotJoinPolicy.Phase.IDLE -> ""
        HotspotJoinPolicy.Phase.REQUESTING -> "Joining $ssid…"
        HotspotJoinPolicy.Phase.JOINED -> if (ip.isNotBlank()) "On $ssid · $ip" else "On $ssid"
        HotspotJoinPolicy.Phase.BACKOFF -> "$ssid not found, retrying (attempt ${failures + 1})"
        HotspotJoinPolicy.Phase.WIFI_OFF -> "Wi-Fi is off: turn it on to reach $ssid"
        HotspotJoinPolicy.Phase.YIELDED -> "Using your other Wi-Fi; will join $ssid when it is free"
    }
}

/**
 * Keeps the phone on the laptop's hotspot while the PC bridge is on, with no user action.
 *
 * Uses a local-only [WifiNetworkSpecifier] request from the foreground service: the resulting
 * network never becomes the default (no INTERNET capability), so the phone's own apps stay on
 * cellular. The first request shows the system "connect to device" dialog unless the app has a
 * CompanionDeviceManager association for the hotspot's BSSID (made once from MainActivity), in
 * which case Wi-Fi approves it silently. Releasing the request ([stop]) hands Wi-Fi back to the
 * user's normal auto-join, so nothing is held while the bridge is off.
 *
 * Main-thread only: every callback is posted to the main looper.
 */
class HotspotJoiner(
    context: Context,
    private val onStatus: (HotspotJoinStatus) -> Unit,
) {
    private val appContext = context.applicationContext
    private val handler = Handler(Looper.getMainLooper())
    private val cm = appContext.getSystemService(ConnectivityManager::class.java)
    private val wifi = appContext.getSystemService(WifiManager::class.java)
    private val policy = HotspotJoinPolicy()
    private var config = LaptopHotspotConfig()
    private var callback: ConnectivityManager.NetworkCallback? = null
    /** Bumped per request so callbacks of a released request are ignored. */
    private var generation = 0
    private var joinedNetwork: Network? = null
    private var joinedIp = ""
    private var receiverRegistered = false

    private val retryRunnable = Runnable { apply(policy.onRetry(conditions())) }

    private val wifiStateReceiver = object : BroadcastReceiver() {
        override fun onReceive(ctx: Context?, intent: Intent?) {
            apply(policy.onConditionsChanged(conditions()))
        }
    }

    val status: HotspotJoinStatus get() = currentStatus()

    fun start(newConfig: LaptopHotspotConfig) {
        if (!newConfig.configured || Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
            stop()
            return
        }
        if (policy.enabled && newConfig == config) return
        if (policy.enabled) apply(policy.stop())
        config = newConfig
        registerWifiStateReceiver()
        apply(policy.start(conditions()))
    }

    fun stop() {
        apply(policy.stop())
        unregisterWifiStateReceiver()
    }

    private fun apply(step: HotspotJoinPolicy.Step) {
        handler.removeCallbacks(retryRunnable)
        if (step.release) releaseRequest()
        if (step.request) fileRequest()
        step.retryAfterMs?.let { handler.postDelayed(retryRunnable, it) }
        publish()
    }

    private fun fileRequest() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return
        val gen = ++generation
        val spec = WifiNetworkSpecifier.Builder().setSsid(config.ssid).apply {
            // WPA2-PSK on purpose: a WPA2/WPA3 transition-mode AP matches, and PSK avoids the
            // SAE "wrong password" failures seen on this phone.
            if (config.passphrase.isNotEmpty()) setWpa2Passphrase(config.passphrase)
            // Exact BSSID: the companion association is matched against it (no dialog), and a
            // single-AP request connects without waiting for periodic scans (paused screen-off).
            LaptopHotspotConfig.normalizeBssid(config.bssid).takeIf { it.isNotEmpty() }?.let {
                runCatching { setBssid(android.net.MacAddress.fromString(it)) }
            }
        }.build()
        val request = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
            .removeCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .setNetworkSpecifier(spec)
            .build()
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) = post(gen) {
                joinedNetwork = network
                joinedIp = ipv4Of(cm?.getLinkProperties(network))
                apply(policy.onJoined())
            }

            override fun onLinkPropertiesChanged(network: Network, lp: LinkProperties) = post(gen) {
                if (network == joinedNetwork) {
                    val ip = ipv4Of(lp)
                    if (ip != joinedIp) {
                        joinedIp = ip
                        publish()
                    }
                }
            }

            override fun onLost(network: Network) = post(gen) { apply(policy.onFailed()) }

            override fun onUnavailable() = post(gen) { apply(policy.onFailed()) }
        }
        callback = cb
        runCatching { cm!!.requestNetwork(request, cb, ATTEMPT_TIMEOUT_MS) }.onFailure {
            Log.w(TAG, "hotspot request failed", it)
            callback = null
            handler.post { if (gen == generation) apply(policy.onFailed()) }
        }
    }

    private fun releaseRequest() {
        generation++
        joinedNetwork = null
        joinedIp = ""
        val cb = callback ?: return
        callback = null
        runCatching { cm?.unregisterNetworkCallback(cb) }
    }

    private fun post(gen: Int, block: () -> Unit) {
        handler.post { if (gen == generation) block() }
    }

    private fun conditions(): HotspotJoinPolicy.Conditions = HotspotJoinPolicy.Conditions(
        wifiEnabled = runCatching { wifi?.isWifiEnabled == true }.getOrDefault(true),
        userOnOtherInternetWifi = userOnOtherInternetWifi(),
        staConcurrencySupported = Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
            runCatching { wifi?.isStaConcurrencyForLocalOnlyConnectionsSupported == true }.getOrDefault(false),
    )

    /** Primary Wi-Fi is a validated internet network that isn't ours (the laptop gives no route). */
    private fun userOnOtherInternetWifi(): Boolean = runCatching {
        @Suppress("DEPRECATION")
        cm!!.allNetworks.any { net ->
            if (net == joinedNetwork) return@any false
            val caps = cm.getNetworkCapabilities(net) ?: return@any false
            caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) &&
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) &&
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
        }
    }.getOrDefault(false)

    private fun registerWifiStateReceiver() {
        if (receiverRegistered) return
        val filter = IntentFilter(WifiManager.WIFI_STATE_CHANGED_ACTION)
        receiverRegistered = runCatching {
            ContextCompat.registerReceiver(appContext, wifiStateReceiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
            true
        }.getOrDefault(false)
    }

    private fun unregisterWifiStateReceiver() {
        if (!receiverRegistered) return
        receiverRegistered = false
        runCatching { appContext.unregisterReceiver(wifiStateReceiver) }
    }

    private fun currentStatus() = HotspotJoinStatus(
        phase = policy.phase,
        ssid = config.ssid,
        ip = joinedIp,
        network = joinedNetwork,
        failures = policy.failures,
    )

    private fun publish() {
        runCatching { onStatus(currentStatus()) }.onFailure { Log.w(TAG, "status listener failed", it) }
    }

    companion object {
        private const val TAG = "TetherX.HotspotJoin"

        /** Per-attempt limit; the platform reports onUnavailable after it, then backoff applies. */
        const val ATTEMPT_TIMEOUT_MS = 30_000

        internal fun ipv4Of(lp: LinkProperties?): String =
            lp?.linkAddresses.orEmpty()
                .mapNotNull { (it.address as? Inet4Address)?.hostAddress }
                .firstOrNull { WifiDirectController.isUsableStationIpv4(it) }
                .orEmpty()
    }
}
