package dev.tetherx.app.proto

import kotlinx.serialization.EncodeDefault
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.decodeFromString
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.io.EOFException
import java.io.InputStream
import java.io.OutputStream
import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress

/**
 * Represents a single TX v1 wire frame.
 */
data class TxFrame(
    val type: Byte,
    val flags: Int = 0,
    val streamId: Int = 0,
    val payload: ByteArray = ByteArray(0),
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is TxFrame) return false
        return type == other.type &&
            flags == other.flags &&
            streamId == other.streamId &&
            payload.contentEquals(other.payload)
    }

    override fun hashCode(): Int {
        var result = type.toInt()
        result = 31 * result + flags
        result = 31 * result + streamId
        result = 31 * result + payload.contentHashCode()
        return result
    }
}

/**
 * Clean-room TX v1 binary wire codec matching Go package `internal/proto` byte-for-byte.
 */
object TxProto {
    const val MAGIC: Int = 0x5458
    const val VERSION: Byte = 1
    const val HEADER_SIZE: Int = 12
    const val MAX_PAYLOAD_BYTES: Int = 262144
    const val INITIAL_WINDOW: Int = 262144
    const val DEFAULT_STREAM_WINDOW: Int = 2 * 1024 * 1024

    // Frame types
    const val TYPE_HELLO: Byte = 0x01
    const val TYPE_HELLO_ACK: Byte = 0x02
    const val TYPE_PING: Byte = 0x03
    const val TYPE_PONG: Byte = 0x04
    const val TYPE_IP_PACKET: Byte = 0x10
    const val TYPE_TCP_OPEN: Byte = 0x20
    const val TYPE_TCP_OPEN_ACK: Byte = 0x21
    const val TYPE_TCP_DATA: Byte = 0x22
    const val TYPE_TCP_WINDOW: Byte = 0x23
    const val TYPE_TCP_CLOSE: Byte = 0x24
    const val TYPE_UDP_DATAGRAM: Byte = 0x30
    const val TYPE_ICMP_ECHO: Byte = 0x40
    const val TYPE_ICMP_REPLY: Byte = 0x41
    const val TYPE_CONTROL: Byte = 0x50
    const val TYPE_STATS: Byte = 0x51

    // Header flags
    const val FLAG_BATCH: Int = 0x0001
    const val FLAG_IPV6: Int = 0x0002

    // TCP_CLOSE flags
    const val TCP_CLOSE_FIN: Byte = 0x01
    const val TCP_CLOSE_RST: Byte = 0x02

    // Address family tags
    const val ADDR_FAMILY_IPV4: Byte = 4
    const val ADDR_FAMILY_IPV6: Byte = 6

    @OptIn(ExperimentalSerializationApi::class)
    private val jsonCodec = Json {
        encodeDefaults = false
        explicitNulls = false
        ignoreUnknownKeys = true
        coerceInputValues = true
    }

    @OptIn(ExperimentalSerializationApi::class)
    @Serializable
    data class HelloPayload(
        @EncodeDefault(EncodeDefault.Mode.ALWAYS)
        val version: Int = VERSION.toInt(),
        @SerialName("device_id") val deviceId: String = "",
        @SerialName("device_name") val deviceName: String = "",
        val capabilities: List<String> = emptyList(),
        val mode: String = "",
        val ipv4: String = "",
        val ipv6: String = "",
        val mtu: Int = 0,
        val dns: List<String> = emptyList(),
        val status: String = "",
        val error: String = "",
        @SerialName("user_agent") val userAgent: String = "",
        // Session resume (docs/session-resume.md); defaults are omitted on the wire.
        @SerialName("resume_token") val resumeToken: String = "",
        val resumed: Boolean = false,
        @SerialName("resume_window_ms") val resumeWindowMs: Int = 0,
    )

