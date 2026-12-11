package dev.tetherx.app.net

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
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
import java.nio.charset.StandardCharsets
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.concurrent.thread

class StandaloneProxyServerTest {
    private class LoopbackOutbound : OutboundNetwork {
        val resolved = CopyOnWriteArrayList<String>()
        var tcpBinds = 0
        override fun bindSocket(socket: Socket) { tcpBinds++ }
        override fun bindSocket(socket: DatagramSocket) {}
        override fun resolveAllByName(host: String): Array<InetAddress> {
            resolved.add(host)
            return arrayOf(InetAddress.getLoopbackAddress())
        }
    }

    private lateinit var origin: ServerSocket
    private val originRequests = CopyOnWriteArrayList<String>()
    private val outbound = LoopbackOutbound()
    private var proxy: StandaloneProxyServer? = null

    @Before
    fun setUp() {
        origin = ServerSocket(0, 50, InetAddress.getLoopbackAddress())
        thread(isDaemon = true) {
            while (!origin.isClosed) {
                val s = runCatching { origin.accept() }.getOrNull() ?: break
                thread(isDaemon = true) {
                    s.use { sock ->
                        val head = readHead(sock.getInputStream())
                        if (head.startsWith("PING")) {
                            // raw tunnel echo test
                            sock.getOutputStream().write("PONG".toByteArray())
                            sock.getOutputStream().flush()
                            return@use
                        }
                        originRequests.add(head)
                        val body = "hello"
                        sock.getOutputStream().write(
                            "HTTP/1.1 200 OK\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n$body"
                                .toByteArray(),
                        )
                        sock.getOutputStream().flush()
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

    private fun startProxy(filter: (InetAddress) -> Boolean = StandaloneProxyServer::isAllowedClientAddress): StandaloneProxyServer =
        StandaloneProxyServer(
            httpPort = 0,
            socksPort = 0,
            outboundNetworkProvider = { outbound },
            pacHostProvider = { "192.168.49.1" },
            mobileUserAgentProvider = { "TestMobileUA/1.0" },
            clientFilter = filter,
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

    private fun connectTo(port: Int): Socket =
        Socket().apply {
            soTimeout = 5_000
            connect(InetSocketAddress(InetAddress.getLoopbackAddress(), port), 5_000)
        }

    @Test
    fun plainHttpIsRewrittenAndForwarded() {
        val p = startProxy()
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write(
                ("GET http://example.test:${origin.localPort}/path?q=1 HTTP/1.1\r\n" +
                    "Host: example.test:${origin.localPort}\r\n" +
                    "User-Agent: DesktopUA\r\n" +
                    "Proxy-Connection: keep-alive\r\n" +
                    "X-Forwarded-For: 10.0.0.9\r\n\r\n").toByteArray(),
            )
            val resp = c.getInputStream().readBytes().toString(StandardCharsets.UTF_8)
            assertTrue(resp, resp.startsWith("HTTP/1.1 200 OK"))
            assertTrue(resp.endsWith("hello"))
        }
        val req = originRequests.single()
        assertTrue(req, req.startsWith("GET /path?q=1 HTTP/1.1\r\n"))
        assertTrue(req.contains("User-Agent: TestMobileUA/1.0"))
        assertFalse(req.contains("DesktopUA"))
        assertFalse(req.contains("Proxy-Connection", ignoreCase = true))
        assertFalse(req.contains("X-Forwarded-For", ignoreCase = true))
        assertTrue(req.contains("Connection: close"))
        assertEquals(listOf("example.test"), outbound.resolved.toList())
        assertTrue(outbound.tcpBinds >= 1)
    }

    @Test
    fun connectTunnelsBytes() {
        val p = startProxy()
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("CONNECT secure.test:${origin.localPort} HTTP/1.1\r\nHost: secure.test\r\n\r\n".toByteArray())
            val head = readHead(c.getInputStream())
            assertTrue(head, head.startsWith("HTTP/1.1 200"))
            c.getOutputStream().write("PING".toByteArray())
            c.getOutputStream().flush()
            val reply = ByteArray(4)
            var off = 0
            while (off < 4) {
                val n = c.getInputStream().read(reply, off, 4 - off)
                if (n < 0) break
                off += n
            }
            assertEquals("PONG", String(reply, 0, off))
        }
    }

    @Test
    fun socks5DomainConnect() {
        val p = startProxy()
        connectTo(p.boundSocksPort).use { c ->
            val out = c.getOutputStream()
            val input = c.getInputStream()
            out.write(byteArrayOf(5, 1, 0))
            assertEquals(5, input.read()); assertEquals(0, input.read())
            val host = "socks.test".toByteArray()
            val port = origin.localPort
            out.write(byteArrayOf(5, 1, 0, 3, host.size.toByte()) + host + byteArrayOf((port shr 8).toByte(), port.toByte()))
            val reply = ByteArray(10)
            var off = 0
            while (off < 10) { off += input.read(reply, off, 10 - off).also { require(it > 0) } }
            assertEquals(0, reply[1].toInt())
            out.write("PING".toByteArray())
            assertEquals("PONG", String(input.readBytes()))
        }
        assertTrue(outbound.resolved.contains("socks.test"))
    }

    @Test
    fun servesPacScript() {
        val p = startProxy()
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("GET /proxy.pac HTTP/1.1\r\nHost: 192.168.49.1\r\n\r\n".toByteArray())
            val resp = c.getInputStream().readBytes().toString(StandardCharsets.UTF_8)
            assertTrue(resp.contains("application/x-ns-proxy-autoconfig"))
            assertTrue(resp.contains("PROXY 192.168.49.1:${p.boundHttpPort}"))
            assertTrue(resp.contains("SOCKS5 192.168.49.1:${p.boundSocksPort}"))
        }
    }

    @Test
    fun servesDeviceSetupPage() {
        val p = startProxy()
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("GET / HTTP/1.1\r\nHost: 192.168.49.1\r\n\r\n".toByteArray())
            val resp = c.getInputStream().readBytes().toString(StandardCharsets.UTF_8)
            assertTrue(resp.startsWith("HTTP/1.1 200"))
            assertTrue(resp.contains("http://192.168.49.1:${p.boundHttpPort}/proxy.pac"))
            assertTrue(resp.contains("settings put global http_proxy 192.168.49.1:${p.boundHttpPort}"))
            assertTrue(resp.contains("PlayStation"))
        }
    }

    @Test
    fun rejectedClientsAreDropped() {
        val p = startProxy(filter = { false })
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("GET /proxy.pac HTTP/1.1\r\n\r\n".toByteArray())
            assertEquals(-1, c.getInputStream().read())
        }
        assertTrue(originRequests.isEmpty())
    }

    @Test
    fun noUplinkReturns503ForConnect() {
        val p = StandaloneProxyServer(httpPort = 0, socksPort = 0, outboundNetworkProvider = { null })
            .also { it.start(); proxy = it }
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("CONNECT a.test:443 HTTP/1.1\r\n\r\n".toByteArray())
            val resp = c.getInputStream().readBytes().toString(StandardCharsets.UTF_8)
            assertTrue(resp, resp.startsWith("HTTP/1.1 503"))
        }
    }

