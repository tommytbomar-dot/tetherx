package dev.tetherx.app.proto

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import kotlin.random.Random

class ResumeCoreTest {
    private fun hex(b: ByteArray) = b.joinToString("") { "%02x".format(it) }

    @Test
    fun resumePayloadMatchesGoGolden() {
        // Same bytes as internal/proto TestResumeGolden.
        val f = ResumeProto.encodeResume(listOf(ResumeProto.StreamState(1, 12345, 7, ResumeProto.STATE_FIN_RECEIVED)))
        assertEquals(ResumeProto.TYPE_RESUME, f.type)
        assertEquals("0101000100010000000000003039000000000000000701", hex(f.payload))
        val (states, final) = ResumeProto.decodeResume(f.payload)
        assertTrue(final)
        assertEquals(ResumeProto.StreamState(1, 12345, 7, 1), states.single())
        assertThrows(IllegalArgumentException::class.java) { ResumeProto.decodeResume(byteArrayOf(9, 1, 0, 0)) }
        assertThrows(IllegalArgumentException::class.java) { ResumeProto.decodeResume(byteArrayOf(1, 1, 0, 1)) }
    }

    @Test
    fun tcpAckRoundTripsThroughFrameCodec() {
        val out = ByteArrayOutputStream()
        TxProto.encodeFrame(out, ResumeProto.encodeTcpAck(9, (1L shl 33) + 5))
        val f = TxProto.decodeFrame(out.toByteArray().inputStream())
        assertEquals(ResumeProto.TYPE_TCP_ACK, f.type)
        assertEquals(9, f.streamId)
        assertEquals((1L shl 33) + 5, ResumeProto.decodeTcpAck(f.payload))
    }

    @Test
    fun oldHelloDecoderIgnoresResumeFields() {
        val json = """{"version":1,"device_id":"d","capabilities":["forward","resume"],"status":"ok",
            "resume_token":"00112233445566778899aabbccddeeff","resumed":true,"resume_window_ms":60000}"""
        val hello = TxProto.decodeHello(json.toByteArray())
        assertEquals("d", hello.deviceId)
        assertTrue(ResumeProto.CAP_RESUME in hello.capabilities)
    }

    @Test
    fun replayBufferAckAndFrom() {
        val r = ReplayBuffer()
        assertEquals(0L, r.append("hello ".toByteArray()))
        assertEquals(6L, r.append("world".toByteArray()))
        r.ack(3)
        assertEquals("lo world", String(r.from(3)))
        assertEquals("world", String(r.from(6)))
        assertEquals(0, r.from(11).size)
        assertThrows(ReplayGapException::class.java) { r.from(2) }
        assertThrows(ReplayGapException::class.java) { r.from(12) }
        r.ack(100) // clamped
        assertEquals(11L, r.base)
        assertEquals(0, r.held)
    }

    @Test
    fun replayBufferCap() {
        val r = ReplayBuffer(capBytes = 10)
        assertEquals(0L, r.append(ByteArray(8)))
        assertEquals(-1L, r.append(ByteArray(3)))
        r.ack(5)
        assertEquals(8L, r.append(ByteArray(3)))
    }

    @Test
    fun resumeGapAndFin() {
        val s = ResumeStream(1)
        s.onSend("hello world".toByteArray())
        s.onAck(6)
        assertThrows(ReplayGapException::class.java) { s.resume(ResumeProto.StreamState(1, 3, 0)) }
        s.finSent = true
        val plan = s.resume(ResumeProto.StreamState(1, 6, 0))
        assertEquals("world", String(plan.retransmit))
        assertTrue(plan.resendFin)
        assertFalse(s.resume(ResumeProto.StreamState(1, 11, 0, ResumeProto.STATE_FIN_RECEIVED)).resendFin)
    }

    /** Random cut points: data arrives complete, in order, without duplicates; credit converges. */
    @Test
    fun cutAndResumeKeepsStreamIntact() {
        for (seed in 1..30) {
            val rng = Random(seed)
            val src = rng.nextBytes(100_000 + rng.nextInt(50_000))
            val a = ResumeStream(7)
            val b = ResumeStream(7)
            val inFlightAB = ArrayDeque<ByteArray>()
            val inFlightBA = ArrayDeque<Long>() // credit frames
            var credit = 32_768L
            var sent = 0
            val got = ByteArrayOutputStream()
            var pending = 0L
            var steps = 0
            while (got.size() < src.size) {
                check(++steps < 200_000) { "seed $seed stalled at ${got.size()}" }
                while (sent < src.size && credit > 0 && rng.nextInt(4) != 0) {
                    val n = minOf(1 + rng.nextInt(3000), src.size - sent, credit.toInt())
                    val chunk = src.copyOfRange(sent, sent + n)
                    a.onSend(chunk)
                    credit -= n
                    sent += n
                    inFlightAB.addLast(chunk)
                }
                repeat(1 + rng.nextInt(3)) {
                    inFlightAB.removeFirstOrNull()?.let {
                        val total = b.onReceive(it.size)
                        got.write(it)
                        pending += it.size
                        if (pending >= 4096) {
                            b.onCreditIssued(pending)
                            inFlightBA.addLast(pending)
                            pending = 0
                        }
                        if (total % 3 == 0L) a.onAck(total)
                    }
                }
                repeat(1 + rng.nextInt(3)) {
                    inFlightBA.removeFirstOrNull()?.let {
                        a.onCreditReceived(it)
                        credit += it
                    }
                }
                if (rng.nextInt(40) == 0) {
                    inFlightAB.clear()
                    inFlightBA.clear()
                    val (states, _) = ResumeProto.decodeResume(ResumeProto.encodeResume(listOf(b.state())).payload)
                    val plan = a.resume(states.single())
                    credit += plan.creditAdd
                    if (plan.retransmit.isNotEmpty()) inFlightAB.addLast(plan.retransmit)
                }
            }
            assertArrayEquals("seed $seed", src, got.toByteArray())
        }
    }
}