    @Serializable
    data class ControlPayload(
        val mode: String = "",
        @SerialName("enable_forward") val enableForward: Boolean? = null,
        @SerialName("enable_reverse") val enableReverse: Boolean? = null,
        val mtu: Int = 0,
        @SerialName("dns_servers") val dnsServers: List<String> = emptyList(),
        val status: String = "",
    )

    @OptIn(ExperimentalSerializationApi::class)
    @Serializable
    data class StatsPayload(
        @EncodeDefault(EncodeDefault.Mode.ALWAYS)
        @SerialName("battery_pct") val batteryPct: Int = 0,
        @SerialName("thermal_state") val thermalState: String = "",
        @SerialName("network_type") val networkType: String = "",
        @EncodeDefault(EncodeDefault.Mode.ALWAYS)
        @SerialName("rx_bytes") val rxBytes: Long = 0L,
        @EncodeDefault(EncodeDefault.Mode.ALWAYS)
        @SerialName("tx_bytes") val txBytes: Long = 0L,
        // Signal coach (optional; omitted when null, ignored by old daemons).
        val cell: CellStats? = null,
        @SerialName("battery_temp_c") val batteryTempC: Double? = null,
        val charging: Boolean? = null,
        @SerialName("thermal_status") val thermalStatus: Int? = null,
    )

    /** Serving-cell radio quality (see internal/proto CellStats on the daemon). */
    @Serializable
    data class CellStats(
        val rat: String? = null,
        @SerialName("nr_state") val nrState: String? = null,
        val carrier: String? = null,
        val level: Int? = null,
        val rsrp: Int? = null,
        val rsrq: Int? = null,
        val sinr: Int? = null,
        val rssi: Int? = null,
        @SerialName("nr_rsrp") val nrRsrp: Int? = null,
        @SerialName("nr_rsrq") val nrRsrq: Int? = null,
        @SerialName("nr_sinr") val nrSinr: Int? = null,
        val band: String? = null,
        val arfcn: Int? = null,
        val pci: Int? = null,
        @SerialName("cell_id") val cellId: Long? = null,
        val note: String? = null,
    )

    data class TcpOpenPayload(
        val dstIp: InetAddress,
        val dstPort: Int,
        val initialWindow: Long = INITIAL_WINDOW.toLong(),
    )

    data class TcpOpenAckPayload(
        val statusCode: Long,
        val initialWindow: Long = INITIAL_WINDOW.toLong(),
    )

    data class UdpDatagramPayload(
        val srcPort: Int,
        val dstIp: InetAddress,
        val dstPort: Int,
        val data: ByteArray,
    ) {
        override fun equals(other: Any?): Boolean {
            if (this === other) return true
            if (other !is UdpDatagramPayload) return false
            return srcPort == other.srcPort &&
                dstIp == other.dstIp &&
                dstPort == other.dstPort &&
                data.contentEquals(other.data)
        }

        override fun hashCode(): Int {
            var result = srcPort
            result = 31 * result + dstIp.hashCode()
            result = 31 * result + dstPort
            result = 31 * result + data.contentHashCode()
            return result
        }
    }

    data class IcmpPayload(
        val dstIp: InetAddress,
        val identifier: Int,
        val sequence: Int,
        val data: ByteArray,
    ) {
        override fun equals(other: Any?): Boolean {
            if (this === other) return true
            if (other !is IcmpPayload) return false
            return dstIp == other.dstIp &&
                identifier == other.identifier &&
                sequence == other.sequence &&
                data.contentEquals(other.data)
        }

        override fun hashCode(): Int {
            var result = dstIp.hashCode()
            result = 31 * result + identifier
            result = 31 * result + sequence
            result = 31 * result + data.contentHashCode()
            return result
        }
    }

