package dev.tetherx.app.proto

/**
 * Session-resume core (docs/session-resume.md), mirroring internal/session/resume.go and
 * internal/proto/resume.go on the daemon. Not wired into SessionEngine yet: the app never
 * advertises [CAP_RESUME], so nothing changes on the wire.
 */
object ResumeProto {
    const val CAP_RESUME = "resume"
    const val TYPE_TCP_ACK: Byte = 0x25
    const val TYPE_RESUME: Byte = 0x52
    const val RESUME_VERSION: Int = 1
    const val RESUME_FLAG_FINAL: Int = 0x01
    const val STATE_FIN_RECEIVED: Int = 0x01
    const val STATE_FIN_SENT: Int = 0x02
    private const val HEADER = 4
    private const val ENTRY = 2 + 8 + 8 + 1

    data class StreamState(
        val streamId: Int,
        val rxBytes: Long,
        val creditIssued: Long,
        val flags: Int = 0,
    )

    fun encodeTcpAck(streamId: Int, rxTotal: Long): TxFrame {
        val buf = ByteArray(8)
        putU64(buf, 0, rxTotal)
        return TxFrame(type = TYPE_TCP_ACK, streamId = streamId, payload = buf)
    }

    fun decodeTcpAck(payload: ByteArray): Long {
        require(payload.size == 8) { "tcp_ack length ${payload.size} != 8" }
        return getU64(payload, 0)
    }

    /** Encodes one RESUME payload (callers split lists above ~13k streams). */
    fun encodeResume(states: List<StreamState>, final: Boolean = true): TxFrame {
        require(states.size <= 0xFFFF)
        val buf = ByteArray(HEADER + states.size * ENTRY)
        buf[0] = RESUME_VERSION.toByte()
        buf[1] = if (final) RESUME_FLAG_FINAL.toByte() else 0
        buf[2] = (states.size ushr 8).toByte()
        buf[3] = states.size.toByte()
        var off = HEADER
        for (s in states) {
            buf[off] = (s.streamId ushr 8).toByte()
            buf[off + 1] = s.streamId.toByte()
            putU64(buf, off + 2, s.rxBytes)
            putU64(buf, off + 10, s.creditIssued)
            buf[off + 18] = s.flags.toByte()
            off += ENTRY
        }
        return TxFrame(type = TYPE_RESUME, payload = buf)
    }

    /** Decodes a RESUME payload: (entries, final). */
    fun decodeResume(payload: ByteArray): Pair<List<StreamState>, Boolean> {
        require(payload.size >= HEADER) { "resume payload too short" }
        require(payload[0].toInt() == RESUME_VERSION) { "resume version ${payload[0]}" }
        val n = ((payload[2].toInt() and 0xFF) shl 8) or (payload[3].toInt() and 0xFF)
        require(payload.size == HEADER + n * ENTRY) { "resume length ${payload.size} for $n entries" }
        val out = ArrayList<StreamState>(n)
        var off = HEADER
        repeat(n) {
            out += StreamState(
                streamId = ((payload[off].toInt() and 0xFF) shl 8) or (payload[off + 1].toInt() and 0xFF),
                rxBytes = getU64(payload, off + 2),
                creditIssued = getU64(payload, off + 10),
                flags = payload[off + 18].toInt() and 0xFF,
            )
            off += ENTRY
        }
        return out to ((payload[1].toInt() and RESUME_FLAG_FINAL) != 0)
    }

    private fun putU64(b: ByteArray, off: Int, v: Long) {
        for (i in 0 until 8) b[off + i] = (v ushr (56 - 8 * i)).toByte()
    }

    private fun getU64(b: ByteArray, off: Int): Long {
        var v = 0L
        for (i in 0 until 8) v = (v shl 8) or (b[off + i].toLong() and 0xFF)
        return v
    }
}

/** Thrown when the peer needs bytes no longer held (or never sent): reset, never patch. */
class ReplayGapException(message: String) : IllegalStateException(message)

