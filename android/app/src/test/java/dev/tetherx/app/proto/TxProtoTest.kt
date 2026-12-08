package dev.tetherx.app.proto

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.net.InetAddress

class TxProtoTest {

    companion object {
        // Golden wire vectors shared verbatim with internal/proto/golden_test.go.
        private const val GOLDEN_HELLO_HEX =
            "5458010100000000000000e4" +
                "7b2276657273696f6e223a312c226465766963655f6964223a22544554484552582d544553543031222c" +
                "226465766963655f6e616d65223a22506978656c2031302050726f20584c222c226361706162696c6974" +
                "696573223a5b22666f7277617264222c2272657665727365222c226c616e222c2269707636225d2c226d" +
                "6f6465223a22626f7468222c2269707634223a2231302e3231342e302e3130222c2269707636223a2266" +
                "6437653a376534303a3a3130222c226d7475223a313530302c22646e73223a5b2231302e3231342e302e" +
                "31225d2c22737461747573223a226f6b227d"

        private const val GOLDEN_BATCH_IP_HEX =
            "545801100001000000000011" +
                "0006450000140102" +
                "000760000000aabbcc"

        private const val GOLDEN_TCP_OPEN_V4_HEX =
            "545801200000000c0000000b" +
                "045db8d82201bb00040000"

        private const val GOLDEN_TCP_OPEN_V6_HEX =
            "545801200002000d00000017" +
                "0626064700470000000000000000001111035500040000"

        private const val GOLDEN_TCP_WINDOW_HEX =
            "545801230000000c00000004" +
                "00010000"

        private const val GOLDEN_OVERSIZED_HEADER_HEX =
            "545801220000000100040001"
    }