    /** Writes [frame] to [out] as a 12-byte big-endian TX v1 header plus payload without extra array copies. */
    fun encodeFrame(out: OutputStream, frame: TxFrame) {
        require(frame.flags in 0..0xFFFF) { "TX frame flags out of range: ${frame.flags}" }
        require(frame.streamId in 0..0xFFFF) { "TX frame streamId out of range: ${frame.streamId}" }
        require(frame.payload.size <= MAX_PAYLOAD_BYTES) {
            "TX frame payload exceeds maximum size: ${frame.payload.size} > $MAX_PAYLOAD_BYTES"
        }

        val hdr = ByteArray(HEADER_SIZE)
        putU16BE(hdr, 0, MAGIC)
        hdr[2] = VERSION
        hdr[3] = frame.type
        putU16BE(hdr, 4, frame.flags)
        putU16BE(hdr, 6, frame.streamId)
        putU32BE(hdr, 8, frame.payload.size.toLong())
        out.write(hdr)
        if (frame.payload.isNotEmpty()) {
            out.write(frame.payload)
        }
    }

    /** Reads and validates a single TX v1 frame from [input]. */
    fun decodeFrame(input: InputStream): TxFrame {
        val hdr = ByteArray(HEADER_SIZE)
        readFully(input, hdr)

        val magic = getU16BE(hdr, 0)
        require(magic == MAGIC) {
            "invalid TX frame magic: 0x%04x".format(magic)
        }
        val version = hdr[2]
        require(version == VERSION) {
            "unsupported TX protocol version: ${version.toInt() and 0xFF}"
        }
        val length = getU32BE(hdr, 8)
        require(length <= MAX_PAYLOAD_BYTES.toLong()) {
            "TX frame payload exceeds maximum size: $length > $MAX_PAYLOAD_BYTES"
        }

        val payloadLen = length.toInt()
        val payload = if (payloadLen > 0) {
            ByteArray(payloadLen).also { readFully(input, it) }
        } else {
            ByteArray(0)
        }

        return TxFrame(
            type = hdr[3],
            flags = getU16BE(hdr, 4),
            streamId = getU16BE(hdr, 6),
            payload = payload,
        )
    }

    /** Encodes sub-packets as consecutive [uint16_be len][bytes] entries. */
    fun packBatch(packets: List<ByteArray>): ByteArray {
        var total = 0
        for (pkt in packets) {
            require(pkt.size <= 0xFFFF) { "sub-packet length ${pkt.size} exceeds uint16" }
            total += 2 + pkt.size
            require(total <= MAX_PAYLOAD_BYTES) {
                "TX batch payload exceeds maximum size: $total > $MAX_PAYLOAD_BYTES"
            }
        }
        val out = ByteArray(total)
        var off = 0
        for (pkt in packets) {
            putU16BE(out, off, pkt.size)
            off += 2
            pkt.copyInto(out, destinationOffset = off)
            off += pkt.size
        }
        return out
    }

    /** Decodes a batch payload produced by [packBatch]. */
    fun unpackBatch(payload: ByteArray): List<ByteArray> {
        require(payload.size <= MAX_PAYLOAD_BYTES) {
            "TX batch payload exceeds maximum size: ${payload.size} > $MAX_PAYLOAD_BYTES"
        }
        val packets = ArrayList<ByteArray>()
        var off = 0
        while (off < payload.size) {
            require(payload.size - off >= 2) {
                "invalid TX batch payload: truncated packet length at offset $off"
            }
            val pktLen = getU16BE(payload, off)
            off += 2
            require(payload.size - off >= pktLen) {
                "invalid TX batch payload: truncated body at offset $off (need $pktLen, have ${payload.size - off})"
            }
            packets.add(payload.copyOfRange(off, off + pktLen))
            off += pktLen
        }
        return packets
    }

    fun encodeHello(frameType: Byte, payload: HelloPayload): TxFrame {
        require(frameType == TYPE_HELLO || frameType == TYPE_HELLO_ACK) {
            "invalid hello frame type: 0x%02x".format(frameType)
        }
        val normalized = if (payload.version == 0) payload.copy(version = VERSION.toInt()) else payload
        return encodeJsonFrame(frameType, 0, normalized)
    }

