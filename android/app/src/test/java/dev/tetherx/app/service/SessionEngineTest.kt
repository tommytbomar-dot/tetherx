package dev.tetherx.app.service

import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.OutputStream
import java.io.PipedInputStream
import java.io.PipedOutputStream
import java.net.InetAddress
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

class SessionEngineTest {

    private fun writePeerFrame(out: OutputStream, frame: TxFrame) {
        TxProto.encodeFrame(out, frame)
        out.flush()
    }

    @Test
    fun multiplexesHandshakePingPongBatchedIpAndTcpFrames() {
        val peerToEngineOut = PipedOutputStream()
        val engineIn = PipedInputStream(peerToEngineOut, 65536)

        val engineToPeerIn = PipedInputStream(65536)
        val engineOut = PipedOutputStream(engineToPeerIn)

        val ipPackets = mutableListOf<ByteArray>()
        val ipLatch = CountDownLatch(2)
        val tcpOpenLatch = CountDownLatch(1)
        val tcpDataLatch = CountDownLatch(1)
        val tcpWindowLatch = CountDownLatch(1)
        val tcpCloseLatch = CountDownLatch(1)
        val controlLatch = CountDownLatch(1)
        val ackLatch = CountDownLatch(1)
        val closedLatch = CountDownLatch(1)

        val seenTcpOpen = AtomicReference<TxProto.TcpOpenPayload>()
        val seenTcpData = AtomicReference<ByteArray>()
        val seenTcpDelta = AtomicReference<Long>()
        val seenCloseFlags = AtomicReference<Byte>()
        val seenControl = AtomicReference<TxProto.ControlPayload>()

        val listener = object : SessionListener {
            override fun onHello(payload: TxProto.HelloPayload): TxProto.HelloPayload {
                return TxProto.HelloPayload(
                    version = TxProto.VERSION.toInt(),
                    deviceId = "android-dev-1",
                    deviceName = "Pixel 10 Pro XL",
                    capabilities = listOf("forward", "reverse", "lan", "ipv6"),
                    mode = payload.mode,
                    ipv4 = payload.ipv4,
                    ipv6 = payload.ipv6,
                    mtu = payload.mtu,
                    dns = payload.dns,
                    status = "ok",
                )
            }

            override fun onHelloAck(payload: TxProto.HelloPayload) {
                ackLatch.countDown()
            }

            override fun onIpPacket(packet: ByteArray) {
                synchronized(ipPackets) {
                    ipPackets.add(packet)
                }
                ipLatch.countDown()
            }

            override fun onTcpOpen(streamId: Int, payload: TxProto.TcpOpenPayload) {
                if (streamId == 12) {
                    seenTcpOpen.set(payload)
                    tcpOpenLatch.countDown()
                }
            }

            override fun onTcpData(streamId: Int, data: ByteArray) {
                if (streamId == 12) {
                    seenTcpData.set(data)
                    tcpDataLatch.countDown()
                }
            }

            override fun onTcpWindow(streamId: Int, creditDelta: Long) {
                if (streamId == 12) {
                    seenTcpDelta.set(creditDelta)
                    tcpWindowLatch.countDown()
                }
            }

            override fun onTcpClose(streamId: Int, closeFlags: Byte) {
                if (streamId == 12) {
                    seenCloseFlags.set(closeFlags)
                    tcpCloseLatch.countDown()
                }
            }

            override fun onControl(payload: TxProto.ControlPayload) {
                seenControl.set(payload)
                controlLatch.countDown()
            }

            override fun onClosed(error: Throwable?) {
                closedLatch.countDown()
            }
        }

        val engine = SessionEngine(
            transportName = "adb",
            input = engineIn,
            output = engineOut,
            listener = listener,
            deviceId = "android-dev-1",
            deviceName = "Pixel 10 Pro XL",
            keepaliveIntervalMs = 0L,
            deadTimeoutMs = 0L,
        )
        engine.start()

        try {
            // 1. Engine emits initial HELLO
            val initialHello = TxProto.decodeFrame(engineToPeerIn)
            assertEquals(TxProto.TYPE_HELLO, initialHello.type)

            // 2. Peer sends HELLO and HELLO_ACK
            writePeerFrame(
                peerToEngineOut,
                TxProto.encodeHello(
                    TxProto.TYPE_HELLO,
                    TxProto.HelloPayload(
                        version = 1,
                        deviceId = "desktop",
                        mode = "both",
                        ipv4 = "10.214.0.10",
                        ipv6 = "fd7e:7e40::10",
                        mtu = 1500,
                        dns = listOf("10.214.0.1"),
                    ),
                ),
            )
            val engineAck = TxProto.decodeFrame(engineToPeerIn)
            assertEquals(TxProto.TYPE_HELLO_ACK, engineAck.type)
            val decodedAck = TxProto.decodeHello(engineAck.payload)
            assertEquals("ok", decodedAck.status)
            assertEquals("10.214.0.10", decodedAck.ipv4)

            writePeerFrame(
                peerToEngineOut,
                TxProto.encodeHello(
                    TxProto.TYPE_HELLO_ACK,
                    TxProto.HelloPayload(version = 1, deviceId = "desktop", status = "ok"),
                ),
            )
            assertTrue(ackLatch.await(2, TimeUnit.SECONDS))

            // 3. PING -> PONG parity
            writePeerFrame(peerToEngineOut, TxProto.encodePing(TxProto.TYPE_PING, 987654321L))
            val pong = TxProto.decodeFrame(engineToPeerIn)
            assertEquals(TxProto.TYPE_PONG, pong.type)
            assertEquals(987654321L, TxProto.decodePing(pong.payload))

            // 4. Batched IP_PACKET unpack
            val p1 = byteArrayOf(0x45, 0x00, 0x00, 0x14)
            val p2 = byteArrayOf(0x60, 0x00, 0x00, 0x00, 0x01)
            writePeerFrame(peerToEngineOut, TxProto.encodeIpBatch(listOf(p1, p2)))
            assertTrue(ipLatch.await(2, TimeUnit.SECONDS))
            assertArrayEquals(p1, ipPackets[0])
            assertArrayEquals(p2, ipPackets[1])

            // 5. TCP lifecycle + CONTROL
            writePeerFrame(
                peerToEngineOut,
                TxProto.encodeTcpOpen(
                    12,
                    TxProto.TcpOpenPayload(
                        dstIp = InetAddress.getByAddress(byteArrayOf(93, 184.toByte(), 216.toByte(), 34)),
                        dstPort = 443,
                        initialWindow = TxProto.INITIAL_WINDOW.toLong(),
                    ),
                ),
            )
            writePeerFrame(
                peerToEngineOut,
                TxFrame(TxProto.TYPE_TCP_DATA, 0, 12, "GET / HTTP/1.1\r\n".encodeToByteArray()),
            )
            writePeerFrame(peerToEngineOut, TxProto.encodeTcpWindow(12, 65536L))
            writePeerFrame(peerToEngineOut, TxProto.encodeTcpClose(12, TxProto.TCP_CLOSE_FIN))
            writePeerFrame(
                peerToEngineOut,
                TxProto.encodeControl(TxProto.ControlPayload(mode = "forward", mtu = 1400)),
            )

            assertTrue(tcpOpenLatch.await(2, TimeUnit.SECONDS))
            assertEquals(443, seenTcpOpen.get().dstPort)
            assertTrue(tcpDataLatch.await(2, TimeUnit.SECONDS))
            assertEquals("GET / HTTP/1.1\r\n", seenTcpData.get().decodeToString())
            assertTrue(tcpWindowLatch.await(2, TimeUnit.SECONDS))
            assertEquals(65536L, seenTcpDelta.get())
            assertTrue(tcpCloseLatch.await(2, TimeUnit.SECONDS))
            assertEquals(TxProto.TCP_CLOSE_FIN, seenCloseFlags.get())
            assertTrue(controlLatch.await(2, TimeUnit.SECONDS))
            assertEquals("forward", seenControl.get().mode)
            assertEquals(1400, seenControl.get().mtu)

            // 6. Outbound IP packet & TCP_OPEN_ACK encoding
            assertTrue(engine.sendTcpOpenAck(12, 0L))
            val ackOut = TxProto.decodeFrame(engineToPeerIn)
            assertEquals(TxProto.TYPE_TCP_OPEN_ACK, ackOut.type)
            assertEquals(12, ackOut.streamId)
            val snap = engine.stats()
            assertTrue(snap.connected)
            assertTrue(snap.rxFrames >= 8L)
            assertTrue(snap.txFrames >= 4L)
        } finally {
            engine.close()
        }

        assertTrue(closedLatch.await(2, TimeUnit.SECONDS))
    }