    @Test
    fun clientAddressPolicy() {
        fun a(s: String) = InetAddress.getByName(s)
        assertTrue(StandaloneProxyServer.isAllowedClientAddress(a("127.0.0.1")))
        assertTrue(StandaloneProxyServer.isAllowedClientAddress(a("::1")))
        assertTrue(StandaloneProxyServer.isAllowedClientAddress(a("192.168.49.23")))
        assertFalse(StandaloneProxyServer.isAllowedClientAddress(a("192.168.1.5")))
        assertFalse(StandaloneProxyServer.isAllowedClientAddress(a("10.0.0.2")))
        assertFalse(StandaloneProxyServer.isAllowedClientAddress(a("100.64.3.4")))
        assertFalse(StandaloneProxyServer.isAllowedClientAddress(a("8.8.8.8")))
    }

    @Test
    fun socks5UdpAssociateRelaysDatagramsBothWays() {
        val echo = DatagramSocket(0, InetAddress.getLoopbackAddress())
        thread(isDaemon = true) {
            val buf = ByteArray(2048)
            while (!echo.isClosed) {
                val p = DatagramPacket(buf, buf.size)
                runCatching { echo.receive(p) }.getOrNull() ?: break
                val reply = ("ECHO:" + String(buf, 0, p.length)).toByteArray()
                echo.send(DatagramPacket(reply, reply.size, p.address, p.port))
            }
        }
        val px = startProxy()
        connectTo(px.boundSocksPort).use { ctl ->
            val out = ctl.getOutputStream()
            val inp = ctl.getInputStream()
            out.write(byteArrayOf(5, 1, 0)); out.flush()
            assertEquals(0, readN(inp, 2)[1].toInt())
            out.write(byteArrayOf(5, 3, 0, 1, 0, 0, 0, 0, 0, 0)); out.flush()
            val rep = readN(inp, 10)
            assertEquals(0, rep[1].toInt())
            val relayPort = ((rep[8].toInt() and 0xFF) shl 8) or (rep[9].toInt() and 0xFF)
            assertTrue(relayPort > 0)

            DatagramSocket(0, InetAddress.getLoopbackAddress()).use { udp ->
                udp.soTimeout = 3000
                val name = "game.example".toByteArray()
                val payload = "hi".toByteArray()
                val pkt = ByteArrayOutputStream().apply {
                    write(byteArrayOf(0, 0, 0, 3, name.size.toByte())); write(name)
                    write(echo.localPort shr 8); write(echo.localPort and 0xFF); write(payload)
                }.toByteArray()
                udp.send(DatagramPacket(pkt, pkt.size, InetAddress.getLoopbackAddress(), relayPort))
                val buf = ByteArray(2048)
                val resp = DatagramPacket(buf, buf.size)
                udp.receive(resp)
                val hdr = StandaloneProxyServer.parseSocksUdpHeader(buf, resp.length)
                assertNotNull(hdr)
                assertEquals(echo.localPort, hdr!!.port)
                assertEquals("ECHO:hi", String(buf, hdr.headerLength, resp.length - hdr.headerLength))
                assertTrue(outbound.resolved.contains("game.example"))
            }
        }
        echo.close()
    }

