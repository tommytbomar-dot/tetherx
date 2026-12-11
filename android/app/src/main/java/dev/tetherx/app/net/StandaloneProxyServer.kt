package dev.tetherx.app.net

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.Inet4Address
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet6Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.SocketTimeoutException
import java.net.URI
import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ExecutorService
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.SynchronousQueue
import java.util.concurrent.ThreadFactory
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

data class StandaloneProxyStats(
    val rxBytes: Long = 0L,
    val txBytes: Long = 0L,
    val activeConnections: Int = 0,
    val totalConnections: Long = 0L,
)

/** Data used by one device on the hotspot, keyed by its IPv4 address. */
data class ProxyClientStats(
    val address: String,
    val rxBytes: Long,
    val txBytes: Long,
    val activeConnections: Int,
    val lastSeenMs: Long,
    /** Requests refused because the host was on the ad/tracker blocklist. */
    val blockedHosts: Long = 0L,
)

/**
 * On-phone HTTP/HTTPS CONNECT + PAC + SOCKS5 proxy server bound to the active cellular
 * [OutboundNetwork]. Enables any device connected over Wi-Fi Direct (`192.168.49.1`)
 * to share internet directly without a laptop or desktop TetherX binary.
 */
class StandaloneProxyServer(
    private val httpPort: Int = DEFAULT_HTTP_PORT,
    private val socksPort: Int = DEFAULT_SOCKS_PORT,
    private val outboundNetworkProvider: () -> OutboundNetwork?,
    private val pacHostProvider: () -> String = { DEFAULT_PAC_HOST },
    private val mobileUserAgentProvider: () -> String? = { null },
    private val socketFactory: () -> Socket = { Socket() },
    private val clientFilter: (InetAddress) -> Boolean = ::isAllowedClientAddress,
    /**
     * Per-client policy (see [ClientPolicy]), read again for every request, so swapping it
     * takes effect at once. [ClientPolicy.AllowAll] skips all policy work.
     */
    private val policyProvider: () -> ClientPolicy = { ClientPolicy.AllowAll },
    /** Simultaneous client connections allowed from one device; extra ones get 503 / SOCKS 0x01. */
    private val maxConnectionsPerClient: Int = DEFAULT_MAX_CONNECTIONS_PER_CLIENT,
    /** Simultaneous client connections allowed in total. */
    private val maxConnectionsTotal: Int = DEFAULT_MAX_CONNECTIONS_TOTAL,
    /**
     * Where guests may connect (SSRF guard), checked on resolved addresses for HTTP, CONNECT,
     * SOCKS CONNECT and every SOCKS UDP datagram. On by default; see [DestinationGuard] for the
     * `enabled` toggle and the `allowLocalNetworkDestinations` escape hatch.
     */
    private val destinationGuard: DestinationGuard = DestinationGuard(),
    /**
     * Which local address an accepted client must have reached us on: the Wi-Fi Direct group
     * owner address or loopback, so a 192.168.49.x stranger on another network can't get in.
     */
    private val localAddressFilter: (InetAddress) -> Boolean = ::isAllowedLocalAddress,
    /** Upstream socket for SOCKS UDP relays (bound to the outbound network after creation). */
    private val datagramSocketFactory: () -> DatagramSocket = { DatagramSocket() },
    /** Wi-Fi Direct name + password for the setup page and Apple profile; null until the group is up. */
    private val wifiCredentialsProvider: () -> WifiCredentials? = { null },
    /** This app's own APK for `/tetherx.apk`, or null when it can't be shared. Called on a pool thread. */
    private val apkFileProvider: () -> File? = { null },
) {
    companion object {
        const val DEFAULT_HTTP_PORT = 8282
        const val DEFAULT_SOCKS_PORT = 1081
        const val DEFAULT_PAC_HOST = "192.168.49.1"
        /**
         * Connection caps. Each connection holds up to 3 pool threads (handler + reverse copy, or
         * UDP control + 2 pumps), so 256 total means at most 776 proxy threads (256 KiB stacks).
         * Browsers open at most ~32 connections to one proxy, so 128 per device is plenty and
         * keeps one device from taking every slot.
         */
        const val DEFAULT_MAX_CONNECTIONS_PER_CLIENT = 128
        const val DEFAULT_MAX_CONNECTIONS_TOTAL = 256

        /** Time a client gets to send its request line/headers or SOCKS handshake. */
        internal const val HANDSHAKE_TIMEOUT_MS = 15_000
        private const val REJECT_TIMEOUT_MS = 2_000

        /** How often a live tunnel re-checks that its device isn't paused or over its cap. */
        private const val POLICY_RECHECK_NS = 2_000_000_000L

        /**
         * Default access policy: only loopback and the Android Wi-Fi Direct group subnet
         * (`192.168.49.0/24`). The server binds the wildcard address because the `p2p-*`
         * interface appears after start, so this filter keeps it from becoming an open
         * proxy to strangers on a shared Wi-Fi LAN or the carrier network.
         */
        internal const val UDP_BUFFER_SIZE = 65_535

        internal class SocksUdpHeader(
            val host: String?,
            val address: InetAddress?,
            val port: Int,
            val headerLength: Int,
        )

        /** Parses `RSV RSV FRAG ATYP DST.ADDR DST.PORT`. Returns null for fragments or junk. */
        internal fun parseSocksUdpHeader(buf: ByteArray, length: Int): SocksUdpHeader? {
            if (length < 4) return null
            if (buf[2].toInt() != 0) return null // FRAG unsupported
            var off = 4
            var host: String? = null
            var address: InetAddress? = null
            when (buf[3].toInt() and 0xFF) {
                0x01 -> {
                    if (length < off + 4 + 2) return null
                    address = InetAddress.getByAddress(buf.copyOfRange(off, off + 4)); off += 4
                }
                0x04 -> {
                    if (length < off + 16 + 2) return null
                    address = InetAddress.getByAddress(buf.copyOfRange(off, off + 16)); off += 16
                }
                0x03 -> {
                    if (length < off + 1) return null
                    val n = buf[off].toInt() and 0xFF
                    off += 1
                    if (n == 0 || length < off + n + 2) return null
                    host = String(buf, off, n, StandardCharsets.UTF_8); off += n
                }
                else -> return null
            }
            val port = ((buf[off].toInt() and 0xFF) shl 8) or (buf[off + 1].toInt() and 0xFF)
            off += 2
            if (port == 0) return null
            return SocksUdpHeader(host, address, port, off)
        }

        internal fun buildSocksUdpDatagram(from: InetAddress, port: Int, payload: ByteArray, length: Int): ByteArray {
            val addr = from.address
            val out = ByteArrayOutputStream(length + 22)
            out.write(0); out.write(0); out.write(0)
            out.write(if (addr.size == 16) 0x04 else 0x01)
            out.write(addr)
            out.write((port shr 8) and 0xFF)
            out.write(port and 0xFF)
            out.write(payload, 0, length)
            return out.toByteArray()
        }

        /** IPv4 text for IPv4 and IPv4-mapped IPv6 addresses, otherwise the host address. */
        internal fun displayHost(addr: InetAddress): String {
            if (addr is Inet6Address) {
                val b = addr.address
                if ((0 until 10).all { b[it].toInt() == 0 } && b[10].toInt() == -1 && b[11].toInt() == -1) {
                    return InetAddress.getByAddress(b.copyOfRange(12, 16)).hostAddress ?: addr.hostAddress.orEmpty()
                }
            }
            return addr.hostAddress.orEmpty()
        }

        /** Compares hosts, treating IPv4-mapped IPv6 and IPv4 as equal. */
        internal fun sameHost(a: InetAddress, b: InetAddress): Boolean {
            fun v4(x: InetAddress): ByteArray? = when {
                x is Inet4Address -> x.address
                x is Inet6Address && x.address.let { b6 ->
                    (0 until 10).all { b6[it].toInt() == 0 } && b6[10].toInt() == -1 && b6[11].toInt() == -1
                } -> x.address.copyOfRange(12, 16)
                else -> null
            }
            val av = v4(a); val bv = v4(b)
            return if (av != null && bv != null) av.contentEquals(bv) else a == b
        }

        fun isAllowedClientAddress(addr: InetAddress): Boolean {
            if (addr.isLoopbackAddress) return true
            val v4 = when (addr) {
                is Inet4Address -> addr.address
                is java.net.Inet6Address -> {
                    val b = addr.address
                    val mapped = (0 until 10).all { b[it].toInt() == 0 } &&
                        b[10].toInt() == -1 && b[11].toInt() == -1
                    if (mapped) b.copyOfRange(12, 16) else return false
                }
                else -> return false
            }
            return (v4[0].toInt() and 0xFF) == 192 &&
                (v4[1].toInt() and 0xFF) == 168 &&
                (v4[2].toInt() and 0xFF) == 49
        }
        /** Client must have reached us on the group owner address or loopback (IPv4-mapped too). */
        fun isAllowedLocalAddress(local: InetAddress): Boolean {
            if (local.isLoopbackAddress) return true
            val v4 = DestinationGuard.canonical(local)
            return v4 is Inet4Address && v4.hostAddress == DEFAULT_PAC_HOST
        }

        private const val CONNECT_TIMEOUT_MS = 10_000

        // 8 KiB stays under ART's 12 KB large-object threshold, like ForwardProxyEngine's reads.
        internal const val BUFFER_SIZE = 8 * 1024

        /** Explicit small stacks: relay threads keep their buffers on the heap. */
        internal const val THREAD_STACK_BYTES = 256L * 1024L

        // Reused per pool thread so each connection doesn't allocate its own copy buffer.
        private val copyBuffer = ThreadLocal.withInitial { ByteArray(BUFFER_SIZE) }

        // One 64 KiB datagram buffer per pump thread, allocated once (any UDP datagram fits).
        private val udpBuffer = ThreadLocal.withInitial { ByteArray(UDP_BUFFER_SIZE) }

        private fun daemonFactory(name: String): ThreadFactory {
            val counter = AtomicInteger(1)
            return ThreadFactory { runnable ->
                Thread(null, runnable, "$name-${counter.getAndIncrement()}", THREAD_STACK_BYTES).apply {
                    isDaemon = true
                }
            }
        }
        private const val MAX_HEADER_BYTES = 64 * 1024
        private val HOP_OR_PROXY_HEADERS = setOf(
            "proxy-connection",
            "proxy-authorization",
            "x-forwarded-for",
            "via",
            "forwarded",
            "x-real-ip",
            "connection",
            "keep-alive",
            "te",
            "trailer",
            "upgrade",
        )
    }

    private val running = AtomicBoolean(false)
    private var httpServerSocket: ServerSocket? = null
    private var socksServerSocket: ServerSocket? = null
    private var executor: ExecutorService? = null
    private val activeSockets = ConcurrentHashMap.newKeySet<Socket>()

    private val rxBytes = AtomicLong(0L)
    private val txBytes = AtomicLong(0L)
    private val activeConnections = AtomicInteger(0)
    private val totalConnections = AtomicLong(0L)
    private val blockedHosts = AtomicLong(0L)
    private val rateLimiter = RateLimiter()
    private var rejectExecutor: ThreadPoolExecutor? = null

    // Accepted client sockets, for the connection caps.
    private val openClientConnections = AtomicInteger(0)
    private val openPerClient = ConcurrentHashMap<String, AtomicInteger>()

    /** Requests refused with [PolicyDecision.BLOCK_HOST] since the proxy was created. */
    val blockedHostCount: Long
        get() = blockedHosts.get()

    private class ClientUsage {
        val rx = AtomicLong(0L)
        val tx = AtomicLong(0L)
        val blocked = AtomicLong(0L)
        val active = AtomicInteger(0)
        @Volatile var lastSeenMs: Long = System.currentTimeMillis()
    }

    private val clientUsage = ConcurrentHashMap<String, ClientUsage>()

    private fun usageFor(addr: InetAddress?): ClientUsage? {
        val key = displayHost(addr ?: return null)
        return clientUsage.computeIfAbsent(key) { ClientUsage() }.also {
            it.lastSeenMs = System.currentTimeMillis()
        }
    }

    /** Per-device usage since the proxy started, busiest first. */
    fun clientStats(): List<ProxyClientStats> =
        clientUsage.entries
            .map { (addr, u) ->
                ProxyClientStats(addr, u.rx.get(), u.tx.get(), u.active.get().coerceAtLeast(0), u.lastSeenMs, u.blocked.get())
            }
            .sortedByDescending { it.rxBytes + it.txBytes }

    val isRunning: Boolean
        get() = running.get()

    val boundHttpPort: Int
        get() = httpServerSocket?.localPort ?: httpPort

    val boundSocksPort: Int
        get() = socksServerSocket?.localPort ?: socksPort

    fun stats(): StandaloneProxyStats = StandaloneProxyStats(
        rxBytes = rxBytes.get(),
        txBytes = txBytes.get(),
        activeConnections = activeConnections.get().coerceAtLeast(0),
        totalConnections = totalConnections.get(),
    )

    @Synchronized
    fun start() {
        if (running.get()) return
        val httpSrv = ServerSocket().apply {
            reuseAddress = true
            bind(InetSocketAddress(httpPort))
        }
        val socksSrv = try {
            ServerSocket().apply {
                reuseAddress = true
                bind(InetSocketAddress(socksPort))
            }
        } catch (err: Throwable) {
            runCatching { httpSrv.close() }
            throw err
        }

        // Cached-pool semantics, but bounded: each client connection uses up to 3 threads
        // (handler + reverse copy, or UDP control + 2 pumps). Over the bound, execute()
        // throws RejectedExecutionException, which every caller handles by closing.
        val pool = ThreadPoolExecutor(
            0, maxConnectionsTotal * 3 + 8, 60L, TimeUnit.SECONDS, SynchronousQueue(),
            daemonFactory("tx-standalone-proxy"),
        )
        // Tiny pool that answers over-limit clients (503 / SOCKS 0x01) off the accept thread.
        val rejecter = ThreadPoolExecutor(
            2, 2, 30L, TimeUnit.SECONDS, ArrayBlockingQueue(64),
            daemonFactory("tx-standalone-proxy-busy"),
        )
        rejecter.allowCoreThreadTimeOut(true)
        httpServerSocket = httpSrv
        socksServerSocket = socksSrv
        executor = pool
        rejectExecutor = rejecter
        running.set(true)

        pool.execute { acceptLoop(httpSrv, isSocks = false) }
        pool.execute { acceptLoop(socksSrv, isSocks = true) }
    }

    @Synchronized
    fun stop() {
        running.set(false)
        runCatching { httpServerSocket?.close() }
        runCatching { socksServerSocket?.close() }
        httpServerSocket = null
        socksServerSocket = null

        // Weakly consistent iteration: handler threads may remove sockets concurrently,
        // which makes toList() throw on a ConcurrentHashMap key set.
        val sockets = ArrayList<Socket>()
        activeSockets.forEach { sockets.add(it) }
        activeSockets.clear()
        for (sock in sockets) {
            runCatching { sock.close() }
        }
        executor?.shutdownNow()
        executor = null
        rejectExecutor?.shutdownNow()
        rejectExecutor = null
        rateLimiter.clear()
    }

    private fun acceptLoop(server: ServerSocket, isSocks: Boolean) {
        while (running.get() && !server.isClosed) {
            val client = try {
                server.accept()
            } catch (_: IOException) {
                break
            }
            if (!running.get()) {
                runCatching { client.close() }
                break
            }
            val remote = client.inetAddress
            val local = client.localAddress
            if (remote == null || !clientFilter(remote) ||
                local == null || !runCatching { localAddressFilter(local) }.getOrDefault(false)
            ) {
                runCatching { client.close() }
                continue
            }
            val pool = executor
            if (pool == null || pool.isShutdown) {
                runCatching { client.close() }
                break
            }
            val clientKey = displayHost(remote)
            if (!reserveConnectionSlot(clientKey)) {
                rejectBusy(client, isSocks)
                continue
            }
            activeSockets.add(client)
            try {
                pool.execute {
                    try {
                        client.tcpNoDelay = true
                        // Bounded wait for the request/handshake; tunnels reset it to 0.
                        client.soTimeout = HANDSHAKE_TIMEOUT_MS
                        if (isSocks) {
                            handleSocksClient(client, clientKey)
                        } else {
                            handleHttpClient(client, clientKey)
                        }
                    } catch (_: Throwable) {
                        // Closed cleanly below.
                    } finally {
                        activeSockets.remove(client)
                        runCatching { client.close() }
                        releaseConnectionSlot(clientKey)
                    }
                }
            } catch (_: RejectedExecutionException) {
                activeSockets.remove(client)
                releaseConnectionSlot(clientKey)
                rejectBusy(client, isSocks)
            }
        }
    }

    private fun reserveConnectionSlot(clientKey: String): Boolean {
        val perClient = openPerClient.computeIfAbsent(clientKey) { AtomicInteger(0) }
        if (perClient.incrementAndGet() > maxConnectionsPerClient) {
            perClient.decrementAndGet()
            return false
        }
        if (openClientConnections.incrementAndGet() > maxConnectionsTotal) {
            openClientConnections.decrementAndGet()
            perClient.decrementAndGet()
            return false
        }
        return true
    }

    private fun releaseConnectionSlot(clientKey: String) {
        openClientConnections.decrementAndGet()
        openPerClient[clientKey]?.decrementAndGet()
    }

    /** Answers an over-limit client with 503 / SOCKS 0x01 without blocking the accept loop. */
    private fun rejectBusy(client: Socket, isSocks: Boolean) {
        val rejecter = rejectExecutor
        if (rejecter == null) {
            runCatching { client.close() }
            return
        }
        val task = Runnable {
            try {
                client.soTimeout = REJECT_TIMEOUT_MS
                val input = client.getInputStream()
                val out = client.getOutputStream()
                if (isSocks) {
                    // Finish the greeting so the client can read a proper failure reply.
                    if (input.read() == 5) {
                        val n = input.read()
                        if (n > 0 && readExactBytes(input, n) != null) {
                            out.write(byteArrayOf(0x05, 0x00))
                            out.flush()
                            // Consume the whole request so closing doesn't reset the reply.
                            val req = readExactBytes(input, 4)
                            when (req?.get(3)?.toInt()) {
                                0x01 -> readExactBytes(input, 6)
                                0x04 -> readExactBytes(input, 18)
                                0x03 -> input.read().takeIf { it > 0 }?.let { readExactBytes(input, it + 2) }
                            }
                            sendSocksReply(out, 0x01) // General failure
                        }
                    }
                } else {
                    readHttpHeaderBlock(input)
                    writeHttpError(out, 503, "Service Unavailable")
                }
            } catch (_: Throwable) {
                // Best effort.
            } finally {
                runCatching { client.close() }
            }
        }
        try {
            rejecter.execute(task)
        } catch (_: RejectedExecutionException) {
            runCatching { client.close() }
        }
    }

    /**
     * Consults the policy. Returns null to proceed, else the refusal. [ClientPolicy.AllowAll]
     * costs one identity check. A throwing policy fails open, like the defaults.
     */
    private fun policyRefusal(clientKey: String, host: String?, countHostBlock: Boolean = true): PolicyDecision? {
        val policy = policyProvider()
        if (policy === ClientPolicy.AllowAll) return null
        val decision = runCatching { policy.decide(clientKey, host) }.getOrNull() ?: return null
        if (decision == PolicyDecision.ALLOW) return null
        if (decision == PolicyDecision.BLOCK_HOST && countHostBlock) {
            blockedHosts.incrementAndGet()
            clientUsage.computeIfAbsent(clientKey) { ClientUsage() }.blocked.incrementAndGet()
        }
        return decision
    }

    private fun writePolicyRefusal(out: OutputStream, decision: PolicyDecision) {
        val message = when (decision) {
            PolicyDecision.BLOCK_DEVICE -> "This device is paused by the phone owner"
            PolicyDecision.CAP_REACHED -> "Daily data limit reached"
            PolicyDecision.CYCLE_CAP_REACHED -> "Data limit for this billing cycle reached"
            else -> "Blocked by the TetherX ad blocker"
        }
        val html = "<!doctype html><html><head><meta charset=\"utf-8\">" +
            "<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">" +
            "<title>$message</title></head>" +
            "<body style=\"font-family:system-ui,sans-serif;padding:24px;text-align:center\">" +
            "<h2>$message</h2><p style=\"opacity:.7\">TetherX</p></body></html>"
        writeHttpResponse(out, "HTTP/1.1 403 Forbidden", "text/html; charset=utf-8", html.toByteArray(StandardCharsets.UTF_8))
    }

    private fun handleHttpClient(client: Socket, clientKey: String) {
        val rawIn = client.getInputStream()
        val rawOut = client.getOutputStream()
        val headerText = readHttpHeaderBlock(rawIn) ?: return
        val lines = headerText.split("\r\n")
        if (lines.isEmpty()) return

        val requestLine = lines[0].trim()
        val parts = requestLine.split(' ', limit = 3)
        if (parts.size < 3) {
            writeHttpError(rawOut, 400, "Bad Request")
            return
        }
        val method = parts[0].uppercase(Locale.US)
        val target = parts[1]
        val version = parts[2].ifBlank { "HTTP/1.1" }
        val headers = parseHeaders(lines.drop(1))

        if (method == "CONNECT") {
            val hostPort = parseHostPort(target, defaultPort = 443)
            if (hostPort == null) {
                writeHttpError(rawOut, 400, "Bad Request")
                return
            }
            val (host, port) = hostPort
            policyRefusal(clientKey, host)?.let {
                writePolicyRefusal(rawOut, it)
                return
            }
            val connectOutbound = outboundNetworkProvider()
            if (connectOutbound == null) {
                writeHttpError(rawOut, 503, "Service Unavailable")
                return
            }
            val upstream = when (val result = connectViaOutbound(host, port, connectOutbound)) {
                is Upstream.Connected -> result.socket
                Upstream.Refused -> {
                    writeHttpError(rawOut, 403, "Forbidden")
                    return
                }
                Upstream.Failed -> {
                    writeHttpError(rawOut, 502, "Bad Gateway")
                    return
                }
            }
            activeSockets.add(upstream)
            try {
                rawOut.write("HTTP/1.1 200 Connection Established\r\n\r\n".toByteArray(StandardCharsets.US_ASCII))
                rawOut.flush()
                relayBidirectional(client, upstream)
            } finally {
                activeSockets.remove(upstream)
                runCatching { upstream.close() }
            }
            return
        }

        // Requests for this server itself: origin-form, or absolute-form naming this host and
        // port (sent by devices whose proxy is already the phone). Anything else is proxied.
        val cleanPath = SetupRoutes.localPath(target, boundHttpPort, ::isSelfHost) ?: target.substringBefore('?')
        if (method == "GET" && (cleanPath == "/proxy.pac" || cleanPath == "/wpad.dat")) {
            val pacBody = buildPacScript(pacHostProvider().ifBlank { DEFAULT_PAC_HOST }, boundHttpPort, boundSocksPort)
            writeHttpResponse(
                rawOut,
                statusLine = "HTTP/1.1 200 OK",
                contentType = "application/x-ns-proxy-autoconfig; charset=utf-8",
                body = pacBody.toByteArray(StandardCharsets.UTF_8),
            )
            return
        }
        if (method == "GET" && cleanPath == "/status") {
            val host = pacHostProvider().ifBlank { DEFAULT_PAC_HOST }
            val html = buildInfoPage(host, boundHttpPort, boundSocksPort)
            writeHttpResponse(
                rawOut,
                statusLine = "HTTP/1.1 200 OK",
                contentType = "text/html; charset=utf-8",
                body = html.toByteArray(StandardCharsets.UTF_8),
            )
            return
        }
        // The Wi-Fi passphrase (setup page / Apple profile) is only for group members reaching the
        // phone by its own name: not for other apps on the phone (loopback) and not for a page
        // that DNS-rebinds its own hostname onto this port.
        val mayShowPassphrase = (loopbackMaySeePassphrase || !client.inetAddress.isLoopbackAddress) &&
            hostHeaderIsSelf(headers)
        if (serveSetupRoute(method, cleanPath, headers, rawOut, mayShowPassphrase)) return

        val parsedTarget = parseHttpProxyTarget(target, headers)
        if (parsedTarget == null) {
            writeHttpError(rawOut, 400, "Bad Request")
            return
        }
        val (host, port, requestPath) = parsedTarget
        policyRefusal(clientKey, host)?.let {
            writePolicyRefusal(rawOut, it)
            return
        }
        val outbound = outboundNetworkProvider()
        if (outbound == null) {
            writeHttpError(rawOut, 503, "Service Unavailable")
            return
        }
        val upstream = when (val result = connectViaOutbound(host, port, outbound)) {
            is Upstream.Connected -> result.socket
            Upstream.Refused -> {
                writeHttpError(rawOut, 403, "Forbidden")
                return
            }
            Upstream.Failed -> {
                writeHttpError(rawOut, 502, "Bad Gateway")
                return
            }
        }

        activeSockets.add(upstream)
        try {
            val outReq = buildString {
                append(method).append(' ').append(requestPath).append(' ').append(version).append("\r\n")
                var hasHost = false
                var wroteUa = false
                val mobileUa = mobileUserAgentProvider()?.trim()?.takeIf { it.isNotEmpty() }
                for ((name, value) in headers) {
                    val lower = name.lowercase(Locale.US)
                    if (lower in HOP_OR_PROXY_HEADERS) continue
                    if (lower == "host") hasHost = true
                    if (lower == "user-agent" && mobileUa != null) {
                        if (!wroteUa) {
                            append("User-Agent: ").append(mobileUa).append("\r\n")
                            wroteUa = true
                        }
                        continue
                    }
                    append(name).append(": ").append(value).append("\r\n")
                }
                if (!hasHost) {
                    val hostHeader = if (port == 80) formatHostHeader(host) else "${formatHostHeader(host)}:$port"
                    append("Host: ").append(hostHeader).append("\r\n")
                }
                if (!wroteUa && mobileUa != null) {
                    append("User-Agent: ").append(mobileUa).append("\r\n")
                }
                append("Connection: close\r\n\r\n")
            }
            val upOut = upstream.getOutputStream()
            val headerBytes = outReq.toByteArray(StandardCharsets.ISO_8859_1)
            upOut.write(headerBytes)
            upOut.flush()
            txBytes.addAndGet(headerBytes.size.toLong())
            usageFor(client.inetAddress)?.tx?.addAndGet(headerBytes.size.toLong())

            // Upstream was told `Connection: close`; once its response ends, tear down the
            // client too so keep-alive clients don't pipeline a request to the wrong host.
            relayBidirectional(client, upstream, closeOnDownstreamEof = true)
        } finally {
            activeSockets.remove(upstream)
            runCatching { upstream.close() }
        }
    }

    /** Tests only: JVM tests can only connect over loopback, standing in for a group member. */
    @Volatile internal var loopbackMaySeePassphrase = false

    /** True when the Host header is absent (HTTP/1.0) or names this phone (IP, PAC host, loopback). */
    private fun hostHeaderIsSelf(headers: List<Pair<String, String>>): Boolean {
        val raw = headers.firstOrNull { it.first.equals("host", ignoreCase = true) }?.second?.trim()
            ?: return true
        val host = when {
            raw.startsWith("[") -> raw.substringAfter('[').substringBefore(']')
            raw.count { it == ':' } == 1 -> raw.substringBefore(':')
            else -> raw
        }.lowercase(Locale.US)
        return isSelfHost(host)
    }

    private fun isSelfHost(host: String): Boolean =
        host == DEFAULT_PAC_HOST || host == "127.0.0.1" || host == "localhost" ||
            host == runCatching { pacHostProvider() }.getOrNull()?.lowercase(Locale.US)

    /** One-tap setup page, Apple profile, scripts and APK (see [SetupRoutes]). True if answered. */
    private fun serveSetupRoute(
        method: String,
        path: String,
        headers: List<Pair<String, String>>,
        out: OutputStream,
        mayShowPassphrase: Boolean,
    ): Boolean {
        val reply = SetupRoutes.route(
            method = method,
            path = path,
            userAgent = headers.firstOrNull { it.first.equals("user-agent", ignoreCase = true) }?.second,
            network = {
                val creds = runCatching { wifiCredentialsProvider() }.getOrNull()
                SetupNetwork(
                    ssid = creds?.ssid.orEmpty(),
                    passphrase = if (mayShowPassphrase) creds?.passphrase.orEmpty() else "",
                    host = pacHostProvider().ifBlank { DEFAULT_PAC_HOST },
                    httpPort = boundHttpPort,
                    socksPort = boundSocksPort,
                )
            },
            apkFile = apkFileProvider,
        ) ?: return false
        runCatching { reply.writeTo(out, headOnly = method == "HEAD") }
        return true
    }

    private fun handleSocksClient(client: Socket, clientKey: String) {
        val rawIn = client.getInputStream()
        val rawOut = client.getOutputStream()

        val ver = rawIn.read()
        if (ver != 5) return
        val nMethods = rawIn.read()
        if (nMethods <= 0) return
        val methods = readExactBytes(rawIn, nMethods) ?: return
        if (!methods.any { it.toInt() == 0x00 }) {
            rawOut.write(byteArrayOf(0x05, 0xFF.toByte()))
            rawOut.flush()
            return
        }
        rawOut.write(byteArrayOf(0x05, 0x00))
        rawOut.flush()

        val hdr = readExactBytes(rawIn, 4) ?: return
        if (hdr[0].toInt() != 0x05) return
        val cmd = hdr[1].toInt() and 0xFF
        val atyp = hdr[3].toInt() and 0xFF

        val host: String = when (atyp) {
            0x01 -> {
                val ipBytes = readExactBytes(rawIn, 4) ?: return
                InetAddress.getByAddress(ipBytes).hostAddress ?: return
            }
            0x03 -> {
                val len = rawIn.read()
                if (len <= 0) return
                val nameBytes = readExactBytes(rawIn, len) ?: return
                String(nameBytes, StandardCharsets.UTF_8)
            }
            0x04 -> {
                val ipBytes = readExactBytes(rawIn, 16) ?: return
                InetAddress.getByAddress(ipBytes).hostAddress ?: return
            }
            else -> {
                sendSocksReply(rawOut, 0x08) // Address type not supported
                return
            }
        }
        val portBytes = readExactBytes(rawIn, 2) ?: return
        val port = ((portBytes[0].toInt() and 0xFF) shl 8) or (portBytes[1].toInt() and 0xFF)

        if (cmd == 0x03) {
            handleSocksUdpAssociate(client, clientKey, rawIn, rawOut)
            return
        }
        if (cmd != 0x01) {
            sendSocksReply(rawOut, 0x07) // Command not supported
            return
        }
        if (port !in 1..65535 || host.isBlank()) {
            sendSocksReply(rawOut, 0x01)
            return
        }
        if (policyRefusal(clientKey, host) != null) {
            sendSocksReply(rawOut, 0x02) // Connection not allowed by ruleset
            return
        }

        val outbound = outboundNetworkProvider()
        if (outbound == null) {
            sendSocksReply(rawOut, 0x03) // Network unreachable
            return
        }
        val upstream = when (val result = connectViaOutbound(host, port, outbound)) {
            is Upstream.Connected -> result.socket
            Upstream.Refused -> {
                sendSocksReply(rawOut, 0x02) // Connection not allowed by ruleset
                return
            }
            Upstream.Failed -> {
                sendSocksReply(rawOut, 0x05) // Connection refused / unreachable
                return
            }
        }

        activeSockets.add(upstream)
        try {
            sendSocksReply(rawOut, 0x00)
            relayBidirectional(client, upstream)
        } finally {
            activeSockets.remove(upstream)
            runCatching { upstream.close() }
        }
    }

    /**
     * SOCKS5 UDP ASSOCIATE (RFC 1928 section 7). Opens a relay socket on the address the
     * client reached us on, forwards each datagram out through the cellular network and
     * wraps replies in the SOCKS UDP header. Only the client that owns the TCP control
     * connection may use the relay, and the association ends when that connection closes.
     * Fragmented datagrams (FRAG != 0) are dropped, as the RFC allows.
     */
    private fun handleSocksUdpAssociate(client: Socket, clientKey: String, rawIn: InputStream, rawOut: OutputStream) {
        val refusal = policyRefusal(clientKey, null, countHostBlock = false)
        if (refusal != null && refusal.refusesDevice) {
            sendSocksReply(rawOut, 0x02) // Connection not allowed by ruleset
            return
        }
        val outbound = outboundNetworkProvider()
        if (outbound == null) {
            sendSocksReply(rawOut, 0x03) // Network unreachable
            return
        }
        val clientAddr = client.inetAddress ?: return
        val relay = try {
            DatagramSocket(InetSocketAddress(client.localAddress, 0))
        } catch (_: Throwable) {
            sendSocksReply(rawOut, 0x01)
            return
        }
        val upstream = try {
            datagramSocketFactory().also { outbound.bindSocket(it) }
        } catch (_: Throwable) {
            runCatching { relay.close() }
            sendSocksReply(rawOut, 0x01)
            return
        }
        val pool = executor
        if (pool == null) {
            runCatching { relay.close() }
            runCatching { upstream.close() }
            return
        }

        val clientUdpPort = AtomicInteger(0)
        val usage = usageFor(clientAddr)
        usage?.active?.incrementAndGet()
        val resolved = ConcurrentHashMap<String, InetAddress>()
        activeConnections.incrementAndGet()
        totalConnections.incrementAndGet()
        try {
            val bnd = client.localAddress.address
            val reply = ByteArrayOutputStream().apply {
                write(0x05); write(0x00); write(0x00)
                write(if (bnd.size == 16) 0x04 else 0x01)
                write(bnd)
                write((relay.localPort shr 8) and 0xFF)
                write(relay.localPort and 0xFF)
            }.toByteArray()
            rawOut.write(reply)
            rawOut.flush()

            try {
            // Client -> internet.
            pool.execute {
                val buf = udpBuffer.get()!!
                while (!relay.isClosed) {
                    val pkt = DatagramPacket(buf, buf.size)
                    try {
                        relay.receive(pkt)
                    } catch (_: IOException) {
                        break
                    }
                    if (!sameHost(pkt.address, clientAddr)) continue
                    if (clientUdpPort.get() == 0) clientUdpPort.compareAndSet(0, pkt.port)
                    if (pkt.port != clientUdpPort.get()) continue
                    val parsed = parseSocksUdpHeader(buf, pkt.length) ?: continue
                    val policy = policyProvider()
                    if (policy !== ClientPolicy.AllowAll) {
                        // Each destination is checked; refused or over-rate datagrams are dropped.
                        val dest = parsed.host ?: parsed.address?.hostAddress
                        if (policyRefusal(clientKey, dest, countHostBlock = false) != null) continue
                        val rate = runCatching { policy.bytesPerSecondLimit(clientKey) }.getOrDefault(0L)
                        if (!rateLimiter.tryAcquire(clientKey, true, pkt.length - parsed.headerLength, rate)) continue
                    }
                    // SSRF guard on the resolved address; the one checked is the one sent to.
                    val target = if (parsed.host != null) {
                        resolved[parsed.host] ?: runCatching {
                            outbound.resolveAllByName(parsed.host)
                                .filter { destinationGuard.isAllowed(it) }
                                .sortedBy { if (it is Inet4Address) 0 else 1 }
                                .firstOrNull()
                        }.getOrNull()?.also { resolved[parsed.host] = it }
                    } else {
                        parsed.address?.takeIf { destinationGuard.isAllowed(it) }
                    } ?: continue
                    val len = pkt.length - parsed.headerLength
                    runCatching {
                        upstream.send(DatagramPacket(buf, parsed.headerLength, len, target, parsed.port))
                        txBytes.addAndGet(len.toLong())
                        usage?.tx?.addAndGet(len.toLong())
                    }
                }
            }
            // Internet -> client.
            pool.execute {
                val buf = udpBuffer.get()!!
                while (!upstream.isClosed) {
                    val pkt = DatagramPacket(buf, buf.size)
                    try {
                        upstream.receive(pkt)
                    } catch (_: IOException) {
                        break
                    }
                    val port = clientUdpPort.get()
                    if (port == 0) continue
                    val policy = policyProvider()
                    if (policy !== ClientPolicy.AllowAll) {
                        val rate = runCatching { policy.bytesPerSecondLimit(clientKey) }.getOrDefault(0L)
                        if (!rateLimiter.tryAcquire(clientKey, false, pkt.length, rate)) continue
                    }
                    val out = buildSocksUdpDatagram(pkt.address, pkt.port, buf, pkt.length)
                    runCatching {
                        relay.send(DatagramPacket(out, out.size, clientAddr, port))
                        rxBytes.addAndGet(pkt.length.toLong())
                        usage?.rx?.addAndGet(pkt.length.toLong())
                    }
                }
            }
            } catch (_: RejectedExecutionException) {
                return // finally closes both sockets, which stops a pump that did start
            }

            // The association lives as long as the TCP control connection.
            client.soTimeout = 0
            val sink = ByteArray(256)
            while (true) {
                val n = try { rawIn.read(sink) } catch (_: IOException) { -1 }
                if (n < 0) break
            }
        } finally {
            runCatching { relay.close() }
            runCatching { upstream.close() }
            usage?.active?.decrementAndGet()
            activeConnections.decrementAndGet()
        }
    }

    private sealed class Upstream {
        class Connected(val socket: Socket) : Upstream()
        /** Every resolved address is one guests may not reach ([DestinationGuard]). */
        object Refused : Upstream()
        object Failed : Upstream()
    }

    /**
     * Resolves [host] once, drops addresses the [destinationGuard] refuses, and connects to one
     * of the remaining [InetAddress] objects directly (no second lookup to rebind).
     */
    private fun connectViaOutbound(
        host: String,
        port: Int,
        outbound: OutboundNetwork? = outboundNetworkProvider(),
    ): Upstream {
        if (outbound == null) return Upstream.Failed
        val addrs = runCatching { outbound.resolveAllByName(host) }.getOrNull() ?: return Upstream.Failed
        if (addrs.isEmpty()) return Upstream.Failed
        val allowed = addrs.filter { destinationGuard.isAllowed(it) }
        if (allowed.isEmpty()) return Upstream.Refused
        val ordered = allowed.sortedBy { if (it is Inet4Address) 0 else 1 }

        for (addr in ordered) {
            val sock = socketFactory()
            try {
                outbound.bindSocket(sock)
                sock.connect(InetSocketAddress(addr, port), CONNECT_TIMEOUT_MS)
                sock.tcpNoDelay = true
                return Upstream.Connected(sock)
            } catch (_: Throwable) {
                runCatching { sock.close() }
            }
        }
        return Upstream.Failed
    }

    private fun relayBidirectional(client: Socket, upstream: Socket, closeOnDownstreamEof: Boolean = false) {
        val pool = executor ?: return
        // Handshake is done; a tunnel may legitimately sit idle (push channels, SSH).
        runCatching { client.soTimeout = 0 }
        val clientKey = client.inetAddress?.let { displayHost(it) }
        val usage = usageFor(client.inetAddress)
        usage?.active?.incrementAndGet()
        activeConnections.incrementAndGet()
        totalConnections.incrementAndGet()
        try {
            val clientIn = client.getInputStream()
            val clientOut = client.getOutputStream()
            val upIn = upstream.getInputStream()
            val upOut = upstream.getOutputStream()

            val done = AtomicBoolean(false)
            val downstreamTask = try {
                pool.submit {
                try {
                    copyStream(upIn, clientOut, rxBytes, usage?.rx, clientKey, upload = false)
                } finally {
                    done.set(true)
                    if (closeOnDownstreamEof) {
                        runCatching { client.close() }
                        runCatching { upstream.close() }
                    } else {
                        runCatching { client.shutdownOutput() }
                        runCatching { upstream.shutdownInput() }
                    }
                }
                }
            } catch (_: RejectedExecutionException) {
                return
            }
            try {
                copyStream(clientIn, upOut, txBytes, usage?.tx, clientKey, upload = true)
            } finally {
                runCatching { upstream.shutdownOutput() }
                runCatching { client.shutdownInput() }
            }
            runCatching { downstreamTask.get() }
        } finally {
            usage?.active?.decrementAndGet()
            usage?.lastSeenMs = System.currentTimeMillis()
            activeConnections.decrementAndGet()
        }
    }

    private fun copyStream(
        input: InputStream,
        output: OutputStream,
        counter: AtomicLong,
        perClient: AtomicLong? = null,
        clientKey: String? = null,
        upload: Boolean = false,
    ) {
        val buf = copyBuffer.get()!!
        var nextPolicyCheckNs = System.nanoTime() + POLICY_RECHECK_NS
        while (running.get()) {
            // AllowAll is the zero-overhead path: one identity check per chunk.
            val policy = policyProvider()
            val key = if (policy === ClientPolicy.AllowAll) null else clientKey
            val rate = if (key != null) runCatching { policy.bytesPerSecondLimit(key) }.getOrDefault(0L) else 0L
            val want = if (rate > 0L) RateLimiter.chunkFor(rate, buf.size) else buf.size
            val read = try {
                input.read(buf, 0, want)
            } catch (_: SocketTimeoutException) {
                continue
            } catch (_: IOException) {
                -1
            }
            if (read <= 0) break
            if (key != null) {
                val now = System.nanoTime()
                if (now - nextPolicyCheckNs >= 0L) {
                    nextPolicyCheckNs = now + POLICY_RECHECK_NS
                    // Pausing a device or hitting its cap also ends tunnels already open.
                    val d = policyRefusal(key, null, countHostBlock = false)
                    if (d != null && d.refusesDevice) break
                }
                if (rate > 0L && !rateLimiter.acquire(key, upload, read, rate) { running.get() }) break
            }
            try {
                output.write(buf, 0, read)
                output.flush()
                counter.addAndGet(read.toLong())
                perClient?.addAndGet(read.toLong())
            } catch (_: IOException) {
                break
            }
        }
    }

    private fun readHttpHeaderBlock(input: InputStream): String? {
        val baos = ByteArrayOutputStream(512)
        var state = 0
        while (baos.size() < MAX_HEADER_BYTES) {
            val b = input.read()
            if (b < 0) return null
            baos.write(b)
            state = when {
                state == 0 && b == '\r'.code -> 1
                state == 1 && b == '\n'.code -> 2
                state == 2 && b == '\r'.code -> 3
                state == 3 && b == '\n'.code -> 4
                b == '\r'.code -> 1
                else -> 0
            }
            if (state == 4) {
                val raw = baos.toByteArray()
                return String(raw, 0, raw.size - 4, StandardCharsets.ISO_8859_1)
            }
        }
        return null
    }

    private fun readExactBytes(input: InputStream, count: Int): ByteArray? {
        val out = ByteArray(count)
        var off = 0
        while (off < count) {
            val n = input.read(out, off, count - off)
            if (n < 0) return null
            off += n
        }
        return out
    }

    private fun sendSocksReply(out: OutputStream, replyCode: Int) {
        runCatching {
            out.write(byteArrayOf(0x05, replyCode.toByte(), 0x00, 0x01, 0, 0, 0, 0, 0, 0))
            out.flush()
        }
    }

    private fun writeHttpError(out: OutputStream, code: Int, reason: String) {
        val body = "$code $reason\n".toByteArray(StandardCharsets.US_ASCII)
        writeHttpResponse(out, "HTTP/1.1 $code $reason", "text/plain; charset=utf-8", body)
    }

    private fun writeHttpResponse(out: OutputStream, statusLine: String, contentType: String, body: ByteArray) {
        runCatching {
            val headers = buildString {
                append(statusLine).append("\r\n")
                append("Content-Type: ").append(contentType).append("\r\n")
                append("Content-Length: ").append(body.size).append("\r\n")
                append("Connection: close\r\n\r\n")
            }.toByteArray(StandardCharsets.US_ASCII)
            out.write(headers)
            out.write(body)
            out.flush()
        }
    }

    private fun parseHeaders(lines: List<String>): List<Pair<String, String>> {
        val result = ArrayList<Pair<String, String>>(lines.size)
        for (line in lines) {
            val idx = line.indexOf(':')
            if (idx <= 0) continue
            val name = line.substring(0, idx).trim()
            val value = line.substring(idx + 1).trim()
            if (name.isNotEmpty()) result.add(name to value)
        }
        return result
    }

    private fun parseHostPort(authority: String, defaultPort: Int): Pair<String, Int>? {
        val trimmed = authority.trim()
        if (trimmed.isEmpty()) return null
        if (trimmed.startsWith("[")) {
            val end = trimmed.indexOf(']')
            if (end <= 1) return null
            val host = trimmed.substring(1, end)
            val rest = trimmed.substring(end + 1)
            val port = if (rest.startsWith(":")) rest.substring(1).toIntOrNull() ?: return null else defaultPort
            if (port !in 1..65535) return null
            return host to port
        }
        val colon = trimmed.lastIndexOf(':')
        if (colon > 0 && trimmed.indexOf(':') == colon) {
            val host = trimmed.substring(0, colon)
            val port = trimmed.substring(colon + 1).toIntOrNull() ?: return null
            if (host.isBlank() || port !in 1..65535) return null
            return host to port
        }
        return trimmed to defaultPort
    }

    private fun parseHttpProxyTarget(
        target: String,
        headers: List<Pair<String, String>>,
    ): Triple<String, Int, String>? {
        if (target.startsWith("http://", ignoreCase = true) || target.startsWith("https://", ignoreCase = true)) {
            val uri = runCatching { URI(target) }.getOrNull() ?: return null
            val host = uri.host ?: return null
            val port = if (uri.port in 1..65535) uri.port else 80
            val rawPath = (uri.rawPath?.takeIf { it.isNotEmpty() } ?: "/") +
                (uri.rawQuery?.let { "?$it" }.orEmpty())
            return Triple(host, port, rawPath)
        }
        val hostHeader = headers.firstOrNull { it.first.equals("host", ignoreCase = true) }?.second ?: return null
        val (host, port) = parseHostPort(hostHeader, defaultPort = 80) ?: return null
        val path = if (target.startsWith("/")) target else "/$target"
        return Triple(host, port, path)
    }

    private fun formatHostHeader(host: String): String =
        if (':' in host && !host.startsWith("[")) "[$host]" else host

    private fun buildPacScript(host: String, httpP: Int, socksP: Int): String = """
        function FindProxyForURL(url, host) {
          if (isPlainHostName(host) ||
              shExpMatch(host, "*.local") ||
              isInNet(host, "127.0.0.0", "255.0.0.0") ||
              isInNet(host, "192.168.49.0", "255.255.255.0")) {
            return "DIRECT";
          }
          return "PROXY $host:$httpP; SOCKS5 $host:$socksP; DIRECT";
        }
    """.trimIndent() + "\n"

    private fun buildInfoPage(host: String, httpP: Int, socksP: Int): String {
        val proxy = "$host:$httpP"
        val pac = "http://$host:$httpP/proxy.pac"
        return """
        <!doctype html>
        <html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
        <title>TetherX Phone Proxy</title>
        <style>
        body{font-family:system-ui,sans-serif;background:#0b0f14;color:#e6edf3;padding:20px;max-width:640px;margin:auto;line-height:1.45}
        code{background:#1a222d;padding:2px 6px;border-radius:6px;word-break:break-all}
        h3{margin:22px 0 6px}details{background:#121922;border-radius:10px;padding:10px 14px;margin:8px 0}
        summary{cursor:pointer;font-weight:600}.no{color:#f0a35e}
        </style>
        </head><body>
        <h2>TetherX phone proxy is running</h2>
        <p>This device is on the phone's Wi-Fi Direct network. To use the phone's data, point this
        device's proxy at the phone:</p>
        <ul>
          <li>Manual proxy: server <code>$host</code>, port <code>$httpP</code></li>
          <li>Automatic proxy (PAC) URL: <code>$pac</code></li>
          <li>SOCKS5 (apps that ask for it): <code>$host:$socksP</code></li>
        </ul>
        <h3>Setup by device</h3>
        <details><summary>iPhone / iPad</summary>
        Settings &rsaquo; Wi-Fi &rsaquo; tap <b>(i)</b> next to the DIRECT-TX network &rsaquo; Configure Proxy &rsaquo;
        <b>Automatic</b>, URL <code>$pac</code>. (Or Manual: server <code>$host</code>, port <code>$httpP</code>.)</details>
        <details><summary>Android phone / tablet</summary>
        Settings &rsaquo; Wi-Fi &rsaquo; gear or long-press the DIRECT-TX network &rsaquo; Edit / Advanced &rsaquo; Proxy &rsaquo;
        <b>Manual</b>: host <code>$host</code>, port <code>$httpP</code>. (Or Proxy Auto-Config with <code>$pac</code>.)</details>
        <details><summary>Windows</summary>
        Settings &rsaquo; Network &amp; internet &rsaquo; Proxy &rsaquo; <b>Use setup script</b>: <code>$pac</code>.
        (Or Manual proxy: <code>$host</code> port <code>$httpP</code>.)</details>
        <details><summary>Mac</summary>
        System Settings &rsaquo; Wi-Fi &rsaquo; Details on the DIRECT-TX network &rsaquo; Proxies &rsaquo;
        <b>Automatic proxy configuration</b>: <code>$pac</code>.</details>
        <details><summary>Linux (GNOME / KDE)</summary>
        Settings &rsaquo; Network &rsaquo; Network Proxy &rsaquo; <b>Automatic</b>, URL <code>$pac</code>.</details>
        <details><summary>PlayStation 4 / 5</summary>
        Settings &rsaquo; Network &rsaquo; Set Up Internet Connection &rsaquo; pick the DIRECT-TX network &rsaquo;
        Advanced Settings &rsaquo; Proxy Server &rsaquo; <b>Use</b>: address <code>$host</code>, port <code>$httpP</code>.</details>
        <details><summary>Nintendo Switch</summary>
        System Settings &rsaquo; Internet &rsaquo; Internet Settings &rsaquo; the DIRECT-TX network &rsaquo; Change Settings &rsaquo;
        Proxy Settings &rsaquo; <b>On</b>: server <code>$host</code>, port <code>$httpP</code>.</details>
        <details><summary>Fire TV / Android TV / Google TV</summary>
        No proxy option in the menus. Turn on Developer options &rsaquo; ADB debugging on the TV, then from a computer
        on this same network run:<br>
        <code>adb connect &lt;TV-IP&gt;</code><br>
        <code>adb shell settings put global http_proxy $proxy</code><br>
        To undo later: <code>adb shell settings put global http_proxy :0</code></details>
        <details><summary class="no">Roku, Xbox, most Samsung / LG smart TVs</summary>
        These have no proxy setting, so they can't use the phone's data this way.</details>
        <p style="opacity:.75">Some apps and games ignore proxy settings; those apps won't get internet. The device may also
        say this Wi-Fi has "no internet" &mdash; choose to stay connected anyway.</p>
        </body></html>
        """.trimIndent()
    }
}
