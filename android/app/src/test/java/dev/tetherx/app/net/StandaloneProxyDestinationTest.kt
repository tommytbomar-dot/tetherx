package dev.tetherx.app.net

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet6Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.SocketAddress
import java.net.SocketTimeoutException
import java.nio.charset.StandardCharsets
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.concurrent.thread

/**
 * SSRF guard ([DestinationGuard]) and the accept-side interface check in [StandaloneProxyServer].
 * Names resolve to fixed addresses, and the injected connector records the address the proxy
 * dialed, then really connects to a loopback origin, so "public" destinations can be relayed.
 */
class StandaloneProxyDestinationTest {
    private val loopback: InetAddress = InetAddress.getLoopbackAddress()
    private val publicIp: InetAddress = InetAddress.getByName("93.184.216.34")

    private inner class MapOutbound : OutboundNetwork {
        val resolved = CopyOnWriteArrayList<String>()
        override fun bindSocket(socket: Socket) {}
        override fun bindSocket(socket: DatagramSocket) {}
        override fun resolveAllByName(host: String): Array<InetAddress> {
            resolved.add(host)
            return when (host) {
                "public.test" -> arrayOf(publicIp)
                "loop.test" -> arrayOf(loopback)
                "group.test" -> arrayOf(InetAddress.getByName("192.168.49.1"))
                "lan.test" -> arrayOf(InetAddress.getByName("10.0.0.5"))
                "own.test" -> arrayOf(InetAddress.getByName("203.0.113.9"))
                "mixed.test" -> arrayOf(loopback, InetAddress.getByName("192.168.49.1"), publicIp)
                "mapped.test" -> arrayOf(
                    Inet6Address.getByAddress(null, ByteArray(10) + byteArrayOf(-1, -1, 127, 0, 0, 1), -1),
                )
                else -> InetAddress.getAllByName(host) // IP literals only; never real DNS here
            }
        }
    }

    private lateinit var origin: ServerSocket
    private lateinit var echo: DatagramSocket
    private val outbound = MapOutbound()
    private val dialed = CopyOnWriteArrayList<InetAddress>()
    private val udpSentTo = CopyOnWriteArrayList<InetAddress>()
    private var proxy: StandaloneProxyServer? = null

