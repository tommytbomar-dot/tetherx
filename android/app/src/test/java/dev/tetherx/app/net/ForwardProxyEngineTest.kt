package dev.tetherx.app.net

import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.io.PipedInputStream
import java.io.PipedOutputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.Socket
import java.net.SocketAddress
import java.net.SocketTimeoutException
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

class ForwardProxyEngineTest {

    private class RecordingOutboundNetwork : OutboundNetwork {
        val events = CopyOnWriteArrayList<String>()

        override fun bindSocket(socket: Socket) {
            events.add("bindTcp")
        }

        override fun bindSocket(socket: DatagramSocket) {
            events.add("bindUdp")
        }
    }

    private class FakeTcpSocket(
        private val events: MutableList<String>,
        private val input: InputStream = ByteArrayInputStream(ByteArray(0)),
        private val output: OutputStream = ByteArrayOutputStream(),
    ) : Socket() {
        var connectedEndpoint: SocketAddress? = null
        val closedFlag = AtomicBoolean(false)
        val shutdownOutFlag = AtomicBoolean(false)

        override fun connect(endpoint: SocketAddress?, timeout: Int) {
            events.add("connectTcp")
            connectedEndpoint = endpoint
        }

        override fun getInputStream(): InputStream = input

        override fun getOutputStream(): OutputStream = output

        override fun shutdownOutput() {
            shutdownOutFlag.set(true)
        }

        override fun close() {
            closedFlag.set(true)
            runCatching { input.close() }
            runCatching { output.close() }
        }

        override fun isClosed(): Boolean = closedFlag.get()
    }

    private class FakeUdpSocket(
        private val events: MutableList<String>,
        private val replyPayload: ByteArray? = null,
    ) : DatagramSocket(null as SocketAddress?) {
        val sentPayloads = CopyOnWriteArrayList<ByteArray>()
        val closedFlag = AtomicBoolean(false)
        private val deliveredReply = AtomicBoolean(false)
        private var remoteAddr: SocketAddress? = null

        override fun connect(address: SocketAddress?) {
            events.add("connectUdp")
            remoteAddr = address
        }

        override fun send(p: DatagramPacket) {
            events.add("sendUdp")
            sentPayloads.add(p.data.copyOfRange(p.offset, p.offset + p.length))
        }

        override fun receive(p: DatagramPacket) {
            if (closedFlag.get()) {
                throw java.net.SocketException("closed")
            }
            if (replyPayload != null && deliveredReply.compareAndSet(false, true)) {
                replyPayload.copyInto(p.data, destinationOffset = 0)
                p.length = replyPayload.size
                if (remoteAddr is java.net.InetSocketAddress) {
                    val isa = remoteAddr as java.net.InetSocketAddress
                    p.address = isa.address
                    p.port = isa.port
                }
                return
            }
            Thread.sleep(20)
            throw SocketTimeoutException("idle")
        }

        override fun close() {
            closedFlag.set(true)
        }

        override fun isClosed(): Boolean = closedFlag.get()
    }