    fun decodeHello(payload: ByteArray): HelloPayload = decodeJson(payload)

    fun encodePing(frameType: Byte, timestampNs: Long): TxFrame {
        require(frameType == TYPE_PING || frameType == TYPE_PONG) {
            "invalid ping frame type: 0x%02x".format(frameType)
        }
        val buf = ByteArray(8)
        putI64BE(buf, 0, timestampNs)
        return TxFrame(type = frameType, payload = buf)
    }

    fun decodePing(payload: ByteArray): Long {
        require(payload.size == 8) { "ping payload length ${payload.size} != 8" }
        return getI64BE(payload, 0)
    }

    fun encodeTcpOpen(streamId: Int, payload: TcpOpenPayload): TxFrame {
        require(streamId in 0..0xFFFF) { "streamId out of range: $streamId" }
        require(payload.dstPort in 0..0xFFFF) { "dstPort out of range: ${payload.dstPort}" }
        require(payload.initialWindow in 0L..0xFFFF_FFFFL) {
            "initialWindow out of uint32 range: ${payload.initialWindow}"
        }
        val (fam, addrBytes, isV6) = encodeAddr(payload.dstIp)
        val buf = ByteArray(1 + addrBytes.size + 2 + 4)
        buf[0] = fam
        addrBytes.copyInto(buf, destinationOffset = 1)
        val off = 1 + addrBytes.size
        putU16BE(buf, off, payload.dstPort)
        putU32BE(buf, off + 2, payload.initialWindow)
        return TxFrame(
            type = TYPE_TCP_OPEN,
            flags = if (isV6) FLAG_IPV6 else 0,
            streamId = streamId,
            payload = buf,
        )
    }

    fun decodeTcpOpen(frame: TxFrame): TcpOpenPayload {
        val (ip, consumed) = decodeAddr(frame.payload, (frame.flags and FLAG_IPV6) != 0)
        require(frame.payload.size - consumed == 6) {
            "tcp_open trailing bytes ${frame.payload.size - consumed} != 6"
        }
        return TcpOpenPayload(
            dstIp = ip,
            dstPort = getU16BE(frame.payload, consumed),
            initialWindow = getU32BE(frame.payload, consumed + 2),
        )
    }

    fun encodeTcpOpenAck(streamId: Int, payload: TcpOpenAckPayload): TxFrame {
        require(streamId in 0..0xFFFF) { "streamId out of range: $streamId" }
        require(payload.statusCode in 0L..0xFFFF_FFFFL) { "statusCode out of uint32 range" }
        require(payload.initialWindow in 0L..0xFFFF_FFFFL) { "initialWindow out of uint32 range" }
        val buf = ByteArray(8)
        putU32BE(buf, 0, payload.statusCode)
        putU32BE(buf, 4, payload.initialWindow)
        return TxFrame(type = TYPE_TCP_OPEN_ACK, streamId = streamId, payload = buf)
    }

    fun decodeTcpOpenAck(payload: ByteArray): TcpOpenAckPayload {
        require(payload.size == 8) { "tcp_open_ack length ${payload.size} != 8" }
        return TcpOpenAckPayload(
            statusCode = getU32BE(payload, 0),
            initialWindow = getU32BE(payload, 4),
        )
    }

    fun encodeTcpWindow(streamId: Int, creditDelta: Long): TxFrame {
        require(streamId in 0..0xFFFF) { "streamId out of range: $streamId" }
        require(creditDelta in 0L..0xFFFF_FFFFL) { "creditDelta out of uint32 range" }
        val buf = ByteArray(4)
        putU32BE(buf, 0, creditDelta)
        return TxFrame(type = TYPE_TCP_WINDOW, streamId = streamId, payload = buf)
    }

    fun decodeTcpWindow(payload: ByteArray): Long {
        require(payload.size == 4) { "tcp_window length ${payload.size} != 4" }
        return getU32BE(payload, 0)
    }