    @Before
    fun setUp() {
        origin = ServerSocket(0, 50, loopback)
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
                        out.write("HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello".toByteArray())
                        out.flush()
                    }
                }
            }
        }
        echo = DatagramSocket(0, loopback)
        thread(isDaemon = true) {
            val buf = ByteArray(2048)
            while (!echo.isClosed) {
                val p = DatagramPacket(buf, buf.size)
                runCatching { echo.receive(p) }.getOrNull() ?: break
                echo.send(DatagramPacket(buf, p.length, p.address, p.port))
            }
        }
    }

    @After
    fun tearDown() {
        proxy?.stop()
        origin.close()
        echo.close()
    }

    private fun startProxy(
        guard: DestinationGuard = DestinationGuard(ownAddresses = { listOf(InetAddress.getByName("203.0.113.9")) }),
        localFilter: (InetAddress) -> Boolean = StandaloneProxyServer::isAllowedLocalAddress,
    ): StandaloneProxyServer = StandaloneProxyServer(
        httpPort = 0,
        socksPort = 0,
        outboundNetworkProvider = { outbound },
        socketFactory = {
            object : Socket() {
                override fun connect(endpoint: SocketAddress, timeout: Int) {
                    dialed.add((endpoint as InetSocketAddress).address)
                    super.connect(InetSocketAddress(loopback, origin.localPort), timeout)
                }
            }
        },
        destinationGuard = guard,
        localAddressFilter = localFilter,
        datagramSocketFactory = {
            object : DatagramSocket() {
                override fun send(p: DatagramPacket) {
                    udpSentTo.add(p.address)
                    super.send(DatagramPacket(p.data, p.offset, p.length, loopback, echo.localPort))
                }
            }
        },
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
        connect(InetSocketAddress(loopback, port), 5_000)
    }

    private fun readN(input: InputStream, n: Int): ByteArray {
        val b = ByteArray(n); var off = 0
        while (off < n) { val r = input.read(b, off, n - off); if (r < 0) error("eof after $off"); off += r }
        return b
    }

    private fun httpConnect(p: StandaloneProxyServer, authority: String): String =
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("CONNECT $authority HTTP/1.1\r\nHost: $authority\r\n\r\n".toByteArray())
            readHead(c.getInputStream())
        }

    private fun httpGet(p: StandaloneProxyServer, url: String): String =
        connectTo(p.boundHttpPort).use { c ->
            val authority = url.removePrefix("http://").substringBefore('/')
            c.getOutputStream().write("GET $url HTTP/1.1\r\nHost: $authority\r\n\r\n".toByteArray())
            c.getInputStream().readBytes().toString(StandardCharsets.UTF_8)
        }

    /** SOCKS5 CONNECT; [addr] is a domain name, or 4/16 raw bytes for ATYP 1/4. */
    private fun socksConnect(p: StandaloneProxyServer, addr: Any, port: Int = origin.localPort): Int =
        connectTo(p.boundSocksPort).use { c ->
            val out = c.getOutputStream()
            val input = c.getInputStream()
            out.write(byteArrayOf(5, 1, 0))
            assertEquals(0, readN(input, 2)[1].toInt())
            val dst = when (addr) {
                is String -> byteArrayOf(3, addr.length.toByte()) + addr.toByteArray()
                is ByteArray -> byteArrayOf(if (addr.size == 4) 1 else 4) + addr
                else -> error("bad addr")
            }
            out.write(byteArrayOf(5, 1, 0) + dst + byteArrayOf((port shr 8).toByte(), port.toByte()))
            val code = readN(input, 10)[1].toInt()
            if (code == 0) {
                out.write("PING".toByteArray())
                assertEquals("PONG", String(readN(input, 4)))
            }
            code
        }

    @Test
    fun connectToLoopbackAndGroupOwnerIsRefusedWith403() {
        val p = startProxy()
        val port = origin.localPort
        for (authority in listOf(
            "127.0.0.1:$port", "192.168.49.1:$port", "loop.test:$port", "group.test:$port",
            "[::1]:$port", "mapped.test:$port", "own.test:$port", "10.1.2.3:$port", "lan.test:$port",
        )) {
            val head = httpConnect(p, authority)
            assertTrue("$authority -> $head", head.startsWith("HTTP/1.1 403"))
        }
        assertTrue("dialed $dialed", dialed.isEmpty())
    }

    @Test
    fun connectToPublicAddressIsRelayedToTheValidatedAddress() {
        val p = startProxy()
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("CONNECT public.test:${origin.localPort} HTTP/1.1\r\n\r\n".toByteArray())
            assertTrue(readHead(c.getInputStream()).startsWith("HTTP/1.1 200"))
            c.getOutputStream().write("PING".toByteArray())
            assertEquals("PONG", String(readN(c.getInputStream(), 4)))
        }
        assertEquals(listOf(publicIp), dialed.toList())
        assertEquals(listOf("public.test"), outbound.resolved.toList()) // resolved once, no re-lookup
    }

    @Test
    fun mixedAnswerConnectsOnlyToAllowedAddress() {
        val p = startProxy()
        assertTrue(httpConnect(p, "mixed.test:${origin.localPort}").startsWith("HTTP/1.1 200"))
        assertEquals(listOf(publicIp), dialed.toList())
    }

    @Test
    fun plainHttpForwardingIsGuarded() {
        val p = startProxy()
        val port = origin.localPort
        assertTrue(httpGet(p, "http://127.0.0.1:$port/x").startsWith("HTTP/1.1 403"))
        assertTrue(httpGet(p, "http://group.test:$port/x").startsWith("HTTP/1.1 403"))
        assertTrue(dialed.isEmpty())
        val ok = httpGet(p, "http://public.test:$port/x")
        assertTrue(ok, ok.startsWith("HTTP/1.1 200") && ok.endsWith("hello"))
        assertEquals(listOf(publicIp), dialed.toList())
    }

    @Test
    fun socksConnectIsGuardedWithReply02() {
        val p = startProxy()
        assertEquals(0x02, socksConnect(p, byteArrayOf(127, 0, 0, 1)))
        assertEquals(0x02, socksConnect(p, byteArrayOf(192.toByte(), 168.toByte(), 49, 1)))
        assertEquals(0x02, socksConnect(p, InetAddress.getByName("::1").address))
        assertEquals(0x02, socksConnect(p, "loop.test"))
        assertTrue(dialed.isEmpty())
        assertEquals(0x00, socksConnect(p, "public.test"))
        assertEquals(0x00, socksConnect(p, publicIp.address))
        assertEquals(listOf(publicIp, publicIp), dialed.toList())
    }

    @Test
    fun socksUdpDatagramsToLocalDestinationsAreDropped() {
        val p = startProxy()
        connectTo(p.boundSocksPort).use { ctl ->
            ctl.getOutputStream().write(byteArrayOf(5, 1, 0))
            readN(ctl.getInputStream(), 2)
            ctl.getOutputStream().write(byteArrayOf(5, 3, 0, 1, 0, 0, 0, 0, 0, 0))
            val rep = readN(ctl.getInputStream(), 10)
            assertEquals(0, rep[1].toInt())
            val relayPort = ((rep[8].toInt() and 0xFF) shl 8) or (rep[9].toInt() and 0xFF)
            DatagramSocket(0, loopback).use { udp ->
                udp.soTimeout = 1500
                fun send(dst: ByteArray) {
                    val pkt = dst + byteArrayOf((echo.localPort shr 8).toByte(), echo.localPort.toByte()) +
                        "hi".toByteArray()
                    udp.send(DatagramPacket(pkt, pkt.size, loopback, relayPort))
                }
                fun relayed(): Boolean = try {
                    udp.receive(DatagramPacket(ByteArray(2048), 2048)); true
                } catch (_: SocketTimeoutException) { false }

                send(byteArrayOf(0, 0, 0, 1, 127, 0, 0, 1))
                assertFalse("datagram to 127.0.0.1 was relayed", relayed())
                send(byteArrayOf(0, 0, 0, 3, 9) + "loop.test".toByteArray())
                assertFalse("datagram to loop.test was relayed", relayed())
                send(byteArrayOf(0, 0, 0, 1, 192.toByte(), 168.toByte(), 49, 7))
                assertFalse("datagram to a guest was relayed", relayed())
                assertTrue(udpSentTo.isEmpty())
                // The association still works for a public destination.
                send(byteArrayOf(0, 0, 0, 3, 11) + "public.test".toByteArray())
                assertTrue("datagram to public.test was dropped", relayed())
                assertEquals(listOf(publicIp), udpSentTo.toList())
            }
        }
    }

    @Test
    fun localNetworkEscapeHatch() {
        val p = startProxy(guard = DestinationGuard(allowLocalNetworkDestinations = true, ownAddresses = { emptyList() }))
        assertTrue(httpConnect(p, "lan.test:${origin.localPort}").startsWith("HTTP/1.1 200"))
        assertEquals(listOf(InetAddress.getByName("10.0.0.5")), dialed.toList())
        assertTrue(httpConnect(p, "loop.test:${origin.localPort}").startsWith("HTTP/1.1 403"))
        assertTrue(httpConnect(p, "group.test:${origin.localPort}").startsWith("HTTP/1.1 403"))
    }

    @Test
    fun setupPageThroughTheProxyIsServedLocally() {
        val p = startProxy()
        val page = httpGet(p, "http://192.168.49.1:${p.boundHttpPort}/")
        // "/" is the one-tap setup page; the old info page lives at /status.
        assertTrue(page, page.startsWith("HTTP/1.1 200") && page.contains("<title>TetherX setup</title>"))
        val status = httpGet(p, "http://192.168.49.1:${p.boundHttpPort}/status")
        assertTrue(status, status.startsWith("HTTP/1.1 200") && status.contains("TetherX phone proxy is running"))
        val pac = httpGet(p, "http://192.168.49.1:${p.boundHttpPort}/proxy.pac")
        assertTrue(pac.contains("application/x-ns-proxy-autoconfig"))
        // Any other path on the phone itself is a refused destination, not a self-loop.
        assertTrue(httpGet(p, "http://192.168.49.1:${p.boundHttpPort}/admin").startsWith("HTTP/1.1 403"))
        assertTrue(dialed.isEmpty())
    }

    @Test
    fun clientsMustArriveOnGroupOwnerAddressOrLoopback() {
        fun a(s: String) = InetAddress.getByName(s)
        assertTrue(StandaloneProxyServer.isAllowedLocalAddress(a("127.0.0.1")))
        assertTrue(StandaloneProxyServer.isAllowedLocalAddress(a("::1")))
        assertTrue(StandaloneProxyServer.isAllowedLocalAddress(a("192.168.49.1")))
        assertTrue(
            StandaloneProxyServer.isAllowedLocalAddress(
                Inet6Address.getByAddress(null, ByteArray(10) + byteArrayOf(-1, -1, 192.toByte(), 168.toByte(), 49, 1), -1),
            ),
        )
        assertFalse(StandaloneProxyServer.isAllowedLocalAddress(a("192.168.49.2")))
        assertFalse(StandaloneProxyServer.isAllowedLocalAddress(a("192.168.1.10")))
        assertFalse(StandaloneProxyServer.isAllowedLocalAddress(a("10.0.0.1")))
        assertFalse(StandaloneProxyServer.isAllowedLocalAddress(a("fe80::1")))

        // Wired into accept: a client on a non-group interface is dropped before any reply.
        val p = startProxy(localFilter = { false })
        connectTo(p.boundHttpPort).use { c ->
            c.getOutputStream().write("GET /proxy.pac HTTP/1.1\r\n\r\n".toByteArray())
            assertEquals(-1, c.getInputStream().read())
        }
    }
}
