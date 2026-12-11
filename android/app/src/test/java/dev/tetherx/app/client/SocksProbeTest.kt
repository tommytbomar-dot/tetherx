package dev.tetherx.app.client

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.InetAddress
import java.net.ServerSocket
import kotlin.concurrent.thread

class SocksProbeTest {

    @Test
    fun interpretsGreetingReplies() {
        assertEquals(SocksProbe.Result.Ok, SocksProbe.interpretGreetingReply(byteArrayOf(0x05, 0x00)))
        assertEquals(
            SocksProbe.Result.Failed("host requires a password"),
            SocksProbe.interpretGreetingReply(byteArrayOf(0x05, 0xFF.toByte())),
        )
        assertEquals(
            SocksProbe.Result.Failed("host wants an unsupported login method"),
            SocksProbe.interpretGreetingReply(byteArrayOf(0x05, 0x02)),
        )
        assertEquals(
            SocksProbe.Result.Failed("not a SOCKS5 server"),
            SocksProbe.interpretGreetingReply("HT".toByteArray()),
        )
        assertEquals(
            SocksProbe.Result.Failed("host closed the connection"),
            SocksProbe.interpretGreetingReply(byteArrayOf(0x05)),
        )
    }

    @Test
    fun describesAndroidConnectErrors() {
        assertTrue(SocksProbe.describeConnectFailure("failed to connect to /192.168.49.1 (port 1081): connect failed: ENETUNREACH (Network is unreachable)").contains("join the host's Wi-Fi"))
        assertTrue(SocksProbe.describeConnectFailure("connect failed: EHOSTUNREACH (No route to host)").contains("join the host's Wi-Fi"))
        assertTrue(SocksProbe.describeConnectFailure("connect failed: ECONNREFUSED (Connection refused)").contains("refused"))
        assertTrue(SocksProbe.describeConnectFailure(null).contains("refused"))
    }

    @Test
    fun probeSucceedsAgainstANoAuthSocks5Server() {
        fakeServer(byteArrayOf(0x05, 0x00)) { port ->
            assertEquals(SocksProbe.Result.Ok, SocksProbe.probe(HostEndpoint("127.0.0.1", port), timeoutMs = 2_000))
        }
    }

    @Test
    fun probeReportsAPasswordProtectedServer() {
        fakeServer(byteArrayOf(0x05, 0xFF.toByte())) { port ->
            assertEquals(
                SocksProbe.Result.Failed("host requires a password"),
                SocksProbe.probe(HostEndpoint("127.0.0.1", port), timeoutMs = 2_000),
            )
        }
    }

    @Test
    fun probeReportsASilentServerAsNoAnswer() {
        ServerSocket(0, 1, InetAddress.getLoopbackAddress()).use { server ->
            val accepted = thread { runCatching { server.accept().use { Thread.sleep(1_500) } } }
            val r = SocksProbe.probe(HostEndpoint("127.0.0.1", server.localPort), timeoutMs = 300)
            assertEquals(SocksProbe.Result.Failed("no answer"), r)
            accepted.join(3_000)
        }
    }

    @Test
    fun probeReportsAClosedPort() {
        val port = ServerSocket(0, 1, InetAddress.getLoopbackAddress()).use { it.localPort }
        val r = SocksProbe.probe(HostEndpoint("127.0.0.1", port), timeoutMs = 1_000)
        assertTrue("got $r", r is SocksProbe.Result.Failed)
    }

    /** One-shot server: reads the 3-byte greeting, checks it, replies [reply]. */
    private fun fakeServer(reply: ByteArray, block: (Int) -> Unit) {
        ServerSocket(0, 1, InetAddress.getLoopbackAddress()).use { server ->
            var greeting = ByteArray(0)
            val t = thread {
                runCatching {
                    server.accept().use { s ->
                        s.soTimeout = 2_000
                        val buf = ByteArray(3)
                        var n = 0
                        while (n < 3) {
                            val r = s.getInputStream().read(buf, n, 3 - n)
                            if (r < 0) break
                            n += r
                        }
                        greeting = buf.copyOf(n)
                        s.getOutputStream().apply { write(reply); flush() }
                    }
                }
            }
            block(server.localPort)
            t.join(3_000)
            assertEquals(listOf<Byte>(0x05, 0x01, 0x00), greeting.toList())
        }
    }
}
