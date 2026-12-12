package dev.tetherx.app.service

import dev.tetherx.app.proto.ResumeProto
import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import java.io.BufferedInputStream
import java.io.BufferedOutputStream
import java.io.Closeable
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock
import kotlin.math.max

/**
 * Callback interface invoked by [SessionEngine] for inbound TX v1 frames and session lifecycle events.
 */
interface SessionListener {
    /**
     * Called when the peer sends HELLO. May return a [TxProto.HelloPayload] to send as HELLO_ACK;
     * if null is returned, [SessionEngine] replies with a default `"ok"` HELLO_ACK.
     */
    fun onHello(payload: TxProto.HelloPayload): TxProto.HelloPayload? = null
    fun onHelloAck(payload: TxProto.HelloPayload) {}
    fun onIpPacket(packet: ByteArray) {}
    fun onTcpOpen(streamId: Int, payload: TxProto.TcpOpenPayload) {}
    fun onTcpOpenAck(streamId: Int, payload: TxProto.TcpOpenAckPayload) {}
    fun onTcpData(streamId: Int, data: ByteArray) {}
    fun onTcpWindow(streamId: Int, creditDelta: Long) {}
    fun onTcpClose(streamId: Int, closeFlags: Byte) {}
    fun onUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload) {}
    fun onIcmpEcho(seqId: Int, payload: TxProto.IcmpPayload) {}
    fun onIcmpReply(seqId: Int, payload: TxProto.IcmpPayload) {}
    fun onControl(payload: TxProto.ControlPayload) {}
    fun onStats(payload: TxProto.StatsPayload) {}
    fun onRttUpdated(rttMs: Double) {}
    fun onTcpAck(streamId: Int, rxTotal: Long) {}
    fun onResume(entries: List<ResumeProto.StreamState>, final: Boolean) {}
    fun onClosed(error: Throwable?) {}
}

/** Point-in-time telemetry snapshot for a [SessionEngine]. */
data class SessionStats(
    val transportName: String,
    val connected: Boolean,
    val rxBytes: Long,
    val txBytes: Long,
    val rxFrames: Long,
    val txFrames: Long,
    val droppedPackets: Long,
    val rttMs: Double,
)

/**
 * Multiplexed TX v1 session engine over an arbitrary [InputStream]/[OutputStream] pair
 * (ADB `LocalSocket` or USB AOA `ParcelFileDescriptor` streams).
 */
