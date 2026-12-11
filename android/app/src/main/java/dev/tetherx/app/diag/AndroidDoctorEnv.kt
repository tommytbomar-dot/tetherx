package dev.tetherx.app.diag

import android.content.Context
import android.net.Network
import android.os.PowerManager
import dev.tetherx.app.service.ServiceState
import dev.tetherx.app.service.TetherXService
import kotlinx.coroutines.delay
import java.io.IOException
import java.net.ConnectException
import java.net.HttpURLConnection
import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.NoRouteToHostException
import java.net.Socket
import java.net.SocketTimeoutException
import java.net.URL
import java.net.UnknownHostException
import java.util.concurrent.ExecutorService
import java.util.concurrent.RejectedExecutionException
import javax.net.ssl.SSLException

/**
 * Real [DoctorEnv]. Every blocking probe runs on the bounded Doctor pool via [runWithDeadline]
 * with short timeouts, bound to the same upstream network TetherX uses (so a TetherX VPN or
 * Wi-Fi can't mask a dead mobile connection). Nothing here touches the service's locks.
 */
class AndroidDoctorEnv(
    private val context: Context,
    private val monitor: UpstreamMonitor?,
    private val pool: ExecutorService,
) : DoctorEnv {

    private val state: ServiceState = TetherXService.stateFlow.value
    private val cellularRequired = state.running && (state.wifiDirectHotspotEnabled || state.wirelessEnabled)

    override fun nowMs(): Long = System.currentTimeMillis()

    override suspend fun phoneData(): PhoneDataInputs {
        val m = monitor ?: return PhoneDataInputs(null, null, cellularRequired, ready = false)
        // Callbacks arrive within milliseconds of registration; with no network at all they
        // never arrive, which after this wait means "no network", not "unknown".
        var waited = 0
        while (!m.ready && waited < 1_500) {
            delay(100)
            waited += 100
        }
        return m.snapshot().inputs(cellularRequired).copy(ready = true)
    }

    override fun serviceState(): ServiceState = state

    override fun heartbeatAgeMs(): Long? = DiagnosticsHub.heartbeatAgeMs()

    override fun batteryExempt(): Boolean = runCatching {
        context.getSystemService(PowerManager::class.java)?.isIgnoringBatteryOptimizations(context.packageName) == true
    }.getOrDefault(false)

    override fun context(): DoctorContext = DiagnosticsHub.doctorContext()

    private fun network(): Network? = monitor?.snapshot()?.upstreamNetwork(cellularRequired)

    override suspend fun httpsProbe(): HttpsOutcome {
        val net = network() ?: return HttpsOutcome(false, error = ProbeError.NO_NETWORK)
        var last = HttpsOutcome(false, error = ProbeError.OTHER)
        for ((url, expect) in ENDPOINTS) {
            val r = runWithDeadline(pool, 7_000L) { httpsOnce(net, url, expect) }
            last = when {
                r == null -> HttpsOutcome(false, error = ProbeError.TIMEOUT, endpoint = host(url))
                r.isFailure -> HttpsOutcome(false, error = errorOf(r.exceptionOrNull()), endpoint = host(url))
                else -> r.getOrThrow()
            }
            if (last.ok || last.error == ProbeError.BUSY) return last
        }
        return last
    }

    private fun httpsOnce(net: Network, url: String, expect: Int): HttpsOutcome {
        val t0 = System.nanoTime()
        val conn = net.openConnection(URL(url)) as HttpURLConnection
        try {
            conn.connectTimeout = 3_000
            conn.readTimeout = 3_000
            conn.instanceFollowRedirects = false
            conn.useCaches = false
            conn.requestMethod = "GET"
            conn.setRequestProperty("Cache-Control", "no-cache")
            val code = conn.responseCode
            val ms = (System.nanoTime() - t0) / 1_000_000L
            // The body is never read: Cloudflare's trace echoes the public IP.
            return when {
                code == expect -> HttpsOutcome(true, code, ms, endpoint = host(url))
                code in 300..399 || (expect == 204 && code == 200) ->
                    HttpsOutcome(false, code, ms, ProbeError.INTERCEPTED, host(url))
                else -> HttpsOutcome(false, code, ms, ProbeError.HTTP, host(url))
            }
        } catch (e: IOException) {
            return HttpsOutcome(false, error = errorOf(e), endpoint = host(url))
        } finally {
            conn.disconnect()
        }
    }

    override suspend fun listenerProbe(httpPort: Int, socksPort: Int): ListenerOutcome {
        val http = runWithDeadline(pool, 2_500L) { acceptsOnLoopback(httpPort) }?.getOrNull() ?: false
        val socks = runWithDeadline(pool, 2_500L) { acceptsOnLoopback(socksPort) }?.getOrNull() ?: false
        return ListenerOutcome(http, socks, httpPort, socksPort)
    }

    private fun acceptsOnLoopback(port: Int): Boolean = runCatching {
        Socket().use { it.connect(InetSocketAddress(InetAddress.getLoopbackAddress(), port), 1_500) }
        true
    }.getOrDefault(false)

    override suspend fun dnsProbe(): List<DnsOutcome> {
        val net = network() ?: return DNS_NAMES.map { DnsOutcome(it, false, error = ProbeError.NO_NETWORK) }
        return DNS_NAMES.map { name ->
            val t0 = System.nanoTime()
            val r = runWithDeadline(pool, 4_000L) { net.getAllByName(name) }
            val ms = (System.nanoTime() - t0) / 1_000_000L
            when {
                r == null -> DnsOutcome(name, false, ms = ms, error = ProbeError.TIMEOUT)
                r.isFailure -> DnsOutcome(name, false, ms = ms, error = errorOf(r.exceptionOrNull()))
                else -> {
                    val addrs = r.getOrThrow().toList()
                    DnsOutcome(
                        name, addrs.isNotEmpty(),
                        v4 = addrs.count { it is Inet4Address },
                        v6 = addrs.count { it is Inet6Address },
                        ms = ms,
                        privateAnswer = addrs.any { isPrivate(it) },
                    )
                }
            }
        }
    }

    override suspend fun ipProbe(): Pair<FamilyOutcome, FamilyOutcome> {
        val net = network() ?: return FamilyOutcome(false, error = ProbeError.NO_NETWORK) to FamilyOutcome(false, error = ProbeError.NO_NETWORK)
        return family(net, V4_TARGETS) to family(net, V6_TARGETS)
    }

    /** TCP connect to literal addresses (no DNS), first success wins. */
    private suspend fun family(net: Network, targets: List<String>): FamilyOutcome {
        var last = FamilyOutcome(false, error = ProbeError.OTHER)
        for (ip in targets) {
            val t0 = System.nanoTime()
            val r = runWithDeadline(pool, 3_500L) {
                val sock = net.socketFactory.createSocket()
                sock.use { it.connect(InetSocketAddress(InetAddress.getByName(ip), 443), 3_000) }
            }
            val ms = (System.nanoTime() - t0) / 1_000_000L
            last = when {
                r == null -> FamilyOutcome(false, ms, ProbeError.TIMEOUT)
                r.isFailure -> FamilyOutcome(false, ms, errorOf(r.exceptionOrNull()))
                else -> return FamilyOutcome(true, ms)
            }
            if (last.error == ProbeError.BUSY) return last
        }
        return last
    }

    companion object {
        /** Neutral endpoints; the first is Android's own connectivity check. */
        private val ENDPOINTS = listOf(
            "https://connectivitycheck.gstatic.com/generate_204" to 204,
            "https://www.cloudflare.com/cdn-cgi/trace" to 200,
        )
        private val DNS_NAMES = listOf("connectivitycheck.gstatic.com", "www.cloudflare.com")
        private val V4_TARGETS = listOf("1.1.1.1", "8.8.8.8")
        private val V6_TARGETS = listOf("2606:4700:4700::1111", "2001:4860:4860::8888")

        private fun host(url: String) = url.substringAfter("://").substringBefore('/')

        fun errorOf(t: Throwable?): ProbeError = when (t) {
            null -> ProbeError.OTHER
            is RejectedExecutionException -> ProbeError.BUSY
            is UnknownHostException -> ProbeError.DNS
            is SocketTimeoutException -> ProbeError.TIMEOUT
            is SSLException -> ProbeError.TLS
            is ConnectException, is NoRouteToHostException -> ProbeError.CONNECT
            else -> ProbeError.OTHER
        }

        private fun isPrivate(a: InetAddress): Boolean =
            a.isAnyLocalAddress || a.isLoopbackAddress || a.isLinkLocalAddress || a.isSiteLocalAddress ||
                (a is Inet6Address && (a.address[0].toInt() and 0xFE) == 0xFC)
    }
}