    @Test
    fun bindsOutboundSocketToNonVpnNetwork() {
        val network = RecordingOutboundNetwork()
        val frames = CopyOnWriteArrayList<TxFrame>()
        val ackLatch = CountDownLatch(1)
        val fakeSocket = FakeTcpSocket(network.events)

        val engine = ForwardProxyEngine(
            outboundNetworkProvider = { network },
            frameSink = object : FrameSink {
                private val delegate = LambdaFrameSink { frame ->
                    frames.add(frame)
                    if (frame.type == TxProto.TYPE_TCP_OPEN_ACK) {
                        ackLatch.countDown()
                    }
                }

                override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean =
                    delegate.sendTcpOpenAck(streamId, statusCode, initialWindow)

                override fun sendTcpData(streamId: Int, data: ByteArray): Boolean =
                    delegate.sendTcpData(streamId, data)

                override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean =
                    delegate.sendTcpWindow(streamId, creditDelta)

                override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean =
                    delegate.sendTcpClose(streamId, closeFlags)

                override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean =
                    delegate.sendUdpDatagram(flowId, payload)

                override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean =
                    delegate.sendIcmpReply(seqId, payload)
            },
            socketFactory = { fakeSocket },
        )

        try {
            val dstIp = InetAddress.getByAddress(byteArrayOf(93, 184.toByte(), 216.toByte(), 34))
            engine.handleTcpOpen(
                streamId = 7,
                payload = TxProto.TcpOpenPayload(
                    dstIp = dstIp,
                    dstPort = 443,
                    initialWindow = TxProto.INITIAL_WINDOW.toLong(),
                ),
            )

            assertTrue("timed out waiting for TCP_OPEN_ACK", ackLatch.await(2, TimeUnit.SECONDS))
            assertEquals(listOf("bindTcp", "connectTcp"), network.events.toList())

            val ackFrame = frames.first { it.type == TxProto.TYPE_TCP_OPEN_ACK && it.streamId == 7 }
            val ack = TxProto.decodeTcpOpenAck(ackFrame.payload)
            assertEquals(0L, ack.statusCode)
            assertEquals(ForwardProxyEngine.PHONE_RECEIVE_WINDOW, ack.initialWindow)
        } finally {
            engine.closeAll()
        }

        // Verify exact brief constructor returns non-zero error status when physical network is null.
        val nullFrames = CopyOnWriteArrayList<TxFrame>()
        val nullAckLatch = CountDownLatch(1)
        val nullNetEngine = ForwardProxyEngine(
            networkProvider = { null },
            sendFrame = { frame ->
                nullFrames.add(frame)
                if (frame.type == TxProto.TYPE_TCP_OPEN_ACK) {
                    nullAckLatch.countDown()
                }
            },
        )
        try {
            nullNetEngine.handleTcpOpen(
                streamId = 8,
                payload = TxProto.TcpOpenPayload(
                    dstIp = InetAddress.getByAddress(byteArrayOf(1, 1, 1, 1)),
                    dstPort = 80,
                    initialWindow = TxProto.INITIAL_WINDOW.toLong(),
                ),
            )
            assertTrue(nullAckLatch.await(2, TimeUnit.SECONDS))
            val errAck = TxProto.decodeTcpOpenAck(nullFrames.single { it.streamId == 8 }.payload)
            assertNotEquals(0L, errAck.statusCode)
        } finally {
            nullNetEngine.closeAll()
        }
    }