    @Test
    fun matchesGoGoldenVectorsAndRejectsOversizedPayload() {
        // 1. HELLO
        val wantHello = hexToBytes(GOLDEN_HELLO_HEX)
        val decodedHelloFrame = TxProto.decodeFrame(ByteArrayInputStream(wantHello))
        assertEquals(TxProto.TYPE_HELLO, decodedHelloFrame.type)
        assertEquals(0, decodedHelloFrame.flags)
        assertEquals(0, decodedHelloFrame.streamId)

        val decodedHello = TxProto.decodeHello(decodedHelloFrame.payload)
        assertEquals(1, decodedHello.version)
        assertEquals("TETHERX-TEST01", decodedHello.deviceId)
        assertEquals("Pixel 10 Pro XL", decodedHello.deviceName)
        assertEquals(listOf("forward", "reverse", "lan", "ipv6"), decodedHello.capabilities)
        assertEquals("both", decodedHello.mode)
        assertEquals("10.214.0.10", decodedHello.ipv4)
        assertEquals("fd7e:7e40::10", decodedHello.ipv6)
        assertEquals(1500, decodedHello.mtu)
        assertEquals(listOf("10.214.0.1"), decodedHello.dns)
        assertEquals("ok", decodedHello.status)

        val encodedHello = encodeToBytes(
            TxProto.encodeHello(
                TxProto.TYPE_HELLO,
                TxProto.HelloPayload(
                    version = TxProto.VERSION.toInt(),
                    deviceId = "TETHERX-TEST01",
                    deviceName = "Pixel 10 Pro XL",
                    capabilities = listOf("forward", "reverse", "lan", "ipv6"),
                    mode = "both",
                    ipv4 = "10.214.0.10",
                    ipv6 = "fd7e:7e40::10",
                    mtu = 1500,
                    dns = listOf("10.214.0.1"),
                    status = "ok",
                ),
            ),
        )
        assertArrayEquals("HELLO golden bytes mismatch", wantHello, encodedHello)

        // 2. Batched IP_PACKET
        val wantBatch = hexToBytes(GOLDEN_BATCH_IP_HEX)
        val decodedBatchFrame = TxProto.decodeFrame(ByteArrayInputStream(wantBatch))
        assertEquals(TxProto.TYPE_IP_PACKET, decodedBatchFrame.type)
        assertEquals(TxProto.FLAG_BATCH, decodedBatchFrame.flags)
        assertEquals(0, decodedBatchFrame.streamId)

        val unpacked = TxProto.unpackBatch(decodedBatchFrame.payload)
        val pkt1 = byteArrayOf(0x45, 0x00, 0x00, 0x14, 0x01, 0x02)
        val pkt2 = byteArrayOf(0x60, 0x00, 0x00, 0x00, 0xaa.toByte(), 0xbb.toByte(), 0xcc.toByte())
        assertEquals(2, unpacked.size)
        assertArrayEquals(pkt1, unpacked[0])
        assertArrayEquals(pkt2, unpacked[1])

        val rePacked = TxProto.packBatch(listOf(pkt1, pkt2))
        val encodedBatch = encodeToBytes(
            TxFrame(
                type = TxProto.TYPE_IP_PACKET,
                flags = TxProto.FLAG_BATCH,
                streamId = 0,
                payload = rePacked,
            ),
        )
        assertArrayEquals("Batched IP_PACKET golden bytes mismatch", wantBatch, encodedBatch)

        // 3. TCP_OPEN (IPv4)
        val wantTcpV4 = hexToBytes(GOLDEN_TCP_OPEN_V4_HEX)
        val decodedTcpV4Frame = TxProto.decodeFrame(ByteArrayInputStream(wantTcpV4))
        assertEquals(TxProto.TYPE_TCP_OPEN, decodedTcpV4Frame.type)
        assertEquals(0, decodedTcpV4Frame.flags)
        assertEquals(12, decodedTcpV4Frame.streamId)

        val tcpV4 = TxProto.decodeTcpOpen(decodedTcpV4Frame)
        assertArrayEquals(byteArrayOf(93, 184.toByte(), 216.toByte(), 34), tcpV4.dstIp.address)
        assertEquals(443, tcpV4.dstPort)
        assertEquals(TxProto.INITIAL_WINDOW.toLong(), tcpV4.initialWindow)

        val encodedTcpV4 = encodeToBytes(
            TxProto.encodeTcpOpen(
                streamId = 12,
                payload = TxProto.TcpOpenPayload(
                    dstIp = InetAddress.getByAddress(byteArrayOf(93, 184.toByte(), 216.toByte(), 34)),
                    dstPort = 443,
                    initialWindow = TxProto.INITIAL_WINDOW.toLong(),
                ),
            ),
        )
        assertArrayEquals("TCP_OPEN IPv4 golden bytes mismatch", wantTcpV4, encodedTcpV4)

        // 4. TCP_OPEN (IPv6)
        val wantTcpV6 = hexToBytes(GOLDEN_TCP_OPEN_V6_HEX)
        val decodedTcpV6Frame = TxProto.decodeFrame(ByteArrayInputStream(wantTcpV6))
        assertEquals(TxProto.TYPE_TCP_OPEN, decodedTcpV6Frame.type)
        assertEquals(TxProto.FLAG_IPV6, decodedTcpV6Frame.flags)
        assertEquals(13, decodedTcpV6Frame.streamId)

        val v6Bytes = hexToBytes("26064700470000000000000000001111")
        val tcpV6 = TxProto.decodeTcpOpen(decodedTcpV6Frame)
        assertArrayEquals(v6Bytes, tcpV6.dstIp.address)
        assertEquals(853, tcpV6.dstPort)
        assertEquals(TxProto.INITIAL_WINDOW.toLong(), tcpV6.initialWindow)

        val encodedTcpV6 = encodeToBytes(
            TxProto.encodeTcpOpen(
                streamId = 13,
                payload = TxProto.TcpOpenPayload(
                    dstIp = InetAddress.getByAddress(v6Bytes),
                    dstPort = 853,
                    initialWindow = TxProto.INITIAL_WINDOW.toLong(),
                ),
            ),
        )
        assertArrayEquals("TCP_OPEN IPv6 golden bytes mismatch", wantTcpV6, encodedTcpV6)

        // 5. TCP_WINDOW
        val wantWin = hexToBytes(GOLDEN_TCP_WINDOW_HEX)
        val decodedWinFrame = TxProto.decodeFrame(ByteArrayInputStream(wantWin))
        assertEquals(TxProto.TYPE_TCP_WINDOW, decodedWinFrame.type)
        assertEquals(0, decodedWinFrame.flags)
        assertEquals(12, decodedWinFrame.streamId)
        assertEquals(65536L, TxProto.decodeTcpWindow(decodedWinFrame.payload))

        val encodedWin = encodeToBytes(TxProto.encodeTcpWindow(12, 65536L))
        assertArrayEquals("TCP_WINDOW golden bytes mismatch", wantWin, encodedWin)

        // 6. Reject 262145-byte frame on decode and encode
        val oversizedHeader = hexToBytes(GOLDEN_OVERSIZED_HEADER_HEX)
        assertThrows(IllegalArgumentException::class.java) {
            TxProto.decodeFrame(ByteArrayInputStream(oversizedHeader))
        }
        assertThrows(IllegalArgumentException::class.java) {
            TxProto.encodeFrame(
                ByteArrayOutputStream(),
                TxFrame(
                    type = TxProto.TYPE_TCP_DATA,
                    flags = 0,
                    streamId = 1,
                    payload = ByteArray(262145),
                ),
            )
        }
    }