/**
 * Sent-but-unacknowledged bytes of one stream, covering absolute offsets [base, next).
 * Not thread-safe; [ResumeStream] guards it.
 */
class ReplayBuffer(private val capBytes: Int = 0) {
    var base: Long = 0L
        private set
    private val chunks = ArrayDeque<ByteArray>()
    private var headSkip = 0
    var held: Int = 0
        private set

    val next: Long get() = base + held

    /** Records [data] as sent; returns its offset, or -1 if the cap would be exceeded. */
    fun append(data: ByteArray): Long {
        if (capBytes > 0 && held.toLong() + data.size > capBytes) return -1L
        val seq = next
        if (data.isNotEmpty()) {
            chunks.addLast(data.copyOf())
            held += data.size
        }
        return seq
    }

    /** Drops bytes below [upTo]; stale acks are ignored, future ones clamped to [next]. */
    fun ack(upTo: Long) {
        if (upTo <= base) return
        var drop = (minOf(upTo, next) - base).toInt()
        base += drop
        held -= drop
        while (drop > 0) {
            val head = chunks.first()
            val avail = head.size - headSkip
            if (drop >= avail) {
                chunks.removeFirst()
                headSkip = 0
                drop -= avail
            } else {
                headSkip += drop
                drop = 0
            }
        }
    }

    /** Bytes the peer still needs when it has received [rx] bytes. */
    fun from(rx: Long): ByteArray {
        if (rx < base || rx > next) throw ReplayGapException("peer has $rx, buffer holds [$base,$next)")
        val out = ByteArray((next - rx).toInt())
        var skip = (rx - base).toInt() + headSkip
        var pos = 0
        for (c in chunks) {
            if (skip >= c.size) {
                skip -= c.size
                continue
            }
            val n = c.size - skip
            c.copyInto(out, pos, skip, c.size)
            pos += n
            skip = 0
        }
        return out
    }
}

/** Per-stream resume accounting: replay, bytes received, credit issued and received. */
class ResumeStream(val streamId: Int, replayCap: Int = 0) {
    private val lock = Any()
    private val replay = ReplayBuffer(replayCap)
    private var rxTotal = 0L
    private var creditIssued = 0L
    private var creditGot = 0L
    var finSent = false
    var finReceived = false

    data class Plan(val retransmit: ByteArray, val creditAdd: Long, val resendFin: Boolean)

    fun onSend(data: ByteArray): Long = synchronized(lock) { replay.append(data) }

    fun onReceive(n: Int): Long = synchronized(lock) { rxTotal += n; rxTotal }

    fun onCreditIssued(delta: Long) = synchronized(lock) { creditIssued += delta }

    /** Credit is only granted for consumed bytes, so it also acknowledges them. */
    fun onCreditReceived(delta: Long) = synchronized(lock) {
        creditGot += delta
        replay.ack(creditGot)
    }

    fun onAck(rx: Long) = synchronized(lock) { replay.ack(rx) }

    fun heldBytes(): Int = synchronized(lock) { replay.held }

    fun state(): ResumeProto.StreamState = synchronized(lock) {
        var flags = 0
        if (finReceived) flags = flags or ResumeProto.STATE_FIN_RECEIVED
        if (finSent) flags = flags or ResumeProto.STATE_FIN_SENT
        ResumeProto.StreamState(streamId, rxTotal, creditIssued, flags)
    }

    /** Applies the peer's RESUME entry; throws [ReplayGapException] if the stream must reset. */
    fun resume(peer: ResumeProto.StreamState): Plan = synchronized(lock) {
        val data = replay.from(peer.rxBytes)
        replay.ack(peer.rxBytes)
        val missing = (peer.creditIssued - creditGot).coerceIn(0L, 0xFFFF_FFFFL)
        creditGot += missing
        Plan(data, missing, finSent && (peer.flags and ResumeProto.STATE_FIN_RECEIVED) == 0)
    }
}