    @Test
    fun enforcesPerStreamFlowControlAndAccumulatesUnackedWindowDeltas() {
        val network = RecordingOutboundNetwork()
        val pipeOut = PipedOutputStream()
        val pipeIn = PipedInputStream(pipeOut)
        val remoteWritten = ByteArrayOutputStream()
        val remoteWriteLatch = CountDownLatch(1)
        val socketOutput = object : OutputStream() {
            override fun write(b: Int) {
                remoteWritten.write(b)
            }

            override fun write(b: ByteArray, off: Int, len: Int) {
                remoteWritten.write(b, off, len)
                if (remoteWritten.size() >= 10) {
                    remoteWriteLatch.countDown()
                }
            }
        }
        val fakeSocket = FakeTcpSocket(network.events, input = pipeIn, output = socketOutput)

        val openAckLatch = CountDownLatch(1)
        val sentData = CopyOnWriteArrayList<Byte>()
        val firstDataLatch = CountDownLatch(1)
        val allDataLatch = CountDownLatch(1)
        val windowCalls = CopyOnWriteArrayList<Long>()
        val windowAttempt = AtomicInteger(0)
        val windowDeliveredLatch = CountDownLatch(1)

        val engine = ForwardProxyEngine(
            outboundNetworkProvider = { network },
            frameSink = object : FrameSink {
                override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean {
                    openAckLatch.countDown()
                    return true
                }

                override fun sendTcpData(streamId: Int, data: ByteArray): Boolean {
                    for (b in data) {
                        sentData.add(b)
                    }
                    if (sentData.size == 8) {
                        firstDataLatch.countDown()
                    }
                    if (sentData.size == 20) {
                        allDataLatch.countDown()
                    }
                    return true
                }

                override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean {
                    val attempt = windowAttempt.incrementAndGet()
                    if (attempt == 1) {
                        // Simulate temporary full ctrlQueue; credits MUST NOT be lost!
                        return false
                    }
                    windowCalls.add(creditDelta)
                    if (windowCalls.sum() == 10L) {
                        windowDeliveredLatch.countDown()
                    }
                    return true
                }

                override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean = true
                override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean = true
                override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean = true
            },
            socketFactory = { fakeSocket },
            windowRetryDelayMs = 15L,
        )

        try {
            engine.handleTcpOpen(
                streamId = 15,
                payload = TxProto.TcpOpenPayload(
                    dstIp = InetAddress.getByAddress(byteArrayOf(8, 8, 8, 8)),
                    dstPort = 443,
                    initialWindow = 8L,
                ),
            )
            assertTrue(openAckLatch.await(2, TimeUnit.SECONDS))

            // Remote socket emits 20 bytes, but peer initialWindow is only 8 bytes.
            pipeOut.write("0123456789abcdefghij".encodeToByteArray())
            pipeOut.flush()

            assertTrue(firstDataLatch.await(2, TimeUnit.SECONDS))
            Thread.sleep(60)
            assertEquals("must pause at peer credit limit", 8, sentData.size)

            // Replenish 12 credits -> remaining 12 bytes must stream cleanly.
            engine.handleTcpWindow(15, 12L)
            assertTrue(allDataLatch.await(2, TimeUnit.SECONDS))
            assertEquals("0123456789abcdefghij", sentData.toByteArray().decodeToString())

            // Inbound TCP_DATA -> remote socket; first sendTcpWindow returns false, retry/second preserves all 10 bytes.
            engine.handleTcpData(15, "hello".encodeToByteArray())
            engine.handleTcpData(15, "world".encodeToByteArray())
            assertTrue(remoteWriteLatch.await(2, TimeUnit.SECONDS))
            assertEquals("helloworld", remoteWritten.toByteArray().decodeToString())
            assertTrue(windowDeliveredLatch.await(2, TimeUnit.SECONDS))
            assertEquals(10L, windowCalls.sum())
        } finally {
            engine.closeAll()
        }
    }

    @Test
    fun bindsUdpDatagramSocketAndEvictsIdleNatEntries() {
        val network = RecordingOutboundNetwork()
        val fakeUdp = FakeUdpSocket(network.events, replyPayload = "pong".encodeToByteArray())
        val replyLatch = CountDownLatch(1)
        val replies = CopyOnWriteArrayList<Pair<Int, TxProto.UdpDatagramPayload>>()
        val nowMs = AtomicLong(1_000L)

        val engine = ForwardProxyEngine(
            outboundNetworkProvider = { network },
            frameSink = object : FrameSink {
                override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean = true
                override fun sendTcpData(streamId: Int, data: ByteArray): Boolean = true
                override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean = true
                override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean = true
                override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean {
                    replies.add(flowId to payload)
                    replyLatch.countDown()
                    return true
                }

                override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean = true
            },
            datagramSocketFactory = { fakeUdp },
            clockMs = { nowMs.get() },
            udpIdleTimeoutMs = 60_000L,
        )

        try {
            val dstIp = InetAddress.getByAddress(byteArrayOf(1, 1, 1, 1))
            engine.handleUdpDatagram(
                flowId = 42,
                payload = TxProto.UdpDatagramPayload(
                    srcPort = 51000,
                    dstIp = dstIp,
                    dstPort = 53,
                    data = "ping".encodeToByteArray(),
                ),
            )

            assertTrue(replyLatch.await(2, TimeUnit.SECONDS))
            assertEquals("bindUdp", network.events[0])
            assertEquals("connectUdp", network.events[1])
            assertEquals("sendUdp", network.events[2])
            assertEquals(1, replies.size)
            assertEquals(42, replies[0].first)
            assertEquals(53, replies[0].second.srcPort)
            assertEquals(51000, replies[0].second.dstPort)
            assertArrayEquals("pong".encodeToByteArray(), replies[0].second.data)

            // Advance fake clock past 60s idle timeout and evict.
            nowMs.addAndGet(61_000L)
            engine.evictIdleUdpFlows()
            assertTrue("expected idle UDP socket closed", fakeUdp.isClosed)
        } finally {
            engine.closeAll()
        }
    }

