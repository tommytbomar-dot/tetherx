package dev.tetherx.app.diag

import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import java.net.Inet4Address
import java.net.Inet6Address
import java.util.concurrent.ConcurrentHashMap

/** [CapsReader] over a real NetworkCapabilities. */
class AndroidCapsReader(private val caps: NetworkCapabilities) : CapsReader {
    override fun hasCapability(capability: Int): Boolean = caps.hasCapability(capability)
    override fun hasTransport(transport: Int): Boolean = caps.hasTransport(transport)
}

/**
 * Watches the cellular network(s) and the app's default network for the Doctor's phone-data
 * row and the self-heal debouncer. Registered once per process. Callbacks use only the
 * arguments they are given (no synchronous ConnectivityManager getters, which race inside
 * callbacks) and do constant work, because capability updates arrive on every signal change.
 */
class UpstreamMonitor(
    private val cm: ConnectivityManager,
    private val onTransition: (String) -> Unit,
) {
    private class Entry {
        @Volatile var caps: UpstreamSnapshot? = null
        @Volatile var blocked: Boolean = false
        @Volatile var link: LinkInfo? = null

        fun snapshot(): UpstreamSnapshot? = caps?.copy(blocked = blocked, link = link)
    }

    private val cellular = ConcurrentHashMap<Network, Entry>()
    @Volatile private var defaultNetwork: Network? = null
    private val defaultEntry = ConcurrentHashMap<Network, Entry>()
    @Volatile private var lastKey: String = ""
    @Volatile var ready: Boolean = false
        private set

    private inner class Callback(private val isDefault: Boolean) : ConnectivityManager.NetworkCallback() {
        private fun entry(network: Network): Entry {
            if (isDefault) {
                if (defaultNetwork != network) {
                    defaultEntry.clear()
                    defaultNetwork = network
                }
                return defaultEntry.getOrPut(network) { Entry() }
            }
            return cellular.getOrPut(network) { Entry() }
        }

        override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
            entry(network).caps = UpstreamSnapshot.fromCaps(AndroidCapsReader(networkCapabilities))
            changed()
        }

        override fun onBlockedStatusChanged(network: Network, blocked: Boolean) {
            entry(network).blocked = blocked
            changed()
        }

        override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
            entry(network).link = linkInfo(linkProperties)
            changed()
        }

        override fun onLost(network: Network) {
            if (isDefault) {
                if (defaultNetwork == network) {
                    defaultNetwork = null
                    defaultEntry.clear()
                }
            } else {
                cellular.remove(network)
            }
            changed()
        }
    }

    private val cellularCallback = Callback(isDefault = false)
    private val defaultCallback = Callback(isDefault = true)

    fun start() {
        runCatching {
            val req = NetworkRequest.Builder()
                .addTransportType(NetworkCapabilities.TRANSPORT_CELLULAR)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .build()
            cm.registerNetworkCallback(req, cellularCallback)
        }.onFailure { DiagLog.w(TAG, "cellular callback not registered", it) }
        runCatching { cm.registerDefaultNetworkCallback(defaultCallback) }
            .onFailure { DiagLog.w(TAG, "default callback not registered", it) }
    }

    /** Best cellular (validated first), default network, and the Network objects to probe through. */
    fun snapshot(): Snapshot {
        val cell = cellular.entries
            .mapNotNull { (n, e) -> e.snapshot()?.let { n to it } }
            .sortedByDescending { (_, s) -> (if (s.validated) 2 else 0) + (if (s.notSuspended) 1 else 0) }
            .firstOrNull()
        val defNet = defaultNetwork
        val def = defNet?.let { n -> defaultEntry[n]?.snapshot()?.let { n to it } }
        return Snapshot(cell?.first, cell?.second, def?.first, def?.second, ready)
    }

    data class Snapshot(
        val cellularNetwork: Network?,
        val cellular: UpstreamSnapshot?,
        val defaultNetwork: Network?,
        val default: UpstreamSnapshot?,
        val ready: Boolean,
    ) {
        fun inputs(cellularRequired: Boolean) = PhoneDataInputs(cellular, default, cellularRequired, ready)

        /** The Network matching [PhoneDataInputs.upstream], for binding probe sockets. */
        fun upstreamNetwork(cellularRequired: Boolean): Network? {
            val up = inputs(cellularRequired).upstream() ?: return null
            return if (up === cellular) cellularNetwork else defaultNetwork
        }
    }

    private fun changed() {
        ready = true
        val s = snapshot()
        val key = "cell=${s.cellular?.transitionKey() ?: "none"} def=${s.default?.transitionKey() ?: "none"}"
        if (key == lastKey) return
        lastKey = key
        onTransition(
            "upstream: cellular " + (s.cellular?.describe() ?: "none") + "; default " + (s.default?.describe() ?: "none"),
        )
    }

    private fun linkInfo(lp: LinkProperties): LinkInfo {
        val addrs = lp.linkAddresses.map { it.address }
        return LinkInfo(
            hasIpv4 = addrs.any { it is Inet4Address },
            hasGlobalIpv6 = addrs.any { it is Inet6Address && !it.isLinkLocalAddress && !it.isSiteLocalAddress && !it.isLoopbackAddress && (it.address[0].toInt() and 0xFE) != 0xFC },
            nat64 = Build.VERSION.SDK_INT >= 30 && lp.nat64Prefix != null,
            privateDnsStrict = Build.VERSION.SDK_INT >= 28 && lp.privateDnsServerName != null,
        )
    }

    companion object {
        private const val TAG = "TxDoctor"
    }
}
