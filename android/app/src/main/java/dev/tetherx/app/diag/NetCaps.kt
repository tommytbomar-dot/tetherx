package dev.tetherx.app.diag

/**
 * Values of the android.net.NetworkCapabilities constants Doctor reads. They are frozen public
 * API; mirroring them keeps the mapping below free of Android classes so it runs on the JVM.
 */
object NetCap {
    const val TRANSPORT_CELLULAR = 0
    const val TRANSPORT_WIFI = 1
    const val TRANSPORT_BLUETOOTH = 2
    const val TRANSPORT_ETHERNET = 3
    const val TRANSPORT_VPN = 4
    const val TRANSPORT_USB = 8

    const val NOT_METERED = 11
    const val INTERNET = 12
    const val NOT_VPN = 15
    const val VALIDATED = 16
    const val CAPTIVE_PORTAL = 17
    const val NOT_ROAMING = 18
    const val NOT_SUSPENDED = 21
}

/** The two NetworkCapabilities queries Doctor needs. Android wraps the real object; tests fake it. */
interface CapsReader {
    fun hasCapability(capability: Int): Boolean
    fun hasTransport(transport: Int): Boolean
}

/** Facts from LinkProperties, captured from onLinkPropertiesChanged arguments. */
data class LinkInfo(
    val hasIpv4: Boolean = false,
    val hasGlobalIpv6: Boolean = false,
    /** Carrier publishes a NAT64 prefix: IPv6-only with 464XLAT (CLAT) providing IPv4. */
    val nat64: Boolean = false,
    /** Private DNS in "hostname" (strict) mode. */
    val privateDnsStrict: Boolean = false,
)

/** Pure snapshot of one network as Doctor sees it. */
data class UpstreamSnapshot(
    val transport: String,
    val hasInternet: Boolean,
    val validated: Boolean,
    val captivePortal: Boolean,
    val notSuspended: Boolean,
    val roaming: Boolean,
    val metered: Boolean,
    val blocked: Boolean = false,
    val link: LinkInfo? = null,
) {
    val isVpn: Boolean get() = transport == TRANSPORT_VPN
    val displayName: String
        get() = when (transport) {
            TRANSPORT_CELL -> "mobile data"
            TRANSPORT_WIFI -> "Wi-Fi"
            TRANSPORT_ETHERNET -> "Ethernet"
            TRANSPORT_VPN -> "VPN"
            else -> "network"
        }

    /** Short technical line, e.g. "cellular · validated · metered · IPv4+IPv6 · 464XLAT". */
    fun describe(): String = buildList {
        add(transport)
        add(if (validated) "validated" else "not validated")
        if (captivePortal) add("captive portal")
        if (!notSuspended) add("suspended")
        if (blocked) add("blocked")
        if (roaming) add("roaming")
        if (metered) add("metered")
        link?.let { l ->
            val fam = listOfNotNull("IPv4".takeIf { l.hasIpv4 }, "IPv6".takeIf { l.hasGlobalIpv6 })
            if (fam.isNotEmpty()) add(fam.joinToString("+"))
            if (l.nat64) add("464XLAT")
            if (l.privateDnsStrict) add("private DNS")
        }
    }.joinToString(" · ")

    /** Stable key for "did anything that matters change?" (signal-strength churn maps to the same key). */
    fun transitionKey(): String =
        "$transport/${hasInternet}/${validated}/${captivePortal}/${notSuspended}/${blocked}"

    companion object {
        const val TRANSPORT_CELL = "cellular"
        const val TRANSPORT_WIFI = "wifi"
        const val TRANSPORT_ETHERNET = "ethernet"
        const val TRANSPORT_VPN = "vpn"
        const val TRANSPORT_OTHER = "other"

        /** The NetworkCapabilities adapter: the only place capability bits become meaning. */
        fun fromCaps(caps: CapsReader, blocked: Boolean = false, link: LinkInfo? = null): UpstreamSnapshot {
            val transport = when {
                // A VPN reports its underlying transports too, so check it first.
                caps.hasTransport(NetCap.TRANSPORT_VPN) || !caps.hasCapability(NetCap.NOT_VPN) -> TRANSPORT_VPN
                caps.hasTransport(NetCap.TRANSPORT_CELLULAR) -> TRANSPORT_CELL
                caps.hasTransport(NetCap.TRANSPORT_WIFI) -> TRANSPORT_WIFI
                caps.hasTransport(NetCap.TRANSPORT_ETHERNET) || caps.hasTransport(NetCap.TRANSPORT_USB) -> TRANSPORT_ETHERNET
                else -> TRANSPORT_OTHER
            }
            return UpstreamSnapshot(
                transport = transport,
                hasInternet = caps.hasCapability(NetCap.INTERNET),
                validated = caps.hasCapability(NetCap.VALIDATED),
                captivePortal = caps.hasCapability(NetCap.CAPTIVE_PORTAL),
                notSuspended = caps.hasCapability(NetCap.NOT_SUSPENDED),
                roaming = !caps.hasCapability(NetCap.NOT_ROAMING),
                metered = !caps.hasCapability(NetCap.NOT_METERED),
                blocked = blocked,
                link = link,
            )
        }
    }
}

/** What the phone-data row is judged on. */
data class PhoneDataInputs(
    /** Best cellular network with INTERNET (validated first), if any. */
    val cellular: UpstreamSnapshot?,
    /** The app's default network, if any. */
    val default: UpstreamSnapshot?,
    /** Hotspot / PC wireless bridge share mobile data only, so Wi-Fi can't stand in for it. */
    val cellularRequired: Boolean,
    /** False until the network callbacks have delivered their first state. */
    val ready: Boolean = true,
) {
    /**
     * The network TetherX sends traffic through, mirroring TetherXService's selection:
     * cellular only while hotspot/wireless sharing is on, else validated first, then the default.
     */
    fun upstream(): UpstreamSnapshot? {
        if (cellularRequired) return cellular
        val def = default?.takeIf { !it.isVpn }
        return listOfNotNull(def, cellular).firstOrNull { it.validated } ?: def ?: cellular
    }
}
