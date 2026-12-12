package dev.tetherx.app.service

import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto

/**
 * Data-lane scheduler for frames the phone sends to the laptop: one FIFO per flow (TCP
 * stream, UDP flow, ICMP, IP packets), served by deficit round-robin instead of one shared
 * FIFO, so a bulk download cannot put seconds of queue in front of every other flow.
 *
 * Two DRR rings: a flow sits in the priority ring until it has sent [priorityBytes]
 * (new and small flows: DNS, handshakes, HTTP requests, interactive traffic), then moves to
 * the bulk ring. Priority is strict over bulk; the [priorityBytes] budget bounds what a
 * flow can take that way. Frames of one flow keep their order (one queue per flow); TCP
 * FIN rides the stream's queue, behind its data.
 *
 * Not thread-safe: [SessionEngine] guards it with its queue lock.
 */
class FairFrameScheduler(
    private val quantumBytes: Int = DEFAULT_QUANTUM_BYTES,
    private val priorityBytes: Long = DEFAULT_PRIORITY_BYTES,
) {
    companion object {
        /** DRR quantum: two 8 KiB TCP chunks per bulk flow per round. */
        const val DEFAULT_QUANTUM_BYTES = 16 * 1024
        /** First bytes of every flow go out in the priority lane. */
        const val DEFAULT_PRIORITY_BYTES = 64L * 1024
        private const val MAX_REMEMBERED_FLOWS = 4096

        private const val CLASS_TCP = 1L
        private const val CLASS_UDP = 2L
        private const val CLASS_ICMP = 3L
        private const val CLASS_OTHER = 4L

        /** Flow a data-lane frame belongs to. */
        fun flowKey(frame: TxFrame): Long = when (frame.type) {
            TxProto.TYPE_TCP_DATA, TxProto.TYPE_TCP_CLOSE -> (CLASS_TCP shl 32) or (frame.streamId.toLong() and 0xFFFF_FFFFL)
            TxProto.TYPE_UDP_DATAGRAM -> (CLASS_UDP shl 32) or (frame.streamId.toLong() and 0xFFFF_FFFFL)
            TxProto.TYPE_ICMP_REPLY, TxProto.TYPE_ICMP_ECHO -> CLASS_ICMP shl 32
            else -> CLASS_OTHER shl 32
        }

        fun tcpKey(streamId: Int): Long = (CLASS_TCP shl 32) or (streamId.toLong() and 0xFFFF_FFFFL)

        private fun cost(frame: TxFrame): Int = TxProto.HEADER_SIZE + frame.payload.size
    }

    private class Flow(val key: Long) {
        val queue = ArrayDeque<TxFrame>()
        var bytes: Long = 0L
        var deficit: Long = 0L
        var turnStarted = false
        /** Ring the flow is in (null = idle). */
        var ring: ArrayDeque<Flow>? = null
    }

    private val flows = HashMap<Long, Flow>()
    /** Bytes each flow has sent; outlives idle gaps so a bulk flow does not regain priority. */
    private val served = HashMap<Long, Long>()
    private val prioRing = ArrayDeque<Flow>()
    private val bulkRing = ArrayDeque<Flow>()

    var size: Int = 0
        private set
    var queuedBytes: Long = 0L
        private set

    fun isEmpty(): Boolean = size == 0

    fun queuedBytes(key: Long): Long = flows[key]?.bytes ?: 0L

    fun queuedFrames(key: Long): Int = flows[key]?.queue?.size ?: 0

    fun add(frame: TxFrame) {
        val key = flowKey(frame)
        val flow = flows.getOrPut(key) { Flow(key) }
        flow.queue.addLast(frame)
        val c = cost(frame).toLong()
        flow.bytes += c
        size++
        queuedBytes += c
        if (flow.ring == null) {
            val ring = if ((served[key] ?: 0L) < priorityBytes) prioRing else bulkRing
            flow.ring = ring
            flow.deficit = 0L
            flow.turnStarted = false
            ring.addLast(flow)
        }
    }

    /** Next frame by priority, then DRR; null when empty. */
    fun poll(): TxFrame? {
        while (true) {
            val ring = when {
                prioRing.isNotEmpty() -> prioRing
                bulkRing.isNotEmpty() -> bulkRing
                else -> return null
            }
            val flow = ring.first()
            if (!flow.turnStarted) {
                flow.deficit += quantumBytes
                flow.turnStarted = true
            }
            val head = flow.queue.first()
            val c = cost(head).toLong()
            if (c > flow.deficit) {
                // Turn over: keep the deficit, go to the back of the ring.
                flow.turnStarted = false
                ring.removeFirst()
                ring.addLast(flow)
                continue
            }
            flow.deficit -= c
            removeHead(flow)
            if (flow.queue.isEmpty()) {
                ring.removeFirst()
                flow.ring = null
                flow.deficit = 0L
                flow.turnStarted = false
                flows.remove(flow.key)
                // UDP flow ids get reused and have no close frame: history lasts while
                // the flow stays backlogged (a congested QUIC download still demotes).
                if ((flow.key ushr 32) == CLASS_UDP) served.remove(flow.key)
            } else if (ring === prioRing && (served[flow.key] ?: 0L) >= priorityBytes) {
                ring.removeFirst()
                flow.turnStarted = false
                flow.deficit = 0L
                flow.ring = bulkRing
                bulkRing.addLast(flow)
            }
            return head
        }
    }

    /**
     * Takes the next frame of [key]'s flow if [accept] allows it, bypassing the ring order
     * (used to coalesce IP packets into one batch frame); its cost still counts.
     */
    fun pollFlowIf(key: Long, accept: (TxFrame) -> Boolean): TxFrame? {
        val flow = flows[key] ?: return null
        val head = flow.queue.firstOrNull() ?: return null
        if (!accept(head)) return null
        flow.deficit -= cost(head)
        removeHead(flow)
        if (flow.queue.isEmpty()) detach(flow)
        return head
    }

    /** A new stream reuses [streamId]: it starts with a fresh priority budget. */
    fun onStreamOpened(streamId: Int) {
        val key = tcpKey(streamId)
        if (flows[key] == null) served.remove(key)
    }

    /** Drops [key]'s queued frames (stream reset: the peer discards them anyway). */
    fun purge(key: Long): Int {
        val flow = flows[key] ?: run {
            served.remove(key)
            return 0
        }
        val n = flow.queue.size
        size -= n
        queuedBytes -= flow.bytes
        flow.queue.clear()
        flow.bytes = 0L
        detach(flow)
        served.remove(key)
        return n
    }

    fun clear() {
        flows.clear()
        served.clear()
        prioRing.clear()
        bulkRing.clear()
        size = 0
        queuedBytes = 0L
    }

    private fun removeHead(flow: Flow) {
        val head = flow.queue.removeFirst()
        val c = cost(head).toLong()
        flow.bytes -= c
        size--
        queuedBytes -= c
        if (head.type == TxProto.TYPE_TCP_CLOSE) {
            served.remove(flow.key)
        } else if ((flow.key ushr 32) != CLASS_ICMP) {
            // ICMP never leaves the priority lane: echo replies are latency probes.
            served[flow.key] = (served[flow.key] ?: 0L) + c
            if (served.size > MAX_REMEMBERED_FLOWS) forgetIdleFlows()
        }
    }

    private fun detach(flow: Flow) {
        flow.ring?.remove(flow)
        flow.ring = null
        flow.deficit = 0L
        flow.turnStarted = false
        flows.remove(flow.key)
    }

    private fun forgetIdleFlows() {
        served.keys.retainAll(flows.keys)
    }
}