    @Test
    fun roundTripsTypedPayloadsAndValidatesHeaders() {
        // PING / PONG
        val pingFrame = TxProto.encodePing(TxProto.TYPE_PING, 123456789L)
        assertEquals(123456789L, TxProto.decodePing(pingFrame.payload))

        // TCP_OPEN_ACK & TCP_CLOSE
        val ackFrame = TxProto.encodeTcpOpenAck(
            streamId = 12,
            payload = TxProto.TcpOpenAckPayload(statusCode = 0L, initialWindow = TxProto.INITIAL_WINDOW.toLong()),
        )
        val decodedAck = TxProto.decodeTcpOpenAck(ackFrame.payload)
        assertEquals(0L, decodedAck.statusCode)
        assertEquals(TxProto.INITIAL_WINDOW.toLong(), decodedAck.initialWindow)

        val closeFrame = TxProto.encodeTcpClose(12, TxProto.TCP_CLOSE_FIN)
        assertEquals(TxProto.TCP_CLOSE_FIN, TxProto.decodeTcpClose(closeFrame.payload))

        // UDP_DATAGRAM IPv4 + IPv6
        val udp4 = TxProto.encodeUdpDatagram(
            flowId = 99,
            payload = TxProto.UdpDatagramPayload(
                srcPort = 53001,
                dstIp = InetAddress.getByAddress(byteArrayOf(1, 1, 1, 1)),
                dstPort = 53,
                data = byteArrayOf(0xaa.toByte(), 0xbb.toByte()),
            ),
        )
        assertEquals(0, udp4.flags)
        val gotUdp4 = TxProto.decodeUdpDatagram(udp4)
        assertEquals(53001, gotUdp4.srcPort)
        assertEquals(53, gotUdp4.dstPort)
        assertArrayEquals(byteArrayOf(0xaa.toByte(), 0xbb.toByte()), gotUdp4.data)

        val udp6 = TxProto.encodeUdpDatagram(
            flowId = 100,
            payload = TxProto.UdpDatagramPayload(
                srcPort = 54000,
                dstIp = InetAddress.getByAddress(hexToBytes("20014860486000000000000000008888")),
                dstPort = 443,
                data = byteArrayOf(1, 2, 3),
            ),
        )
        assertEquals(TxProto.FLAG_IPV6, udp6.flags)
        val gotUdp6 = TxProto.decodeUdpDatagram(udp6)
        assertEquals(54000, gotUdp6.srcPort)
        assertEquals(443, gotUdp6.dstPort)

        // ICMP_ECHO / ICMP_REPLY
        val icmpFrame = TxProto.encodeIcmp(
            frameType = TxProto.TYPE_ICMP_ECHO,
            seqId = 4,
            payload = TxProto.IcmpPayload(
                dstIp = InetAddress.getByAddress(byteArrayOf(8, 8, 8, 8)),
                identifier = 42,
                sequence = 7,
                data = "ping".encodeToByteArray(),
            ),
        )
        val gotIcmp = TxProto.decodeIcmp(icmpFrame)
        assertEquals(42, gotIcmp.identifier)
        assertEquals(7, gotIcmp.sequence)
        assertArrayEquals("ping".encodeToByteArray(), gotIcmp.data)

        // CONTROL & STATS (explicit false / zero field fidelity with Go json.Marshal)
        val ctrlFrame = TxProto.encodeControl(
            TxProto.ControlPayload(mode = "forward", enableForward = true, enableReverse = false, mtu = 1400),
        )
        val ctrlJson = ctrlFrame.payload.decodeToString()
        assertTrue(ctrlJson.contains("\"enable_reverse\":false"))
        val gotCtrl = TxProto.decodeControl(ctrlFrame.payload)
        assertEquals("forward", gotCtrl.mode)
        assertEquals(true, gotCtrl.enableForward)
        assertEquals(false, gotCtrl.enableReverse)
        assertEquals(1400, gotCtrl.mtu)

        val statsFrame = TxProto.encodeStats(
            TxProto.StatsPayload(batteryPct = 0, networkType = "wifi", rxBytes = 0L, txBytes = 2000L),
        )
        val statsJson = statsFrame.payload.decodeToString()
        assertTrue(statsJson.contains("\"battery_pct\":0"))
        assertTrue(statsJson.contains("\"rx_bytes\":0"))
        assertFalse(statsJson.contains("\"thermal_state\""))
        val gotStats = TxProto.decodeStats(statsFrame.payload)
        assertEquals(0, gotStats.batteryPct)
        assertEquals("wifi", gotStats.networkType)
        assertEquals(2000L, gotStats.txBytes)

        // Invalid header & truncated batch rejection
        assertThrows(IllegalArgumentException::class.java) {
            TxProto.decodeFrame(ByteArrayInputStream(hexToBytes("000001030000000000000000")))
        }
        assertThrows(IllegalArgumentException::class.java) {
            TxProto.decodeFrame(ByteArrayInputStream(hexToBytes("545802030000000000000000")))
        }
        assertThrows(IllegalArgumentException::class.java) {
            TxProto.unpackBatch(byteArrayOf(0x00, 0x05, 0x01))
        }
    }