    fun encodeTcpClose(streamId: Int, closeFlags: Byte): TxFrame {
        require(streamId in 0..0xFFFF) { "streamId out of range: $streamId" }
        return TxFrame(type = TYPE_TCP_CLOSE, streamId = streamId, payload = byteArrayOf(closeFlags))
    }

    fun decodeTcpClose(payload: ByteArray): Byte {
        require(payload.size == 1) { "tcp_close length ${payload.size} != 1" }
        return payload[0]
    }

    fun encodeUdpDatagram(flowId: Int, payload: UdpDatagramPayload): TxFrame {
        require(flowId in 0..0xFFFF) { "flowId out of range: $flowId" }
        require(payload.srcPort in 0..0xFFFF) { "srcPort out of range: ${payload.srcPort}" }
        require(payload.dstPort in 0..0xFFFF) { "dstPort out of range: ${payload.dstPort}" }
        val (fam, addrBytes, isV6) = encodeAddr(payload.dstIp)
        val hdrLen = 1 + 2 + addrBytes.size + 2
        require(hdrLen + payload.data.size <= MAX_PAYLOAD_BYTES) {
            "udp_datagram exceeds max payload: ${hdrLen + payload.data.size} > $MAX_PAYLOAD_BYTES"
        }
        val buf = ByteArray(hdrLen + payload.data.size)
        buf[0] = fam
        putU16BE(buf, 1, payload.srcPort)
        addrBytes.copyInto(buf, destinationOffset = 3)
        val off = 3 + addrBytes.size
        putU16BE(buf, off, payload.dstPort)
        payload.data.copyInto(buf, destinationOffset = off + 2)
        return TxFrame(
            type = TYPE_UDP_DATAGRAM,
            flags = if (isV6) FLAG_IPV6 else 0,
            streamId = flowId,
            payload = buf,
        )
    }

    fun decodeUdpDatagram(frame: TxFrame): UdpDatagramPayload {
        require(frame.payload.size >= 3) { "udp payload too short" }
        val fam = frame.payload[0]
        val srcPort = getU16BE(frame.payload, 1)
        val (ip, consumed) = decodeAddrWithFamily(
            fam,
            frame.payload,
            offset = 3,
            flagV6 = (frame.flags and FLAG_IPV6) != 0,
        )
        val restOffset = 3 + consumed
        require(frame.payload.size - restOffset >= 2) { "missing udp dst port" }
        val dstPort = getU16BE(frame.payload, restOffset)
        val data = frame.payload.copyOfRange(restOffset + 2, frame.payload.size)
        return UdpDatagramPayload(srcPort = srcPort, dstIp = ip, dstPort = dstPort, data = data)
    }

    fun encodeIcmp(frameType: Byte, seqId: Int, payload: IcmpPayload): TxFrame {
        require(frameType == TYPE_ICMP_ECHO || frameType == TYPE_ICMP_REPLY) {
            "invalid icmp frame type: 0x%02x".format(frameType)
        }
        require(seqId in 0..0xFFFF) { "seqId out of range: $seqId" }
        require(payload.identifier in 0..0xFFFF) { "identifier out of range: ${payload.identifier}" }
        require(payload.sequence in 0..0xFFFF) { "sequence out of range: ${payload.sequence}" }
        val (fam, addrBytes, isV6) = encodeAddr(payload.dstIp)
        val hdrLen = 1 + addrBytes.size + 4
        require(hdrLen + payload.data.size <= MAX_PAYLOAD_BYTES) {
            "icmp payload exceeds max size: ${hdrLen + payload.data.size} > $MAX_PAYLOAD_BYTES"
        }
        val buf = ByteArray(hdrLen + payload.data.size)
        buf[0] = fam
        addrBytes.copyInto(buf, destinationOffset = 1)
        val off = 1 + addrBytes.size
        putU16BE(buf, off, payload.identifier)
        putU16BE(buf, off + 2, payload.sequence)
        payload.data.copyInto(buf, destinationOffset = off + 4)
        return TxFrame(
            type = frameType,
            flags = if (isV6) FLAG_IPV6 else 0,
            streamId = seqId,
            payload = buf,
        )
    }

