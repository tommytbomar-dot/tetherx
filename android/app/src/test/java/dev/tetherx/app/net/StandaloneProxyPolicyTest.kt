package dev.tetherx.app.net

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.SocketTimeoutException
import java.nio.charset.StandardCharsets
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import kotlin.concurrent.thread

/** Policy enforcement, rate limiting and connection caps in [StandaloneProxyServer]. */
class StandaloneProxyPolicyTest {
    private class LoopbackOutbound : OutboundNetwork {
        val resolved = CopyOnWriteArrayList<String>()
        override fun bindSocket(socket: Socket) {}
        override fun bindSocket(socket: DatagramSocket) {}
        override fun resolveAllByName(host: String): Array<InetAddress> {
            resolved.add(host)
            return arrayOf(InetAddress.getLoopbackAddress())
        }
    }

    /** Mutable test policy. */
    private class TestPolicy : ClientPolicy {
        @Volatile var device = PolicyDecision.ALLOW
        @Volatile var blockedHosts = setOf<String>()
        @Volatile var rate = 0L
        val calls = AtomicInteger(0)
        override fun decide(clientIp: String, host: String?): PolicyDecision {
            calls.incrementAndGet()
            if (device != PolicyDecision.ALLOW) return device
            return if (host != null && host in blockedHosts) PolicyDecision.BLOCK_HOST else PolicyDecision.ALLOW
        }
        override fun bytesPerSecondLimit(clientIp: String): Long = rate
    }

    private lateinit var origin: ServerSocket
    private val outbound = LoopbackOutbound()
    private var proxy: StandaloneProxyServer? = null
    @Volatile private var bodySize = 5

    @Before
    fun setUp() {
        origin = ServerSocket(0, 50, InetAddress.getLoopbackAddress())
        thread(isDaemon = true) {
            while (!origin.isClosed) {
                val s = runCatching { origin.accept() }.getOrNull() ?: break
                thread(isDaemon = true) {
                    s.use { sock ->
                        val head = readHead(sock.getInputStream())
                        val out = sock.getOutputStream()
                        if (head == "PING") {
                            out.write("PONG".toByteArray()); out.flush(); return@use
                        }
                        val body = ByteArray(bodySize) { 'x'.code.toByte() }
                        out.write("HTTP/1.1 200 OK\r\nContent-Length: ${body.size}\r\nConnection: close\r\n\r\n".toByteArray())
                        out.write(body)
                        out.flush()
                    }
                }
            }
        }
    }

    @After
    fun tearDown() {
        proxy?.stop()
        origin.close()
    }

    private fun startProxy(
        policy: ClientPolicy,
        perClient: Int = StandaloneProxyServer.DEFAULT_MAX_CONNECTIONS_PER_CLIENT,
        total: Int = StandaloneProxyServer.DEFAULT_MAX_CONNECTIONS_TOTAL,
    ): StandaloneProxyServer =
        StandaloneProxyServer(
            httpPort = 0,
            socksPort = 0,
            outboundNetworkProvider = { outbound },
            policyProvider = { policy },
            maxConnectionsPerClient = perClient,
            maxConnectionsTotal = total,
            // These tests relay to a loopback origin, which the SSRF guard refuses by design.
            destinationGuard = DestinationGuard.DISABLED,
        ).also { it.start(); proxy = it }

    private fun readHead(input: InputStream): String {
        val out = ByteArrayOutputStream()
        while (true) {
            val b = input.read()
            if (b < 0) break
            out.write(b)
            val s = out.toString(StandardCharsets.ISO_8859_1.name())
            if (s.endsWith("\r\n\r\n") || s == "PING") break
        }
        return out.toString(StandardCharsets.ISO_8859_1.name())
    }

    private fun connectTo(port: Int): Socket = Socket().apply {
        soTimeout = 5_000
        connect(InetSocketAddress(InetAddress.getLoopbackAddress(), port), 5_000)
    }