class SessionEngine(
    val transportName: String,
    private val input: InputStream,
    private val output: OutputStream,
    private val listener: SessionListener,
    private val deviceId: String = "",
    private val deviceName: String = "Android",
    private val capabilities: List<String> = listOf("forward", "reverse", "lan", "ipv6"),
    private val initialMode: String = "forward",
    private val userAgent: String = "",
    private val sendInitialHello: Boolean = true,
    private val keepaliveIntervalMs: Long = DEFAULT_KEEPALIVE_INTERVAL_MS,
    private val deadTimeoutMs: Long = DEFAULT_DEAD_TIMEOUT_MS,
    private val clockNs: () -> Long = { System.nanoTime() },
    /** Session resume: token of the parked session to reclaim (sent only if non-empty). */
    private val resumeToken: String = "",
    private val resumeWindowMs: Int = 0,
) : Closeable {

    companion object {
        const val DEFAULT_KEEPALIVE_INTERVAL_MS = 2_000L
        const val DEFAULT_DEAD_TIMEOUT_MS = 6_000L
        /**
         * Wireless (TLS over Wi-Fi) session: ping often, but ride out long silences. A weak,
         * lossy link (heavy MAC retries) can stall for 10+ s and still recover; the laptop
         * daemon uses the same ~30 s dead window for Wi-Fi. USB/ADB/AOA keep the defaults.
         */
        const val WIFI_KEEPALIVE_INTERVAL_MS = 3_000L
        const val WIFI_DEAD_TIMEOUT_MS = 30_000L

        /** (keepalive interval, dead timeout) in ms for [transportName]. */
        fun timeoutsFor(transportName: String): Pair<Long, Long> =
            if (transportName == "wifi") {
                WIFI_KEEPALIVE_INTERVAL_MS to WIFI_DEAD_TIMEOUT_MS
            } else {
                DEFAULT_KEEPALIVE_INTERVAL_MS to DEFAULT_DEAD_TIMEOUT_MS
            }
        private const val CTRL_QUEUE_CAP = 256
        private const val DATA_QUEUE_CAP = 1024
        /**
         * TCP bytes one stream may queue toward the laptop. Past it the stream's socket
         * reader blocks (TCP backpressure on the cellular socket), leaving the shared queue
         * to other flows; 128 KiB is ~10 ms on USB and still fills a slow Wi-Fi link.
         */
        internal const val STREAM_QUEUE_CAP_BYTES = 128L * 1024
        /** Datagram frames one UDP flow may queue before its further datagrams drop. */
        private const val FLOW_QUEUE_CAP_FRAMES = DATA_QUEUE_CAP / 4
        private const val MAX_BATCH_BYTES = 64 * 1024
        private const val MAX_BATCH_COUNT = 32
        private const val MAX_PENDING_PINGS = 64
    }

    private val queueLock = ReentrantLock()
    private val notEmpty = queueLock.newCondition()
    private val notFull = queueLock.newCondition()
    private val ctrlQueue = ArrayDeque<TxFrame>()
    /** Data lane: per-flow queues served by deficit round-robin (see [FairFrameScheduler]). */
    private val dataQueue = FairFrameScheduler()

    private val started = AtomicBoolean(false)
    private val closed = AtomicBoolean(false)
    private val connected = AtomicBoolean(false)
    private val closeNotified = AtomicBoolean(false)

    private val startTimeNs = clockNs()
    private val lastActivityNs = AtomicLong(startTimeNs)
    private val rxBytes = AtomicLong(0L)
    private val txBytes = AtomicLong(0L)
    private val rxFrames = AtomicLong(0L)
    private val txFrames = AtomicLong(0L)
    private val droppedPackets = AtomicLong(0L)
    private val rttNs = AtomicLong(0L)

    private val pingLock = Any()
    private val pendingPings = LinkedHashMap<Long, Long>()

    @Volatile
    private var writerThread: Thread? = null

    @Volatile
    private var readerThread: Thread? = null

    @Volatile
    private var keepaliveThread: Thread? = null

    val isClosed: Boolean
        get() = closed.get()

    /** Starts reader, writer, and optional keepalive threads asynchronously and returns immediately. */
    fun start() {
        check(started.compareAndSet(false, true)) { "SessionEngine already started" }
        lastActivityNs.set(clockNs())
        enqueueInitialHelloIfEnabled()
        spawnWriterAndKeepalive()

        readerThread = Thread({
            runReadLoopAndTeardown()
        }, "tx-$transportName-reader").apply {
            isDaemon = true
            start()
        }
    }

    /** Runs the TX v1 session synchronously on the calling thread until closed or peer EOF/error. */
    fun run() {
        check(started.compareAndSet(false, true)) { "SessionEngine already started" }
        lastActivityNs.set(clockNs())
        enqueueInitialHelloIfEnabled()
        spawnWriterAndKeepalive()
        runReadLoopAndTeardown()
        writerThread?.join(2_000L)
        keepaliveThread?.join(2_000L)
    }

    private fun enqueueInitialHelloIfEnabled() {
        if (!sendInitialHello) return
        val hello = TxProto.encodeHello(
            TxProto.TYPE_HELLO,
            TxProto.HelloPayload(
                version = TxProto.VERSION.toInt(),
                deviceId = deviceId,
                deviceName = deviceName,
                capabilities = capabilities,
                mode = initialMode,
                userAgent = userAgent,
                resumeToken = resumeToken,
                resumeWindowMs = resumeWindowMs,
            ),
        )
        enqueueCtrlNonBlock(hello)
    }

    private fun spawnWriterAndKeepalive() {
        writerThread = Thread({
            writerLoop()
        }, "tx-$transportName-writer").apply {
            isDaemon = true
            start()
        }

        if (keepaliveIntervalMs > 0L || deadTimeoutMs > 0L) {
            keepaliveThread = Thread({
                keepaliveLoop()
            }, "tx-$transportName-keepalive").apply {
                isDaemon = true
                start()
            }
        }
    }

    private fun runReadLoopAndTeardown() {
        var terminalErr: Throwable? = null
        try {
            readLoop()
        } catch (t: Throwable) {
            terminalErr = t
        } finally {
            closeWithError(terminalErr)
        }
    }

    private fun readLoop() {
        val bin = BufferedInputStream(input, 256 * 1024)
        while (!closed.get()) {
            val frame = TxProto.decodeFrame(bin)
            lastActivityNs.set(clockNs())
            rxFrames.incrementAndGet()
            rxBytes.addAndGet((TxProto.HEADER_SIZE + frame.payload.size).toLong())
            dispatchFrame(frame)
        }
    }

    private fun dispatchFrame(frame: TxFrame) {
        when (frame.type) {
            TxProto.TYPE_HELLO -> {
                val hello = TxProto.decodeHello(frame.payload)
                val ack = listener.onHello(hello) ?: TxProto.HelloPayload(
                    version = TxProto.VERSION.toInt(),
                    deviceId = deviceId.ifEmpty { hello.deviceId },
                    deviceName = deviceName,
                    capabilities = capabilities,
                    mode = hello.mode.ifEmpty { initialMode },
                    ipv4 = hello.ipv4,
                    ipv6 = hello.ipv6,
                    mtu = hello.mtu,
                    dns = hello.dns,
                    status = "ok",
                    userAgent = userAgent,
                )
                enqueueCtrlNonBlock(TxProto.encodeHello(TxProto.TYPE_HELLO_ACK, ack))
            }

            TxProto.TYPE_HELLO_ACK -> {
                val ack = TxProto.decodeHello(frame.payload)
                if (ack.error.isEmpty() && ack.status != "error" && ack.status != "rejected") {
                    connected.set(true)
                }
                listener.onHelloAck(ack)
            }

            TxProto.TYPE_PING -> {
                val ts = TxProto.decodePing(frame.payload)
                enqueueCtrlNonBlock(TxProto.encodePing(TxProto.TYPE_PONG, ts))
            }

            TxProto.TYPE_PONG -> {
                val ts = TxProto.decodePing(frame.payload)
                val now = clockNs()
                val sentAt = synchronized(pingLock) { pendingPings.remove(ts) }
                if (sentAt != null) {
                    val sample = max(0L, now - sentAt)
                    rttNs.set(sample)
                    listener.onRttUpdated(sample / 1_000_000.0)
                }
            }

            TxProto.TYPE_IP_PACKET -> {
                if ((frame.flags and TxProto.FLAG_BATCH) != 0) {
                    for (pkt in TxProto.unpackBatch(frame.payload)) {
                        listener.onIpPacket(pkt)
                    }
                } else {
                    listener.onIpPacket(frame.payload)
                }
            }

            TxProto.TYPE_TCP_OPEN -> {
                queueLock.withLock { dataQueue.onStreamOpened(frame.streamId) }
                listener.onTcpOpen(frame.streamId, TxProto.decodeTcpOpen(frame))
            }

            TxProto.TYPE_TCP_OPEN_ACK -> {
                listener.onTcpOpenAck(frame.streamId, TxProto.decodeTcpOpenAck(frame.payload))
            }

            TxProto.TYPE_TCP_DATA -> {
                listener.onTcpData(frame.streamId, frame.payload)
            }

            TxProto.TYPE_TCP_WINDOW -> {
                listener.onTcpWindow(frame.streamId, TxProto.decodeTcpWindow(frame.payload))
            }

            TxProto.TYPE_TCP_CLOSE -> {
                listener.onTcpClose(frame.streamId, TxProto.decodeTcpClose(frame.payload))
            }

            TxProto.TYPE_UDP_DATAGRAM -> {
                listener.onUdpDatagram(frame.streamId, TxProto.decodeUdpDatagram(frame))
            }

            TxProto.TYPE_ICMP_ECHO -> {
                listener.onIcmpEcho(frame.streamId, TxProto.decodeIcmp(frame))
            }

            TxProto.TYPE_ICMP_REPLY -> {
                listener.onIcmpReply(frame.streamId, TxProto.decodeIcmp(frame))
            }

            TxProto.TYPE_CONTROL -> {
                listener.onControl(TxProto.decodeControl(frame.payload))
            }

            TxProto.TYPE_STATS -> {
                listener.onStats(TxProto.decodeStats(frame.payload))
            }

            ResumeProto.TYPE_TCP_ACK -> {
                listener.onTcpAck(frame.streamId, ResumeProto.decodeTcpAck(frame.payload))
            }

            ResumeProto.TYPE_RESUME -> {
                val (entries, final) = ResumeProto.decodeResume(frame.payload)
                listener.onResume(entries, final)
            }
        }
    }

    private fun writerLoop() {
        val bout = BufferedOutputStream(output, 256 * 1024)
        var bufferedApprox = 0
        try {
            while (true) {
                var frame = pollNextFrame()
                if (frame == null) {
                    if (bufferedApprox > 0) {
                        bout.flush()
                        bufferedApprox = 0
                    }
                    frame = dequeueNextFrame() ?: return
                }
                TxProto.encodeFrame(bout, frame)
                val wireLen = TxProto.HEADER_SIZE + frame.payload.size
                bufferedApprox += wireLen
                if (bufferedApprox >= 192 * 1024) {
                    bout.flush()
                    bufferedApprox = 0
                }
                txFrames.incrementAndGet()
                txBytes.addAndGet(wireLen.toLong())
            }
        } catch (t: Throwable) {
            closeWithError(t)
        }
    }

    private fun pollNextFrame(): TxFrame? {
        queueLock.withLock {
            if (closed.get()) return null
            return popNextFrameLocked()
        }
    }

    private fun dequeueNextFrame(): TxFrame? {
        queueLock.withLock {
            while (!closed.get() && ctrlQueue.isEmpty() && dataQueue.isEmpty()) {
                try {
                    notEmpty.await()
                } catch (_: InterruptedException) {
                    if (closed.get()) return null
                }
            }
            if (closed.get()) return null
            return popNextFrameLocked()
        }
    }

    private fun popNextFrameLocked(): TxFrame? {
        if (ctrlQueue.isNotEmpty()) {
            return ctrlQueue.removeFirst()
        }
        val wasFull = dataQueue.size >= DATA_QUEUE_CAP
        val first = dataQueue.poll() ?: return null
        val key = FairFrameScheduler.flowKey(first)
        var frame = first

        // Coalesce the flow's queued unbatched IP_PACKET frames into one FLAG_BATCH frame.
        if (first.type == TxProto.TYPE_IP_PACKET &&
            (first.flags and TxProto.FLAG_BATCH) == 0 &&
            first.payload.size <= MAX_BATCH_BYTES
        ) {
            val pkts = ArrayList<ByteArray>(8)
            pkts.add(first.payload)
            var total = 2 + first.payload.size
            while (pkts.size < MAX_BATCH_COUNT) {
                val next = dataQueue.pollFlowIf(key) { next ->
                    next.type == TxProto.TYPE_IP_PACKET &&
                        (next.flags and TxProto.FLAG_BATCH) == 0 &&
                        total + 2 + next.payload.size <= MAX_BATCH_BYTES
                } ?: break
                pkts.add(next.payload)
                total += 2 + next.payload.size
            }
            if (pkts.size > 1) frame = TxProto.encodeIpBatch(pkts)
        }
        // Wake blocked producers only when a cap they wait on was crossed.
        val streamLeft = dataQueue.queuedBytes(key)
        val streamCrossed = first.type == TxProto.TYPE_TCP_DATA && streamLeft < STREAM_QUEUE_CAP_BYTES &&
            streamLeft + TxProto.HEADER_SIZE + first.payload.size >= STREAM_QUEUE_CAP_BYTES
        if ((wasFull && dataQueue.size < DATA_QUEUE_CAP) || streamCrossed) {
            notFull.signalAll()
        }
        return frame
    }

    private fun keepaliveLoop() {
        val pingEveryMs = if (keepaliveIntervalMs > 0L) keepaliveIntervalMs else 1_000L
        val checkEveryMs = if (deadTimeoutMs > 0L) {
            (deadTimeoutMs / 3L).coerceIn(10L, 500L)
        } else {
            pingEveryMs
        }
        val sleepMs = minOf(pingEveryMs, checkEveryMs)
        var lastPingSentMs = 0L

        while (!closed.get()) {
            try {
                Thread.sleep(sleepMs)
            } catch (_: InterruptedException) {
                if (closed.get()) return
            }
            if (closed.get()) return

            val nowNs = clockNs()
            val elapsedMs = (nowNs - startTimeNs) / 1_000_000L
            if (keepaliveIntervalMs > 0L && (elapsedMs - lastPingSentMs) >= keepaliveIntervalMs) {
                lastPingSentMs = elapsedMs
                val ts = max(1L, nowNs - startTimeNs)
                synchronized(pingLock) {
                    pendingPings[ts] = nowNs
                    while (pendingPings.size > MAX_PENDING_PINGS) {
                        val oldestKey = pendingPings.keys.firstOrNull() ?: break
                        pendingPings.remove(oldestKey)
                    }
                }
                enqueueCtrlNonBlock(TxProto.encodePing(TxProto.TYPE_PING, ts))
            }

            if (deadTimeoutMs > 0L && (nowNs - lastActivityNs.get()) >= deadTimeoutMs * 1_000_000L) {
                closeWithError(IllegalStateException("TX session dead link timeout after ${deadTimeoutMs}ms"))
                return
            }
        }
    }

    /**
     * Enqueues a [TxFrame] onto the control or data queue.
     * Control frames and [blockIfFull]=false drop and increment [droppedPackets] if full;
     * [blockIfFull]=true blocks until space is available or the session closes.
     */
    fun sendFrame(frame: TxFrame, highPriority: Boolean = false, blockIfFull: Boolean = false): Boolean {
        return if (highPriority) {
            enqueueCtrlNonBlock(frame)
        } else if (blockIfFull) {
            enqueueDataBlocking(frame)
        } else {
            enqueueDataNonBlock(frame)
        }
    }

    fun sendIpPacket(packet: ByteArray): Boolean =
        enqueueDataNonBlock(TxProto.encodeIpPacket(packet))

    fun sendTcpOpenAck(
        streamId: Int,
        statusCode: Long,
        initialWindow: Long = TxProto.INITIAL_WINDOW.toLong(),
    ): Boolean = enqueueCtrlNonBlock(
        TxProto.encodeTcpOpenAck(
            streamId,
            TxProto.TcpOpenAckPayload(statusCode = statusCode, initialWindow = initialWindow),
        ),
    )

    fun sendTcpData(streamId: Int, data: ByteArray): Boolean =
        enqueueDataBlocking(TxFrame(type = TxProto.TYPE_TCP_DATA, streamId = streamId, payload = data))

    fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean =
        enqueueCtrlNonBlock(TxProto.encodeTcpWindow(streamId, creditDelta))

    /**
     * FIN queues behind the stream's data (the daemon treats FIN as EOF, so it must not
     * overtake it); RST drops the stream's queued data and goes out on the control lane.
     */
    fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean {
        val frame = TxProto.encodeTcpClose(streamId, closeFlags)
        if ((closeFlags.toInt() and TxProto.TCP_CLOSE_RST.toInt()) != 0) {
            queueLock.withLock {
                if (dataQueue.purge(FairFrameScheduler.tcpKey(streamId)) > 0) notFull.signalAll()
            }
            return enqueueCtrlNonBlock(frame)
        }
        queueLock.withLock {
            if (closed.get()) return false
            // Never dropped for a full queue: a lost FIN would hang the stream.
            dataQueue.add(frame)
            notEmpty.signal()
            return true
        }
    }

    fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean =
        enqueueDataNonBlock(TxProto.encodeUdpDatagram(flowId, payload))

    fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean =
        enqueueDataNonBlock(TxProto.encodeIcmp(TxProto.TYPE_ICMP_REPLY, seqId, payload))

    fun sendControl(payload: TxProto.ControlPayload): Boolean =
        enqueueCtrlNonBlock(TxProto.encodeControl(payload))

    fun sendStats(payload: TxProto.StatsPayload): Boolean =
        enqueueCtrlNonBlock(TxProto.encodeStats(payload))

    fun stats(): SessionStats = SessionStats(
        transportName = transportName,
        connected = connected.get() && !closed.get(),
        rxBytes = rxBytes.get(),
        txBytes = txBytes.get(),
        rxFrames = rxFrames.get(),
        txFrames = txFrames.get(),
        droppedPackets = droppedPackets.get(),
        rttMs = rttNs.get() / 1_000_000.0,
    )

    private fun enqueueCtrlNonBlock(frame: TxFrame): Boolean {
        queueLock.withLock {
            if (closed.get()) return false
            if (ctrlQueue.size >= CTRL_QUEUE_CAP) {
                droppedPackets.incrementAndGet()
                return false
            }
            ctrlQueue.addLast(frame)
            notEmpty.signal()
            return true
        }
    }

    private fun enqueueDataNonBlock(frame: TxFrame): Boolean {
        queueLock.withLock {
            if (closed.get()) return false
            if (dataQueue.size >= DATA_QUEUE_CAP ||
                dataQueue.queuedFrames(FairFrameScheduler.flowKey(frame)) >= FLOW_QUEUE_CAP_FRAMES
            ) {
                droppedPackets.incrementAndGet()
                return false
            }
            dataQueue.add(frame)
            notEmpty.signal()
            return true
        }
    }

    private fun enqueueDataBlocking(frame: TxFrame): Boolean {
        val key = FairFrameScheduler.flowKey(frame)
        queueLock.withLock {
            while (!closed.get() &&
                (dataQueue.size >= DATA_QUEUE_CAP || dataQueue.queuedBytes(key) >= STREAM_QUEUE_CAP_BYTES)
            ) {
                try {
                    notFull.await()
                } catch (_: InterruptedException) {
                    if (closed.get()) return false
                    Thread.currentThread().interrupt()
                    return false
                }
            }
            if (closed.get()) return false
            dataQueue.add(frame)
            notEmpty.signal()
            return true
        }
    }

    /** Closes the session cleanly, unblocking all queues and transport streams. */
    override fun close() {
        closeWithError(null)
    }

    private fun closeWithError(error: Throwable?) {
        val firstClose = closed.compareAndSet(false, true)
        if (!firstClose) return

        connected.set(false)
        queueLock.withLock {
            ctrlQueue.clear()
            dataQueue.clear()
            notEmpty.signalAll()
            notFull.signalAll()
        }

        runCatching { input.close() }
        runCatching { output.close() }

        val current = Thread.currentThread()
        keepaliveThread?.takeIf { it !== current }?.interrupt()
        writerThread?.takeIf { it !== current }?.interrupt()
        readerThread?.takeIf { it !== current }?.interrupt()

        if (closeNotified.compareAndSet(false, true)) {
            listener.onClosed(error)
        }
    }
}