    @Test
    fun measuresRttAndTriggersDeadLinkTimeout() {
        val peerToEngineOut = PipedOutputStream()
        val engineIn = PipedInputStream(peerToEngineOut, 65536)

        val engineToPeerIn = PipedInputStream(65536)
        val engineOut = PipedOutputStream(engineToPeerIn)

        val rttLatch = CountDownLatch(1)
        val closedLatch = CountDownLatch(1)
        val closedErr = AtomicReference<Throwable?>()

        val engine = SessionEngine(
            transportName = "adb",
            input = engineIn,
            output = engineOut,
            listener = object : SessionListener {
                override fun onRttUpdated(rttMs: Double) {
                    rttLatch.countDown()
                }

                override fun onClosed(error: Throwable?) {
                    closedErr.set(error)
                    closedLatch.countDown()
                }
            },
            sendInitialHello = false,
            keepaliveIntervalMs = 20L,
            deadTimeoutMs = 90L,
        )
        engine.start()

        try {
            // Reply to first PING with PONG, then go silent so dead-link watchdog triggers.
            val pingFrame = TxProto.decodeFrame(engineToPeerIn)
            assertEquals(TxProto.TYPE_PING, pingFrame.type)
            writePeerFrame(peerToEngineOut, TxFrame(TxProto.TYPE_PONG, 0, 0, pingFrame.payload))
            assertTrue(rttLatch.await(2, TimeUnit.SECONDS))

            assertTrue(closedLatch.await(2, TimeUnit.SECONDS))
            assertTrue(closedErr.get() is IllegalStateException)
        } finally {
            engine.close()
        }
    }