    private fun httpGet(p: StandaloneProxyServer, host: String): String =
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write(
                "GET http://$host:${origin.localPort}/ HTTP/1.1\r\nHost: $host:${origin.localPort}\r\n\r\n".toByteArray(),
            )
            c.getInputStream().readBytes().toString(StandardCharsets.UTF_8)
        }

    private fun httpConnect(p: StandaloneProxyServer, host: String): String =
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("CONNECT $host:${origin.localPort} HTTP/1.1\r\nHost: $host\r\n\r\n".toByteArray())
            readHead(c.getInputStream())
        }

    private fun socksConnectReply(p: StandaloneProxyServer, host: String): Int =
        connectTo(p.boundSocksPort).use { c ->
            val out = c.getOutputStream()
            val input = c.getInputStream()
            out.write(byteArrayOf(5, 1, 0))
            assertEquals(5, input.read()); assertEquals(0, input.read())
            val name = host.toByteArray()
            val port = origin.localPort
            out.write(byteArrayOf(5, 1, 0, 3, name.size.toByte()) + name + byteArrayOf((port shr 8).toByte(), port.toByte()))
            readN(input, 10)[1].toInt()
        }

    private fun readN(input: InputStream, n: Int): ByteArray {
        val b = ByteArray(n); var off = 0
        while (off < n) { val r = input.read(b, off, n - off); if (r < 0) error("eof after $off"); off += r }
        return b
    }

    @Test
    fun pausedDeviceIsRefusedEverywhere() {
        val policy = TestPolicy().apply { device = PolicyDecision.BLOCK_DEVICE }
        val p = startProxy(policy)
        val get = httpGet(p, "site.test")
        assertTrue(get, get.startsWith("HTTP/1.1 403"))
        assertTrue(get.contains("This device is paused by the phone owner"))
        assertTrue(httpConnect(p, "site.test").startsWith("HTTP/1.1 403"))
        assertEquals(0x02, socksConnectReply(p, "site.test"))
        // UDP ASSOCIATE is refused too.
        connectTo(p.boundSocksPort).use { c ->
            c.getOutputStream().write(byteArrayOf(5, 1, 0))
            readN(c.getInputStream(), 2)
            c.getOutputStream().write(byteArrayOf(5, 3, 0, 1, 0, 0, 0, 0, 0, 0))
            assertEquals(0x02, readN(c.getInputStream(), 10)[1].toInt())
        }
        assertTrue(outbound.resolved.isEmpty()) // never touched the uplink
        assertEquals(0L, p.blockedHostCount)
        // The local setup page still works for a paused device.
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("GET /proxy.pac HTTP/1.1\r\nHost: 192.168.49.1\r\n\r\n".toByteArray())
            assertTrue(c.getInputStream().readBytes().toString(StandardCharsets.UTF_8).startsWith("HTTP/1.1 200"))
        }
    }

    @Test
    fun capReachedShowsLimitPage() {
        val policy = TestPolicy().apply { device = PolicyDecision.CAP_REACHED }
        val p = startProxy(policy)
        val get = httpGet(p, "site.test")
        assertTrue(get, get.startsWith("HTTP/1.1 403"))
        assertTrue(get.contains("Daily data limit reached"))
        assertEquals(0x02, socksConnectReply(p, "site.test"))
        // Lifting the cap takes effect on the next request.
        policy.device = PolicyDecision.ALLOW
        assertTrue(httpGet(p, "site.test").startsWith("HTTP/1.1 200"))
    }

    @Test
    fun blockedHostsAreRefusedAndCounted() {
        val policy = TestPolicy().apply { blockedHosts = setOf("ads.test") }
        val p = startProxy(policy)
        assertTrue(httpGet(p, "ads.test").startsWith("HTTP/1.1 403"))
        assertTrue(httpConnect(p, "ads.test").startsWith("HTTP/1.1 403"))
        assertEquals(0x02, socksConnectReply(p, "ads.test"))
        assertTrue(httpGet(p, "good.test").startsWith("HTTP/1.1 200"))
        assertEquals(0x00, socksConnectReply(p, "good.test"))
        assertEquals(3L, p.blockedHostCount)
        assertEquals(3L, p.clientStats().single { it.address == "127.0.0.1" }.blockedHosts)
        assertTrue("ads.test" !in outbound.resolved)
    }

    @Test
    fun adBlockEngineEndToEnd() {
        val engine = ProxyPolicyEngine(
            profiles = { emptyMap() },
            todayBytes = { 0L },
            adBlockEnabled = { true },
            blocklist = HostBlocklist.of(listOf("ads.test")),
        )
        val p = startProxy(engine)
        assertTrue(httpGet(p, "x.y.ads.test").startsWith("HTTP/1.1 403"))
        assertTrue(httpGet(p, "news.test").startsWith("HTTP/1.1 200"))
        assertEquals(1L, p.blockedHostCount)
    }

    @Test
    fun udpToBlockedDestinationIsDropped() {
        val echo = DatagramSocket(0, InetAddress.getLoopbackAddress())
        thread(isDaemon = true) {
            val buf = ByteArray(2048)
            while (!echo.isClosed) {
                val pk = DatagramPacket(buf, buf.size)
                runCatching { echo.receive(pk) }.getOrNull() ?: break
                echo.send(DatagramPacket(buf, pk.length, pk.address, pk.port))
            }
        }
        val policy = TestPolicy().apply { blockedHosts = setOf("bad.example") }
        val p = startProxy(policy)
        connectTo(p.boundSocksPort).use { ctl ->
            ctl.getOutputStream().write(byteArrayOf(5, 1, 0))
            readN(ctl.getInputStream(), 2)
            ctl.getOutputStream().write(byteArrayOf(5, 3, 0, 1, 0, 0, 0, 0, 0, 0))
            val rep = readN(ctl.getInputStream(), 10)
            assertEquals(0, rep[1].toInt())
            val relayPort = ((rep[8].toInt() and 0xFF) shl 8) or (rep[9].toInt() and 0xFF)
            DatagramSocket(0, InetAddress.getLoopbackAddress()).use { udp ->
                udp.soTimeout = 1500
                fun send(host: String) {
                    val name = host.toByteArray()
                    val pkt = ByteArrayOutputStream().apply {
                        write(byteArrayOf(0, 0, 0, 3, name.size.toByte())); write(name)
                        write(echo.localPort shr 8); write(echo.localPort and 0xFF); write("hi".toByteArray())
                    }.toByteArray()
                    udp.send(DatagramPacket(pkt, pkt.size, InetAddress.getLoopbackAddress(), relayPort))
                }
                val buf = ByteArray(2048)
                send("bad.example")
                val dropped = try { udp.receive(DatagramPacket(buf, buf.size)); false } catch (_: SocketTimeoutException) { true }
                assertTrue("blocked datagram was relayed", dropped)
                send("good.example")
                udp.receive(DatagramPacket(buf, buf.size)) // throws if dropped
            }
        }
        echo.close()
    }

    @Test
    fun speedLimitThrottlesDownload() {
        bodySize = 300_000
        val policy = TestPolicy().apply { rate = 100_000L }
        val p = startProxy(policy)
        val t0 = System.nanoTime()
        val resp = httpGet(p, "big.test")
        val secs = (System.nanoTime() - t0) / 1e9
        assertTrue(resp.startsWith("HTTP/1.1 200"))
        assertTrue(resp.length > 300_000)
        val expected = (300_000 - RateLimiter.burstFor(100_000L)).toDouble() / 100_000
        assertTrue("took $secs s, expected ~$expected s", secs > expected * 0.8 && secs < expected * 1.2)
    }

    @Test
    fun perClientConnectionCapAnswers503AndSocks01() {
        val p = startProxy(TestPolicy(), perClient = 2)
        // Two idle connections hold both slots (they sit in header parsing).
        val holders = listOf(connectTo(p.boundHttpPort), connectTo(p.boundSocksPort))
        try {
            Thread.sleep(200)
            val resp = httpGet(p, "site.test")
            assertTrue(resp, resp.startsWith("HTTP/1.1 503"))
            assertEquals(0x01, socksConnectReply(p, "site.test"))
        } finally {
            holders.forEach { it.close() }
        }
        // Slots are released when connections end.
        val deadline = System.currentTimeMillis() + 3000
        var ok = false
        while (!ok && System.currentTimeMillis() < deadline) {
            ok = httpGet(p, "site.test").startsWith("HTTP/1.1 200")
            if (!ok) Thread.sleep(50)
        }
        assertTrue(ok)
    }

    @Test
    fun totalConnectionCap() {
        val p = startProxy(ClientPolicy.AllowAll, perClient = 100, total = 1)
        connectTo(p.boundHttpPort).use {
            Thread.sleep(200)
            assertTrue(httpGet(p, "site.test").startsWith("HTTP/1.1 503"))
        }
    }

    @Test
    fun allowAllIsUntouched() {
        val p = startProxy(ClientPolicy.AllowAll)
        assertTrue(httpGet(p, "site.test").startsWith("HTTP/1.1 200"))
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("CONNECT t.test:${origin.localPort} HTTP/1.1\r\n\r\n".toByteArray())
            assertTrue(readHead(c.getInputStream()).startsWith("HTTP/1.1 200"))
            c.getOutputStream().write("PING".toByteArray())
            assertEquals("PONG", String(readN(c.getInputStream(), 4)))
        }
        assertEquals(0x00, socksConnectReply(p, "s.test"))
        assertEquals(0L, p.blockedHostCount)
        assertTrue(p.clientStats().all { it.blockedHosts == 0L })
    }

    @Test
    fun allowingPolicyBehavesLikeAllowAll() {
        val policy = TestPolicy()
        val p = startProxy(policy)
        assertTrue(httpGet(p, "site.test").endsWith("xxxxx"))
        assertEquals(0x00, socksConnectReply(p, "s.test"))
        assertTrue(policy.calls.get() >= 2)
    }
}