    @Test
    fun helloUserAgentRoundTripAndDefaultOmission() {
        val plainFrame = TxProto.encodeHello(
            TxProto.TYPE_HELLO,
            TxProto.HelloPayload(deviceId = "DEV-1", status = "ok"),
        )
        assertFalse(plainFrame.payload.decodeToString().contains("\"user_agent\""))

        val ua = "Mozilla/5.0 (Linux; Android 16; Pixel 10 Pro XL) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Mobile Safari/537.36"
        val maskedFrame = TxProto.encodeHello(
            TxProto.TYPE_HELLO,
            TxProto.HelloPayload(deviceId = "DEV-1", mode = "forward", status = "ok", userAgent = ua),
        )
        assertTrue(maskedFrame.payload.decodeToString().contains("\"user_agent\""))
        val decoded = TxProto.decodeHello(maskedFrame.payload)
        assertEquals(ua, decoded.userAgent)
    }

    private fun encodeToBytes(frame: TxFrame): ByteArray {
        val out = ByteArrayOutputStream()
        TxProto.encodeFrame(out, frame)
        return out.toByteArray()
    }

    private fun hexToBytes(hex: String): ByteArray {
        require(hex.length % 2 == 0) { "odd hex length" }
        return ByteArray(hex.length / 2) { idx ->
            hex.substring(idx * 2, idx * 2 + 2).toInt(16).toByte()
        }
    }
}