    fun decodeIcmp(frame: TxFrame): IcmpPayload {
        val (ip, consumed) = decodeAddr(frame.payload, (frame.flags and FLAG_IPV6) != 0)
        require(frame.payload.size - consumed >= 4) { "missing icmp header fields" }
        return IcmpPayload(
            dstIp = ip,
            identifier = getU16BE(frame.payload, consumed),
            sequence = getU16BE(frame.payload, consumed + 2),
            data = frame.payload.copyOfRange(consumed + 4, frame.payload.size),
        )
    }

    fun encodeControl(payload: ControlPayload): TxFrame = encodeJsonFrame(TYPE_CONTROL, 0, payload)

    fun decodeControl(payload: ByteArray): ControlPayload = decodeJson(payload)

    fun encodeStats(payload: StatsPayload): TxFrame = encodeJsonFrame(TYPE_STATS, 0, payload)

    fun decodeStats(payload: ByteArray): StatsPayload = decodeJson(payload)

    fun encodeIpPacket(packet: ByteArray): TxFrame {
        require(packet.size <= MAX_PAYLOAD_BYTES) {
            "IP packet exceeds maximum payload size: ${packet.size} > $MAX_PAYLOAD_BYTES"
        }
        val isV6 = packet.isNotEmpty() && ((packet[0].toInt() ushr 4) and 0x0F) == 6
        return TxFrame(
            type = TYPE_IP_PACKET,
            flags = if (isV6) FLAG_IPV6 else 0,
            payload = packet,
        )
    }

    fun encodeIpBatch(packets: List<ByteArray>): TxFrame = TxFrame(
        type = TYPE_IP_PACKET,
        flags = FLAG_BATCH,
        payload = packBatch(packets),
    )

    private inline fun <reified T> encodeJsonFrame(frameType: Byte, streamId: Int, value: T): TxFrame {
        val raw = jsonCodec.encodeToString(value).encodeToByteArray()
        require(raw.size <= MAX_PAYLOAD_BYTES) {
            "JSON payload exceeds maximum size: ${raw.size} > $MAX_PAYLOAD_BYTES"
        }
        return TxFrame(type = frameType, streamId = streamId, payload = raw)
    }

    private inline fun <reified T> decodeJson(payload: ByteArray): T {
        return try {
            jsonCodec.decodeFromString(payload.decodeToString())
        } catch (e: SerializationException) {
            throw IllegalArgumentException("invalid TX JSON payload: ${e.message}", e)
        }
    }

    private data class EncodedAddr(val family: Byte, val bytes: ByteArray, val isV6: Boolean)

    private fun encodeAddr(ip: InetAddress): EncodedAddr {
        val raw = ip.address
        if (ip is Inet4Address || raw.size == 4) {
            return EncodedAddr(ADDR_FAMILY_IPV4, raw.copyOf(4), false)
        }
        if (ip is Inet6Address && raw.size == 16) {
            // Unmap IPv4-mapped IPv6 addresses (::ffff:a.b.c.d) to match Go netip.Addr.Unmap().
            if (isIPv4MappedV6(raw)) {
                return EncodedAddr(ADDR_FAMILY_IPV4, raw.copyOfRange(12, 16), false)
            }
            return EncodedAddr(ADDR_FAMILY_IPV6, raw.copyOf(16), true)
        }
        throw IllegalArgumentException("unsupported IP address length: ${raw.size}")
    }

    private fun isIPv4MappedV6(raw: ByteArray): Boolean {
        if (raw.size != 16) return false
        for (i in 0 until 10) {
            if (raw[i] != 0.toByte()) return false
        }
        return raw[10] == 0xFF.toByte() && raw[11] == 0xFF.toByte()
    }

