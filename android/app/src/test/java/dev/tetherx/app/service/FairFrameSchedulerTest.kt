package dev.tetherx.app.service

import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import java.net.InetAddress
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class FairFrameSchedulerTest {
    private fun data(stream: Int, seq: Int, size: Int = 8 * 1024): TxFrame {
        val p = ByteArray(size)
        p[0] = seq.toByte()
        p[1] = (seq ushr 8).toByte()
        return TxFrame(type = TxProto.TYPE_TCP_DATA, streamId = stream, payload = p)
    }

    private fun seqOf(f: TxFrame): Int = (f.payload[0].toInt() and 0xFF) or ((f.payload[1].toInt() and 0xFF) shl 8)

    private fun drain(s: FairFrameScheduler): List<TxFrame> = generateSequence { s.poll() }.toList()

    @Test
    fun smallFlowIsNotStuckBehindBulkChunks() {
        val s = FairFrameScheduler()
        // Two bulk streams past their priority budget, 500 x 8 KiB queued each (~8 MiB).
        for (stream in listOf(1, 2)) {
            repeat(10) { s.add(data(stream, it)) }
        }
        repeat(20) { s.poll() }
        for (stream in listOf(1, 2)) {
            repeat(500) { s.add(data(stream, 10 + it)) }
        }
        repeat(3) { s.poll() }
        s.add(data(7, 0, size = 300)) // e.g. a TLS ClientHello reply on a new stream
        val next = s.poll()!!
        assertEquals("new flow goes next, not after ~1000 bulk frames", 7, next.streamId)
    }

    @Test
    fun newFlowStillWaitsBehindNothingWhenManyBulkStreamsQueued() {
        val s = FairFrameScheduler()
        for (stream in 1..20) {
            repeat(10) { s.add(data(stream, it)) }
        }
        repeat(200) { s.poll() } // every bulk stream now past 64 KiB
        for (stream in 1..20) repeat(50) { s.add(data(stream, it)) }
        val udp = TxProto.encodeUdpDatagram(
            9,
            TxProto.UdpDatagramPayload(srcPort = 53, dstIp = InetAddress.getByAddress(byteArrayOf(10, 0, 0, 1)), dstPort = 5353, data = ByteArray(100)),
        )
        s.add(udp)
        assertEquals(TxProto.TYPE_UDP_DATAGRAM, s.poll()!!.type)
    }

    @Test
    fun preservesPerStreamOrderAndPutsFinBehindData() {
        val s = FairFrameScheduler()
        val streams = 1..5
        for (i in 0 until 40) {
            for (st in streams) s.add(data(st, i, size = 1000 + 997 * ((st * i) % 13)))
        }
        for (st in streams) s.add(TxProto.encodeTcpClose(st, TxProto.TCP_CLOSE_FIN))
        val out = drain(s)
        assertEquals(5 * 41, out.size)
        for (st in streams) {
            val mine = out.filter { it.streamId == st }
            assertEquals((0 until 40).toList(), mine.dropLast(1).map(::seqOf))
            assertEquals(TxProto.TYPE_TCP_CLOSE, mine.last().type)
        }
        assertTrue(s.isEmpty())
        assertEquals(0L, s.queuedBytes)
    }

    @Test
    fun bulkStreamsShareByteFairly() {
        val s = FairFrameScheduler()
        // Stream 1 sends 32 KiB frames, stream 2 sends 4 KiB frames; both backlogged.
        repeat(200) { s.add(data(1, it, size = 32 * 1024)) }
        repeat(1600) { s.add(data(2, it, size = 4 * 1024)) }
        var b1 = 0L
        var b2 = 0L
        repeat(800) {
            val f = s.poll()!!
            if (f.streamId == 1) b1 += f.payload.size else b2 += f.payload.size
        }
        val ratio = b1.toDouble() / b2
        assertTrue("byte share 1:$ratio", ratio in 0.8..1.25)
    }

    @Test
    fun demotesAfterPriorityBudgetAndPurgeDropsQueuedData() {
        val s = FairFrameScheduler(priorityBytes = 16 * 1024)
        repeat(10) { s.add(data(1, it)) }
        // Stream 1 burns its budget; a new stream 2 then preempts its remaining frames.
        s.poll(); s.poll()
        s.add(data(2, 0))
        assertEquals(2, s.poll()!!.streamId)
        assertEquals(1, s.poll()!!.streamId)
        assertEquals(7, s.purge(FairFrameScheduler.tcpKey(1)))
        assertNull(s.poll())
        assertEquals(0, s.size)
    }

    @Test
    fun pollFlowIfTakesOnlyThatFlowsHead() {
        val s = FairFrameScheduler()
        val ip1 = TxProto.encodeIpPacket(ByteArray(60))
        val ip2 = TxProto.encodeIpPacket(ByteArray(70))
        s.add(ip1)
        s.add(data(3, 0))
        s.add(ip2)
        val first = s.poll()!!
        val key = FairFrameScheduler.flowKey(first)
        val next = s.pollFlowIf(key) { it.type == first.type }
        if (first.type == TxProto.TYPE_IP_PACKET) assertEquals(70, next!!.payload.size)
        assertEquals(1, s.size)
    }

    @Test
    fun reusedStreamIdGetsFreshPriorityBudget() {
        val s = FairFrameScheduler(priorityBytes = 16 * 1024)
        repeat(3) { s.add(data(1, it)) }
        drain(s) // stream 1 is now bulk-classed
        s.add(data(1, 0))
        s.add(data(2, 0))
        assertEquals("history kept: new stream 2 first", 2, s.poll()!!.streamId)
        drain(s)
        s.onStreamOpened(1)
        repeat(3) { s.add(data(3, it)) }
        drain(s)
        s.add(data(3, 9))
        s.add(data(1, 0))
        assertEquals("reopened stream 1 is priority again", 1, s.poll()!!.streamId)
    }
}