    @Test
    fun perDeviceUsageIsCounted() {
        val px = startProxy()
        connectTo(px.boundHttpPort).use { s ->
            s.getOutputStream().write(
                "GET http://localhost:${origin.localPort}/x HTTP/1.1\r\nHost: localhost:${origin.localPort}\r\n\r\n".toByteArray(),
            )
            s.getOutputStream().flush()
            s.getInputStream().readBytes()
        }
        var stats = px.clientStats()
        val deadline = System.currentTimeMillis() + 2000
        while ((stats.isEmpty() || stats[0].rxBytes == 0L || stats[0].activeConnections != 0) && System.currentTimeMillis() < deadline) {
            Thread.sleep(20); stats = px.clientStats()
        }
        assertEquals(1, stats.size)
        assertEquals("127.0.0.1", stats[0].address)
        assertTrue(stats[0].rxBytes > 0)
        assertTrue(stats[0].txBytes > 0)
        assertEquals(0, stats[0].activeConnections)
        assertEquals("192.168.49.7", StandaloneProxyServer.displayHost(InetAddress.getByName("::ffff:192.168.49.7")))
    }

    @Test
    fun socksUdpHeaderRejectsFragmentsAndJunk() {
        assertNull(StandaloneProxyServer.parseSocksUdpHeader(byteArrayOf(0, 0, 1, 1, 1, 2, 3, 4, 0, 53), 10))
        assertNull(StandaloneProxyServer.parseSocksUdpHeader(byteArrayOf(0, 0, 0, 1, 1, 2), 6))
        assertNull(StandaloneProxyServer.parseSocksUdpHeader(byteArrayOf(0, 0, 0, 9, 1, 2, 3, 4, 0, 53), 10))
        val ok = StandaloneProxyServer.parseSocksUdpHeader(byteArrayOf(0, 0, 0, 1, 8, 8, 8, 8, 0, 53, 7), 11)
        assertEquals(53, ok!!.port)
        assertEquals(10, ok.headerLength)
        assertTrue(StandaloneProxyServer.sameHost(InetAddress.getByName("::ffff:192.168.49.5"), InetAddress.getByName("192.168.49.5")))
    }

    private fun readN(input: InputStream, n: Int): ByteArray {
        val b = ByteArray(n); var off = 0
        while (off < n) { val r = input.read(b, off, n - off); if (r < 0) error("eof"); off += r }
        return b
    }
}
