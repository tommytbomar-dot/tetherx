package dev.tetherx.app.net

import dev.tetherx.app.proto.TxProto
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.Socket
import java.net.SocketAddress
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** A connect storm must be refused past the cap, never grow threads without bound (ANR fix). */
class ForwardProxyThreadCapTest {

    private class NoopNetwork : OutboundNetwork {
        override fun bindSocket(socket: Socket) = Unit
        override fun bindSocket(socket: DatagramSocket) = Unit
    }

    @Test
    fun tcpOpenStormIsRefusedPastThreadCap() {
        val release = CountDownLatch(1)
        val acks = ConcurrentHashMap<Int, Long>()
        val extra = 64
        val total = ForwardProxyEngine.MAX_TCP_THREADS + extra
        val refused = CountDownLatch(extra)
        val engine = ForwardProxyEngine(
            outboundNetworkProvider = { NoopNetwork() },
            frameSink = object : FrameSink {
                override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean {
                    acks[streamId] = statusCode
                    if (statusCode != ForwardProxyEngine.STATUS_OK) refused.countDown()
                    return true
                }
                override fun sendTcpData(streamId: Int, data: ByteArray) = true
                override fun sendTcpWindow(streamId: Int, creditDelta: Long) = true
                override fun sendTcpClose(streamId: Int, closeFlags: Byte) = true
                override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload) = true
                override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload) = true
            },
            socketFactory = {
                object : Socket() {
                    // Simulates a slow/blackholed destination: connect hangs until released.
                    override fun connect(endpoint: SocketAddress?, timeout: Int) {
                        release.await(30, TimeUnit.SECONDS)
                        throw java.net.SocketTimeoutException("test")
                    }
                }
            },
        )
        try {
            for (id in 1..total) {
                engine.handleTcpOpen(
                    id,
                    TxProto.TcpOpenPayload(InetAddress.getByAddress(byteArrayOf(10, 0, 0, 1)), 443),
                )
            }
            assertTrue("streams past the cap must be refused", refused.await(5, TimeUnit.SECONDS))
            val relayThreads = Thread.getAllStackTraces().keys.count { it.name.startsWith("tx-fwd-tcp-") }
            assertTrue("relay threads $relayThreads exceed cap", relayThreads <= ForwardProxyEngine.MAX_TCP_THREADS)
            assertEquals(extra, acks.values.count { it != ForwardProxyEngine.STATUS_OK })
        } finally {
            release.countDown()
            engine.closeAll()
        }
    }
}
