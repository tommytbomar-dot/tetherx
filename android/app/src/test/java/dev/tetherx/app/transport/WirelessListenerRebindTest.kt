package dev.tetherx.app.transport

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import javax.net.ssl.SSLContext

/** Rebinding the bridge listener to the laptop-hotspot address (HotspotJoiner). */
class WirelessListenerRebindTest {

    private fun listener() = WirelessTransportListener(
        onClientConnected = { _, _ -> },
        port = 0,
        tlsProvider = { SSLContext.getDefault() to "fp" },
    )

    private fun tcpConnects(host: String, port: Int): Boolean = runCatching {
        Socket().use { it.connect(InetSocketAddress(host, port), 2_000) }
        true
    }.getOrDefault(false)

    private fun acceptThreads(): Int = Thread.getAllStackTraces().keys.count { it.name == "tx-wifi-accept" && it.isAlive }

    @Test
    fun rebindMovesSocketAndOldAcceptLoopExits() {
        val before = acceptThreads()
        val l = listener()
        l.start()
        try {
            val loopback = InetAddress.getByName("127.0.0.1")
            assertTrue(l.bindTo(loopback))
            assertTrue(l.isRunning)
            assertTrue(tcpConnects("127.0.0.1", l.boundPort))
            // Same address again: nothing to do.
            assertFalse(l.bindTo(loopback))
            // Back to all interfaces.
            assertTrue(l.bindTo(null))
            assertTrue(tcpConnects("127.0.0.1", l.boundPort))
            // The replaced sockets' accept loops must end, not spin on a closed socket.
            val deadline = System.currentTimeMillis() + 3_000
            while (acceptThreads() > before + 1 && System.currentTimeMillis() < deadline) Thread.sleep(20)
            assertEquals(before + 1, acceptThreads())
        } finally {
            l.stop()
        }
    }

    @Test
    fun unbindableAddressFallsBackToAllInterfaces() {
        val l = listener()
        l.start()
        try {
            // TEST-NET-3: not assigned to this machine, so bind fails.
            l.bindTo(InetAddress.getByName("203.0.113.7"))
            assertTrue(l.isRunning)
            assertTrue(tcpConnects("127.0.0.1", l.boundPort))
        } finally {
            l.stop()
        }
    }

    @Test
    fun bindToBeforeStartOnlyRecordsAddress() {
        val l = listener()
        assertFalse(l.bindTo(InetAddress.getByName("127.0.0.1")))
        assertFalse(l.isRunning)
        l.start()
        try {
            assertTrue(tcpConnects("127.0.0.1", l.boundPort))
        } finally {
            l.stop()
        }
    }
}
