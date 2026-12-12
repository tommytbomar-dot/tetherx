package dev.tetherx.app.net

import dev.tetherx.app.proto.ResumeProto
import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.io.PipedInputStream
import java.io.PipedOutputStream
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.Socket
import java.net.SocketAddress
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean

class ForwardProxyResumeTest {
    private class Net : OutboundNetwork {
        override fun bindSocket(socket: Socket) {}
        override fun bindSocket(socket: DatagramSocket) {}
    }

    private class FakeSocket(val input: InputStream, val output: OutputStream) : Socket() {
        val closedFlag = AtomicBoolean(false)
        override fun connect(endpoint: SocketAddress?, timeout: Int) {}
        override fun getInputStream() = input
        override fun getOutputStream() = output
        override fun close() { closedFlag.set(true); runCatching { input.close() } }
        override fun isClosed() = closedFlag.get()
    }

    private class Rec : FrameSink {
        val frames = CopyOnWriteArrayList<TxFrame>()
        override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long) =
            frames.add(TxFrame(type = TxProto.TYPE_TCP_OPEN_ACK, streamId = streamId))
        override fun sendTcpData(streamId: Int, data: ByteArray) =
            frames.add(TxFrame(type = TxProto.TYPE_TCP_DATA, streamId = streamId, payload = data))
        override fun sendTcpWindow(streamId: Int, creditDelta: Long) = frames.add(TxProto.encodeTcpWindow(streamId, creditDelta))
        override fun sendTcpClose(streamId: Int, closeFlags: Byte) = frames.add(TxProto.encodeTcpClose(streamId, closeFlags))
        override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload) = true
        override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload) = true
        override fun sendCtrlFrame(frame: TxFrame) = frames.add(frame)
        fun data(): String = frames.filter { it.type == TxProto.TYPE_TCP_DATA }
            .fold(ByteArrayOutputStream()) { o, f -> o.write(f.payload); o }.toString(Charsets.UTF_8)
    }

    private fun waitFor(cond: () -> Boolean) {
        val end = System.currentTimeMillis() + 5_000
        while (!cond()) { check(System.currentTimeMillis() < end) { "timeout" }; Thread.sleep(5) }
    }

    private class Rig(resume: Boolean) {
        val toPhone = PipedOutputStream()
        val sockIn = PipedInputStream(toPhone, 64 * 1024)
        val sockOut = ByteArrayOutputStream()
        val socket = FakeSocket(sockIn, sockOut)
        val a = Rec()
        val engine = ForwardProxyEngine(outboundNetworkProvider = { Net() }, frameSink = a, socketFactory = { socket })
        init {
            engine.setResumeNegotiated(resume)
            engine.handleTcpOpen(1, TxProto.TcpOpenPayload(dstIp = InetAddress.getByAddress(byteArrayOf(1, 1, 1, 1)), dstPort = 443, initialWindow = 1 shl 20))
        }
    }

    @Test
    fun cutMidTransferResumesByteExactBothWays() {
        val r = Rig(resume = true)
        waitFor { r.a.frames.any { it.type == TxProto.TYPE_TCP_OPEN_ACK } }
        r.toPhone.write("hello1-".toByteArray()); r.toPhone.flush()
        waitFor { r.a.data() == "hello1-" }
        r.engine.handleTcpData(1, "abc".toByteArray())
        waitFor { r.sockOut.toString() == "abc" }

        assertTrue(r.engine.park(60_000))
        r.toPhone.write("during-cut".toByteArray()); r.toPhone.flush()
        Thread.sleep(100)
        assertEquals("hello1-", r.a.data()) // nothing leaks to the dead link

        val b = Rec()
        r.engine.adopt(b)
        r.engine.onHandshake(negotiated = true, resumed = true)
        val resume = b.frames.single { it.type == ResumeProto.TYPE_RESUME }
        val (mine, final) = ResumeProto.decodeResume(resume.payload)
        assertTrue(final)
        assertEquals(3L, mine.single().rxBytes) // we got "abc"
        assertEquals("", b.data()) // still parked until the peer's RESUME
        // Peer lost everything we sent: retransmit from 0, then the parked bytes.
        r.engine.handleResume(listOf(ResumeProto.StreamState(1, rxBytes = 0, creditIssued = 0)), final = true)
        waitFor { b.data() == "hello1-during-cut" }
        r.engine.handleTcpData(1, "def".toByteArray())
        waitFor { r.sockOut.toString() == "abcdef" }
        assertFalse(r.socket.isClosed)
        r.engine.closeAll()
    }

    @Test
    fun expiryClosesParkedSockets() {
        val r = Rig(resume = true)
        waitFor { r.a.frames.any { it.type == TxProto.TYPE_TCP_OPEN_ACK } }
        val expired = AtomicBoolean(false)
        assertTrue(r.engine.park(50) { expired.set(true) })
        waitFor { expired.get() && r.socket.isClosed }
        r.engine.closeAll()
    }

    @Test
    fun unresumedHandshakeResetsParkedStreams() {
        val r = Rig(resume = true)
        waitFor { r.a.frames.any { it.type == TxProto.TYPE_TCP_OPEN_ACK } }
        assertTrue(r.engine.park(60_000))
        val b = Rec()
        r.engine.adopt(b)
        r.engine.onHandshake(negotiated = false, resumed = false)
        waitFor { r.socket.isClosed }
        assertFalse(r.engine.isParked)
        r.engine.closeAll()
    }

    @Test
    fun oldDaemonNeverParksAndSendsNoResumeFrames() {
        val r = Rig(resume = false)
        waitFor { r.a.frames.any { it.type == TxProto.TYPE_TCP_OPEN_ACK } }
        r.toPhone.write("x".toByteArray()); r.toPhone.flush()
        waitFor { r.a.data() == "x" }
        assertFalse(r.engine.park(60_000))
        assertTrue(r.a.frames.none { it.type == ResumeProto.TYPE_TCP_ACK || it.type == ResumeProto.TYPE_RESUME })
        r.engine.closeAll()
        waitFor { r.socket.isClosed }
    }
}