    private fun decodeAddr(data: ByteArray, flagV6: Boolean): Pair<InetAddress, Int> {
        require(data.isNotEmpty()) { "missing address family" }
        val (ip, consumed) = decodeAddrWithFamily(data[0], data, offset = 1, flagV6 = flagV6)
        return ip to (1 + consumed)
    }

    private fun decodeAddrWithFamily(
        family: Byte,
        data: ByteArray,
        offset: Int,
        flagV6: Boolean,
    ): Pair<InetAddress, Int> {
        return when (family) {
            ADDR_FAMILY_IPV4 -> {
                require(!flagV6) { "address family IPv4 conflicts with FLAG_IPV6" }
                require(data.size - offset >= 4) { "truncated IPv4 address" }
                InetAddress.getByAddress(data.copyOfRange(offset, offset + 4)) to 4
            }
            ADDR_FAMILY_IPV6 -> {
                require(data.size - offset >= 16) { "truncated IPv6 address" }
                InetAddress.getByAddress(data.copyOfRange(offset, offset + 16)) to 16
            }
            else -> throw IllegalArgumentException("unknown address family: ${family.toInt() and 0xFF}")
        }
    }

    private fun readFully(input: InputStream, buf: ByteArray) {
        var off = 0
        while (off < buf.size) {
            val n = input.read(buf, off, buf.size - off)
            if (n < 0) {
                throw EOFException("unexpected EOF after reading $off of ${buf.size} bytes")
            }
            off += n
        }
    }

    private fun getU16BE(buf: ByteArray, off: Int): Int =
        ((buf[off].toInt() and 0xFF) shl 8) or (buf[off + 1].toInt() and 0xFF)

    private fun putU16BE(buf: ByteArray, off: Int, value: Int) {
        buf[off] = ((value ushr 8) and 0xFF).toByte()
        buf[off + 1] = (value and 0xFF).toByte()
    }

    private fun getU32BE(buf: ByteArray, off: Int): Long =
        ((buf[off].toLong() and 0xFFL) shl 24) or
            ((buf[off + 1].toLong() and 0xFFL) shl 16) or
            ((buf[off + 2].toLong() and 0xFFL) shl 8) or
            (buf[off + 3].toLong() and 0xFFL)

    private fun putU32BE(buf: ByteArray, off: Int, value: Long) {
        buf[off] = ((value ushr 24) and 0xFFL).toByte()
        buf[off + 1] = ((value ushr 16) and 0xFFL).toByte()
        buf[off + 2] = ((value ushr 8) and 0xFFL).toByte()
        buf[off + 3] = (value and 0xFFL).toByte()
    }

    private fun getI64BE(buf: ByteArray, off: Int): Long =
        ((buf[off].toLong() and 0xFFL) shl 56) or
            ((buf[off + 1].toLong() and 0xFFL) shl 48) or
            ((buf[off + 2].toLong() and 0xFFL) shl 40) or
            ((buf[off + 3].toLong() and 0xFFL) shl 32) or
            ((buf[off + 4].toLong() and 0xFFL) shl 24) or
            ((buf[off + 5].toLong() and 0xFFL) shl 16) or
            ((buf[off + 6].toLong() and 0xFFL) shl 8) or
            (buf[off + 7].toLong() and 0xFFL)

    private fun putI64BE(buf: ByteArray, off: Int, value: Long) {
        buf[off] = ((value ushr 56) and 0xFFL).toByte()
        buf[off + 1] = ((value ushr 48) and 0xFFL).toByte()
        buf[off + 2] = ((value ushr 40) and 0xFFL).toByte()
        buf[off + 3] = ((value ushr 32) and 0xFFL).toByte()
        buf[off + 4] = ((value ushr 24) and 0xFFL).toByte()
        buf[off + 5] = ((value ushr 16) and 0xFFL).toByte()
        buf[off + 6] = ((value ushr 8) and 0xFFL).toByte()
        buf[off + 7] = (value and 0xFFL).toByte()
    }
}