    @Test
    fun sendsRstAfterFinWhenWriterFailsAfterRemoteEof() {
        val network = RecordingOutboundNetwork()
        val closeFlags = CopyOnWriteArrayList<Byte>()
        val finLatch = CountDownLatch(1)
        val rstLatch = CountDownLatch(1)
        val ackLatch = CountDownLatch(1)
        val failingOutput = object : OutputStream() {
            override fun write(b: Int) {
                throw java.io.IOException("EPIPE")
            }

            override fun write(b: ByteArray, off: Int, len: Int) {
                throw java.io.IOException("EPIPE")
            }
        }
        // Empty input => immediate remote EOF => TCP_CLOSE_FIN is sent first.
        val fakeSocket = FakeTcpSocket(network.events, output = failingOutput)
        val engine = ForwardProxyEngine(
            outboundNetworkProvider = { network },
            frameSink = LambdaFrameSink { frame ->
                when (frame.type) {
                    TxProto.TYPE_TCP_OPEN_ACK -> ackLatch.countDown()
                    TxProto.TYPE_TCP_CLOSE -> {
                        val flags = TxProto.decodeTcpClose(frame.payload)
                        closeFlags.add(flags)
                        if (flags == TxProto.TCP_CLOSE_FIN) finLatch.countDown()
                        if (flags == TxProto.TCP_CLOSE_RST) rstLatch.countDown()
                    }
                }
            },
            socketFactory = { fakeSocket },
        )
        try {
            engine.handleTcpOpen(
                streamId = 21,
                payload = TxProto.TcpOpenPayload(
                    dstIp = InetAddress.getByAddress(byteArrayOf(8, 8, 4, 4)),
                    dstPort = 443,
                    initialWindow = TxProto.INITIAL_WINDOW.toLong(),
                ),
            )
            assertTrue(ackLatch.await(2, TimeUnit.SECONDS))
            assertTrue("timed out waiting for TCP_CLOSE_FIN", finLatch.await(2, TimeUnit.SECONDS))

            // Peer keeps uploading after our FIN; the write fails and must surface as RST.
            engine.handleTcpData(21, "upload".encodeToByteArray())
            assertTrue(
                "TCP_CLOSE_RST must be sent even after TCP_CLOSE_FIN",
                rstLatch.await(2, TimeUnit.SECONDS),
            )
            assertEquals(listOf(TxProto.TCP_CLOSE_FIN, TxProto.TCP_CLOSE_RST), closeFlags.toList())
        } finally {
            engine.closeAll()
        }
    }

    @Test
    fun relaysIcmpEchoReplyOverBoundPhysicalNetwork() {
        val network = RecordingOutboundNetwork()
        val icmpLatch = CountDownLatch(1)
        val replies = CopyOnWriteArrayList<Pair<Int, TxProto.IcmpPayload>>()

        val engine = ForwardProxyEngine(
            outboundNetworkProvider = { network },
            frameSink = object : FrameSink {
                override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean = true
                override fun sendTcpData(streamId: Int, data: ByteArray): Boolean = true
                override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean = true
                override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean = true
                override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean = true
                override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean {
                    replies.add(seqId to payload)
                    icmpLatch.countDown()
                    return true
                }
            },
            icmpProbe = { _, req -> req.data },
        )

        try {
            val dstIp = InetAddress.getByAddress(byteArrayOf(8, 8, 8, 8))
            engine.handleIcmpEcho(
                seqId = 9,
                payload = TxProto.IcmpPayload(
                    dstIp = dstIp,
                    identifier = 7,
                    sequence = 3,
                    data = "echo-payload".encodeToByteArray(),
                ),
            )
            assertTrue(icmpLatch.await(2, TimeUnit.SECONDS))
            assertEquals(9, replies[0].first)
            assertEquals(7, replies[0].second.identifier)
            assertEquals(3, replies[0].second.sequence)
            assertArrayEquals("echo-payload".encodeToByteArray(), replies[0].second.data)
            assertFalse(replies.isEmpty())
        } finally {
            engine.closeAll()
        }
    }
}