    @Test
    fun invokesOnClosedOnceOnOversizedFrame() {
        val closeCount = AtomicInteger(0)
        val closedLatch = CountDownLatch(1)
        val errRef = AtomicReference<Throwable?>()

        val badHeader = byteArrayOf(
            0x54, 0x58, 0x01, TxProto.TYPE_TCP_DATA,
            0x00, 0x00, 0x00, 0x01,
            0x00, 0x04, 0x00, 0x01, // 262145 > 262144
        )
        val engine = SessionEngine(
            transportName = "mock",
            input = ByteArrayInputStream(badHeader),
            output = ByteArrayOutputStream(),
            listener = object : SessionListener {
                override fun onClosed(error: Throwable?) {
                    closeCount.incrementAndGet()
                    errRef.set(error)
                    closedLatch.countDown()
                }
            },
            sendInitialHello = false,
            keepaliveIntervalMs = 0L,
            deadTimeoutMs = 0L,
        )

        engine.run()
        assertTrue(closedLatch.await(2, TimeUnit.SECONDS))
        assertEquals(1, closeCount.get())
        assertTrue(errRef.get() is IllegalArgumentException)
    }

    @Test
    fun reportsNullErrorWhenClosedExplicitly() {
        val pipeOut = PipedOutputStream()
        val pipeIn = PipedInputStream(pipeOut)
        val closedLatch = CountDownLatch(1)
        val errRef = AtomicReference<Throwable?>(IllegalStateException("sentinel"))

        val engine = SessionEngine(
            transportName = "mock",
            input = pipeIn,
            output = ByteArrayOutputStream(),
            listener = object : SessionListener {
                override fun onClosed(error: Throwable?) {
                    errRef.set(error)
                    closedLatch.countDown()
                }
            },
            sendInitialHello = false,
            keepaliveIntervalMs = 0L,
            deadTimeoutMs = 0L,
        )

        engine.start()
        engine.close()
        assertTrue(closedLatch.await(2, TimeUnit.SECONDS))
        assertNull(errRef.get())
    }
}
