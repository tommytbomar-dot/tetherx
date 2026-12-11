package dev.tetherx.app.net

import android.net.Network
import android.system.Os
import android.system.OsConstants
import android.system.StructPollfd
import dev.tetherx.app.proto.TxFrame
import dev.tetherx.app.proto.TxProto
import dev.tetherx.app.service.SessionEngine
import java.io.FileDescriptor
import java.net.ConnectException
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import java.net.SocketTimeoutException
import java.nio.ByteBuffer
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.ThreadFactory
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock

interface OutboundNetwork {
    fun bindSocket(socket: Socket)
    fun bindSocket(socket: DatagramSocket)
    fun bindFileDescriptor(fd: FileDescriptor) {}
    fun resolveAllByName(host: String): Array<InetAddress> = InetAddress.getAllByName(host)
}

class AndroidOutboundNetwork(
    val network: Network,
) : OutboundNetwork {
    override fun bindSocket(socket: Socket) = network.bindSocket(socket)
    override fun bindSocket(socket: DatagramSocket) = network.bindSocket(socket)
    override fun bindFileDescriptor(fd: FileDescriptor) = network.bindSocket(fd)
    override fun resolveAllByName(host: String): Array<InetAddress> = network.getAllByName(host)
}

interface FrameSink {
    fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean
    fun sendTcpData(streamId: Int, data: ByteArray): Boolean
    fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean
    fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean
    fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean
    fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean
}

class LambdaFrameSink(
    private val sendFrame: (TxFrame) -> Unit,
) : FrameSink {
    override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean {
        sendFrame(
            TxProto.encodeTcpOpenAck(
                streamId,
                TxProto.TcpOpenAckPayload(statusCode = statusCode, initialWindow = initialWindow),
            ),
        )
        return true
    }

    override fun sendTcpData(streamId: Int, data: ByteArray): Boolean {
        sendFrame(TxFrame(type = TxProto.TYPE_TCP_DATA, streamId = streamId, payload = data))
        return true
    }

    override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean {
        sendFrame(TxProto.encodeTcpWindow(streamId, creditDelta))
        return true
    }

    override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean {
        sendFrame(TxProto.encodeTcpClose(streamId, closeFlags))
        return true
    }

    override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean {
        sendFrame(TxProto.encodeUdpDatagram(flowId, payload))
        return true
    }

    override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean {
        sendFrame(TxProto.encodeIcmp(TxProto.TYPE_ICMP_REPLY, seqId, payload))
        return true
    }
}

class SessionEngineFrameSink(
    private val session: SessionEngine,
) : FrameSink {
    override fun sendTcpOpenAck(streamId: Int, statusCode: Long, initialWindow: Long): Boolean =
        session.sendTcpOpenAck(streamId, statusCode, initialWindow)

    override fun sendTcpData(streamId: Int, data: ByteArray): Boolean =
        session.sendTcpData(streamId, data)

    override fun sendTcpWindow(streamId: Int, creditDelta: Long): Boolean =
        session.sendTcpWindow(streamId, creditDelta)

    override fun sendTcpClose(streamId: Int, closeFlags: Byte): Boolean =
        session.sendTcpClose(streamId, closeFlags)

    override fun sendUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload): Boolean =
        session.sendUdpDatagram(flowId, payload)

    override fun sendIcmpReply(seqId: Int, payload: TxProto.IcmpPayload): Boolean =
        session.sendIcmpReply(seqId, payload)
}

/**
 * Forward-tethering outbound proxy engine.
 *
 * Binds every outbound TCP [Socket], UDP [DatagramSocket], and ICMP socket to the
 * underlying physical non-VPN [Network] before connecting, eliminating VPN routing loops.
 */
class ForwardProxyEngine(
    private val outboundNetworkProvider: () -> OutboundNetwork?,
    private val frameSink: FrameSink,
    private val socketFactory: () -> Socket = { Socket() },
    private val datagramSocketFactory: () -> DatagramSocket = { DatagramSocket() },
    private val icmpProbe: (OutboundNetwork, TxProto.IcmpPayload) -> ByteArray? = ::defaultIcmpProbe,
    private val clockMs: () -> Long = { System.currentTimeMillis() },
    private val udpIdleTimeoutMs: Long = DEFAULT_UDP_IDLE_TIMEOUT_MS,
    private val windowRetryDelayMs: Long = DEFAULT_WINDOW_RETRY_DELAY_MS,
) {
    constructor(
        networkProvider: () -> Network?,
        sendFrame: (TxFrame) -> Unit,
    ) : this(
        outboundNetworkProvider = { networkProvider()?.let(::AndroidOutboundNetwork) },
        frameSink = LambdaFrameSink(sendFrame),
    )

    companion object {
        const val STATUS_OK = 0L
        const val STATUS_INVALID = 22L // EINVAL
        const val STATUS_ADDR_IN_USE = 98L // EADDRINUSE
        const val STATUS_NO_NETWORK = 101L // ENETUNREACH
        const val STATUS_TIMED_OUT = 110L // ETIMEDOUT
        const val STATUS_CONN_REFUSED = 111L // ECONNREFUSED
        const val STATUS_ERROR = 1L

        const val DEFAULT_UDP_IDLE_TIMEOUT_MS = 60_000L
        const val DNS_UDP_IDLE_TIMEOUT_MS = 5_000L
        const val DEFAULT_WINDOW_RETRY_DELAY_MS = 20L
        private const val CONNECT_TIMEOUT_MS = 10_000
        private const val ICMP_TIMEOUT_MS = 2_000
        private const val UDP_SOCKET_READ_TIMEOUT_MS = 2_000
        // Kept under ART's large-object threshold (12 KB). Larger arrays are mmap'd and
        // unmapped one by one, and at download speed that churn starved the UI thread
        // (ANR "WaitingForGcToComplete"). Both the read buffer and each frame copy stay small.
        private const val MAX_TCP_CHUNK = 8 * 1024
        private const val WINDOW_ACK_THRESHOLD = 256 * 1024L
        private const val MAX_OUTBOUND_QUEUE_BYTES = 2L * TxProto.DEFAULT_STREAM_WINDOW

        // Credit the phone grants the computer per stream (computer -> internet direction).
        // 2 MiB x dozens of streams reopening after a reconnect spiked the heap to ~200 MB
        // and froze the UI. 512 KiB still allows ~80 Mbps per stream at 50 ms RTT.
        internal const val PHONE_RECEIVE_WINDOW = 512L * 1024
        private const val TCP_SOCKET_RCVBUF = 512 * 1024
        private const val UDP_SOCKET_BUF_BYTES = 1024 * 1024
        private const val MAX_UDP_PACKET = 65_507

        // One receive buffer per pool thread instead of a new 64 KB large object per flow.
        private val udpReceiveBuffer = ThreadLocal.withInitial { ByteArray(MAX_UDP_PACKET) }
        private const val ICMP4_ECHO_REQUEST = 8
        private const val ICMP4_ECHO_REPLY = 0
        private const val ICMP6_ECHO_REQUEST = 128
        private const val ICMP6_ECHO_REPLY = 129

        /** Two threads per TCP stream (reader + writer): 1024 threads = 512 concurrent streams. */
        const val MAX_TCP_THREADS = 1024
        /** One reader thread per UDP flow. */
        const val MAX_UDP_THREADS = 384
        private const val RELAY_THREAD_STACK_BYTES = 256L * 1024L

        private fun boundedPool(max: Int, prefix: String): ExecutorService =
            ThreadPoolExecutor(
                0,
                max,
                30L,
                TimeUnit.SECONDS,
                java.util.concurrent.SynchronousQueue(),
                daemonFactory(prefix),
                ThreadPoolExecutor.AbortPolicy(),
            )

        private fun daemonFactory(prefix: String): ThreadFactory {
            val counter = AtomicInteger(1)
            return ThreadFactory { runnable ->
                // Small stacks: relay loops keep their buffers on the heap (ThreadLocal).
                Thread(null, runnable, "$prefix-${counter.getAndIncrement()}", RELAY_THREAD_STACK_BYTES).apply {
                    isDaemon = true
                }
            }
        }

        fun defaultIcmpProbe(network: OutboundNetwork, payload: TxProto.IcmpPayload): ByteArray? {
            val isV4 = payload.dstIp is Inet4Address
            try {
                val family = if (isV4) OsConstants.AF_INET else OsConstants.AF_INET6
                val proto = if (isV4) OsConstants.IPPROTO_ICMP else OsConstants.IPPROTO_ICMPV6
                val fd = Os.socket(family, OsConstants.SOCK_DGRAM, proto)
                try {
                    network.bindFileDescriptor(fd)
                    // IANA ICMP types; OsConstants.ICMP_* only exist from API 29 (minSdk is 26).
                    val reqType = if (isV4) ICMP4_ECHO_REQUEST else ICMP6_ECHO_REQUEST
                    val expectedReplyType = if (isV4) ICMP4_ECHO_REPLY else ICMP6_ECHO_REPLY
                    val pkt = ByteArray(8 + payload.data.size)
                    pkt[0] = reqType.toByte()
                    pkt[1] = 0
                    // Checksum bytes [2..3] left 0 for kernel SOCK_DGRAM ICMP socket.
                    pkt[4] = ((payload.identifier ushr 8) and 0xFF).toByte()
                    pkt[5] = (payload.identifier and 0xFF).toByte()
                    pkt[6] = ((payload.sequence ushr 8) and 0xFF).toByte()
                    pkt[7] = (payload.sequence and 0xFF).toByte()
                    if (payload.data.isNotEmpty()) {
                        payload.data.copyInto(pkt, destinationOffset = 8)
                    }
                    Os.sendto(fd, pkt, 0, pkt.size, 0, payload.dstIp, 0)

                    val deadlineNs = System.nanoTime() + ICMP_TIMEOUT_MS * 1_000_000L
                    val rxBuf = ByteBuffer.allocate(maxOf(2048, 8 + payload.data.size + 64))
                    val pollFds = arrayOf(
                        StructPollfd().apply {
                            this.fd = fd
                            this.events = OsConstants.POLLIN.toShort()
                        },
                    )
                    while (true) {
                        val remainingMs = ((deadlineNs - System.nanoTime()) / 1_000_000L).toInt()
                        if (remainingMs <= 0) return null
                        pollFds[0].revents = 0
                        val ready = Os.poll(pollFds, remainingMs)
                        if (ready <= 0) return null
                        rxBuf.clear()
                        val n = Os.recvfrom(fd, rxBuf, 0, null)
                        if (n < 8) continue
                        rxBuf.flip()
                        val reply = ByteArray(n)
                        rxBuf.get(reply)
                        val rType = reply[0].toInt() and 0xFF
                        val rSeq = ((reply[6].toInt() and 0xFF) shl 8) or (reply[7].toInt() and 0xFF)
                        if (rType == expectedReplyType && rSeq == (payload.sequence and 0xFFFF)) {
                            return reply.copyOfRange(8, n)
                        }
                    }
                } finally {
                    runCatching { Os.close(fd) }
                }
            } catch (_: Throwable) {
                // Fall back to reachability check if unprivileged ICMP sockets are unavailable.
                return if (runCatching { payload.dstIp.isReachable(ICMP_TIMEOUT_MS) }.getOrDefault(false)) {
                    payload.data
                } else {
                    null
                }
            }
        }
    }

    private sealed class OutboundItem {
        class Data(val bytes: ByteArray) : OutboundItem()
        data object Fin : OutboundItem()
    }

    private class CreditWindow(initial: Long) {
        private val lock = ReentrantLock()
        private val cond = lock.newCondition()
        private var avail: Long = initial.coerceAtLeast(0L)
        private var closed: Boolean = false

        fun acquireUpTo(maxDesired: Int): Int {
            if (maxDesired <= 0) return 0
            lock.withLock {
                while (!closed && avail <= 0L) {
                    try {
                        cond.await()
                    } catch (_: InterruptedException) {
                        if (closed) return -1
                    }
                }
                if (closed) return -1
                val grant = minOf(maxDesired.toLong(), avail).toInt()
                avail -= grant.toLong()
                return grant
            }
        }

        fun add(delta: Long) {
            if (delta <= 0L) return
            lock.withLock {
                if (closed) return
                avail = (avail + delta).coerceAtMost(0xFFFF_FFFFL)
                cond.signalAll()
            }
        }

        fun close() {
            lock.withLock {
                if (!closed) {
                    closed = true
                    cond.signalAll()
                }
            }
        }
    }

    private class TcpStream(
        val streamId: Int,
        val sendWindow: CreditWindow,
    ) {
        val socketRef = AtomicReference<Socket?>(null)
        val closed = AtomicBoolean(false)
        val remoteReadDone = AtomicBoolean(false)
        val peerWriteDone = AtomicBoolean(false)
        val finSentToPeer = AtomicBoolean(false)
        val rstSentToPeer = AtomicBoolean(false)

        val writeLock = ReentrantLock()
        val writeCond = writeLock.newCondition()
        val outboundQueue = ArrayDeque<OutboundItem>()
        var queuedBytes: Long = 0L

        val windowAckLock = Any()
        var unackedWindowBytes: Long = 0L
        var retryScheduled: Boolean = false

        fun attachSocket(socket: Socket): Boolean {
            if (closed.get()) return false
            if (!socketRef.compareAndSet(null, socket)) return false
            if (closed.get()) {
                socketRef.set(null)
                return false
            }
            return true
        }

        fun markClosed(): Boolean = closed.compareAndSet(false, true)

        fun enqueue(item: OutboundItem): Boolean {
            writeLock.withLock {
                if (closed.get()) return true
                if (item is OutboundItem.Data) {
                    if (queuedBytes + item.bytes.size > MAX_OUTBOUND_QUEUE_BYTES) {
                        return false
                    }
                    queuedBytes += item.bytes.size
                }
                outboundQueue.addLast(item)
                writeCond.signal()
                return true
            }
        }

        fun isOutboundEmpty(): Boolean = writeLock.withLock { outboundQueue.isEmpty() }

        fun wakeWriter() {
            writeLock.withLock {
                outboundQueue.clear()
                queuedBytes = 0L
                writeCond.signalAll()
            }
        }
    }

    private class UdpFlow(
        val flowId: Int,
        val srcPort: Int,
        val dstIp: InetAddress,
        val dstPort: Int,
        val socket: DatagramSocket,
        val lastActivityMs: AtomicLong,
    ) {
        val closed = AtomicBoolean(false)
        val ioLock = Any()

        fun close() {
            if (closed.compareAndSet(false, true)) {
                runCatching { socket.close() }
            }
        }
    }

    private val closed = AtomicBoolean(false)
    private val tcpStreams = ConcurrentHashMap<Int, TcpStream>()
    private val udpFlows = ConcurrentHashMap<Int, UdpFlow>()

    // Bounded: unbounded cached pools grew to ~6,400 threads during reconnect bursts; every
    // GC then had to suspend them all and the UI froze (ANR). When full, new streams/flows are
    // refused (RejectedExecutionException -> existing onFailure paths reply error / close).
    private val tcpExecutor: ExecutorService = boundedPool(MAX_TCP_THREADS, "tx-fwd-tcp")
    private val udpExecutor: ExecutorService = boundedPool(MAX_UDP_THREADS, "tx-fwd-udp")
    private val udpSendExecutor: ExecutorService = Executors.newSingleThreadExecutor(daemonFactory("tx-fwd-udp-tx"))
    private val icmpExecutor: ExecutorService = ThreadPoolExecutor(
        2,
        16,
        30L,
        TimeUnit.SECONDS,
        LinkedBlockingQueue(64),
        daemonFactory("tx-fwd-icmp"),
        ThreadPoolExecutor.DiscardPolicy(),
    )
    private val scheduler: ScheduledExecutorService =
        Executors.newSingleThreadScheduledExecutor(daemonFactory("tx-fwd-sched"))

    init {
        if (udpIdleTimeoutMs > 0L) {
            val sweepPeriod = (udpIdleTimeoutMs / 6L).coerceIn(1_000L, 10_000L)
            scheduler.scheduleWithFixedDelay(
                { evictIdleUdpFlows() },
                sweepPeriod,
                sweepPeriod,
                TimeUnit.MILLISECONDS,
            )
        }
    }

    fun handleTcpOpen(streamId: Int, payload: TxProto.TcpOpenPayload) {
        if (closed.get()) return
        if (streamId !in 1..0xFFFF || payload.dstPort !in 1..0xFFFF) {
            frameSink.sendTcpOpenAck(streamId, STATUS_INVALID, 0L)
            return
        }
        val network = outboundNetworkProvider()
        if (network == null) {
            frameSink.sendTcpOpenAck(streamId, STATUS_NO_NETWORK, 0L)
            return
        }

        val initialPeerWindow =
            if (payload.initialWindow > 0L) payload.initialWindow else TxProto.INITIAL_WINDOW.toLong()
        val stream = TcpStream(streamId, CreditWindow(initialPeerWindow))
        if (tcpStreams.putIfAbsent(streamId, stream) != null) {
            frameSink.sendTcpOpenAck(streamId, STATUS_ADDR_IN_USE, 0L)
            return
        }

        runCatching {
            tcpExecutor.execute {
                openAndRelayTcp(stream, network, payload)
            }
        }.onFailure {
            if (stream.markClosed()) {
                stream.sendWindow.close()
                tcpStreams.remove(streamId, stream)
                frameSink.sendTcpOpenAck(streamId, STATUS_ERROR, 0L)
            }
        }
    }

    private fun openAndRelayTcp(
        stream: TcpStream,
        network: OutboundNetwork,
        payload: TxProto.TcpOpenPayload,
    ) {
        val socket = try {
            socketFactory()
        } catch (t: Throwable) {
            failOpen(stream, null, mapSocketError(t))
            return
        }

        if (!stream.attachSocket(socket) || closed.get()) {
            runCatching { socket.close() }
            tcpStreams.remove(stream.streamId, stream)
            return
        }

        try {
            // Bind to the physical non-VPN network BEFORE connect() to prevent VPN routing loops,
            // and raise SO_RCVBUF before connect() so the kernel advertises larger TCP Window Scaling.
            network.bindSocket(socket)
            runCatching { socket.receiveBufferSize = TCP_SOCKET_RCVBUF }
            socket.connect(InetSocketAddress(payload.dstIp, payload.dstPort), CONNECT_TIMEOUT_MS)
            runCatching {
                socket.tcpNoDelay = true
                socket.keepAlive = true
            }
        } catch (t: Throwable) {
            failOpen(stream, socket, mapSocketError(t))
            return
        }

        if (stream.closed.get() || closed.get()) {
            runCatching { socket.close() }
            tcpStreams.remove(stream.streamId, stream)
            return
        }

        if (!frameSink.sendTcpOpenAck(stream.streamId, STATUS_OK, PHONE_RECEIVE_WINDOW)) {
            closeStream(stream, sendRst = false)
            return
        }

        runCatching {
            tcpExecutor.execute {
                runTcpWriter(stream, socket)
            }
        }.onFailure {
            closeStream(stream, sendRst = true)
            return
        }

        runTcpReader(stream, socket)
    }

    private fun failOpen(stream: TcpStream, socket: Socket?, statusCode: Long) {
        val firstClose = stream.markClosed()
        stream.sendWindow.close()
        stream.wakeWriter()
        if (socket != null) {
            runCatching { socket.close() }
        }
        tcpStreams.remove(stream.streamId, stream)
        if (firstClose && !closed.get()) {
            frameSink.sendTcpOpenAck(stream.streamId, statusCode, 0L)
        }
    }

    private fun runTcpWriter(stream: TcpStream, socket: Socket) {
        try {
            val out = socket.getOutputStream()
            while (!stream.closed.get() && !closed.get()) {
                val item = stream.writeLock.withLock {
                    while (!stream.closed.get() && !closed.get() && stream.outboundQueue.isEmpty()) {
                        try {
                            stream.writeCond.await()
                        } catch (_: InterruptedException) {
                            if (stream.closed.get() || closed.get()) return
                        }
                    }
                    if (stream.closed.get() || closed.get()) return
                    val next = stream.outboundQueue.removeFirst()
                    if (next is OutboundItem.Data) {
                        stream.queuedBytes -= next.bytes.size
                    }
                    next
                }

                when (item) {
                    is OutboundItem.Data -> {
                        out.write(item.bytes)
                        val queueEmptyNow = stream.isOutboundEmpty()
                        if (queueEmptyNow) {
                            out.flush()
                        }
                        recordConsumedAndReplenish(stream, item.bytes.size.toLong(), force = queueEmptyNow)
                    }

                    OutboundItem.Fin -> {
                        runCatching { out.flush() }
                        runCatching { socket.shutdownOutput() }
                        stream.peerWriteDone.set(true)
                        if (stream.remoteReadDone.get()) {
                            closeStream(stream, sendRst = false)
                        }
                        return
                    }
                }
            }
        } catch (_: Throwable) {
            if (!stream.closed.get() && !closed.get()) {
                closeStream(stream, sendRst = true)
            }
        }
    }

    private fun runTcpReader(stream: TcpStream, socket: Socket) {
        val buf = ByteArray(MAX_TCP_CHUNK)
        try {
            val inp = socket.getInputStream()
            while (!stream.closed.get() && !closed.get()) {
                val n = inp.read(buf)
                if (n < 0) {
                    stream.remoteReadDone.set(true)
                    if (stream.finSentToPeer.compareAndSet(false, true) && !stream.closed.get() && !closed.get()) {
                        frameSink.sendTcpClose(stream.streamId, TxProto.TCP_CLOSE_FIN)
                    }
                    if (stream.peerWriteDone.get()) {
                        closeStream(stream, sendRst = false)
                    }
                    return
                }
                if (n == 0) continue

                var off = 0
                while (off < n) {
                    val grant = stream.sendWindow.acquireUpTo(n - off)
                    if (grant <= 0 || stream.closed.get() || closed.get()) {
                        return
                    }
                    val chunk = buf.copyOfRange(off, off + grant)
                    if (!frameSink.sendTcpData(stream.streamId, chunk)) {
                        closeStream(stream, sendRst = false)
                        return
                    }
                    off += grant
                }
            }
        } catch (_: Throwable) {
            if (!stream.closed.get() && !closed.get() && !stream.remoteReadDone.get()) {
                closeStream(stream, sendRst = true)
            }
        }
    }

    private fun recordConsumedAndReplenish(stream: TcpStream, consumedDelta: Long, force: Boolean) {
        if (consumedDelta <= 0L && !force) return
        synchronized(stream.windowAckLock) {
            stream.unackedWindowBytes += consumedDelta
            val pending = stream.unackedWindowBytes
            if (pending <= 0L) return
            if (pending < WINDOW_ACK_THRESHOLD && !force) return
            if (frameSink.sendTcpWindow(stream.streamId, pending)) {
                stream.unackedWindowBytes -= pending
            } else {
                scheduleWindowRetryLocked(stream)
            }
        }
    }

    private fun scheduleWindowRetryLocked(stream: TcpStream) {
        if (windowRetryDelayMs <= 0L || stream.retryScheduled || stream.closed.get() || closed.get()) {
            return
        }
        stream.retryScheduled = true
        runCatching {
            scheduler.schedule(
                { retryWindowFlush(stream) },
                windowRetryDelayMs,
                TimeUnit.MILLISECONDS,
            )
        }.onFailure {
            stream.retryScheduled = false
        }
    }

    private fun retryWindowFlush(stream: TcpStream) {
        if (stream.closed.get() || closed.get()) return
        synchronized(stream.windowAckLock) {
            stream.retryScheduled = false
            val pending = stream.unackedWindowBytes
            if (pending <= 0L) return
            if (frameSink.sendTcpWindow(stream.streamId, pending)) {
                stream.unackedWindowBytes -= pending
            } else {
                scheduleWindowRetryLocked(stream)
            }
        }
    }

    fun handleTcpData(streamId: Int, data: ByteArray) {
        if (closed.get() || data.isEmpty()) return
        val stream = tcpStreams[streamId] ?: return
        if (!stream.enqueue(OutboundItem.Data(data))) {
            closeStream(stream, sendRst = true)
        }
    }

    fun handleTcpWindow(streamId: Int, creditDelta: Long) {
        if (closed.get() || creditDelta <= 0L) return
        tcpStreams[streamId]?.sendWindow?.add(creditDelta)
    }

    fun handleTcpClose(streamId: Int, closeFlags: Byte) {
        val stream = tcpStreams[streamId] ?: return
        val isRst = (closeFlags.toInt() and TxProto.TCP_CLOSE_RST.toInt()) != 0
        if (isRst) {
            closeStream(stream, sendRst = false)
        } else {
            stream.enqueue(OutboundItem.Fin)
        }
    }

    private fun closeStream(stream: TcpStream, sendRst: Boolean) {
        val firstClose = stream.markClosed()
        stream.sendWindow.close()
        stream.wakeWriter()
        stream.socketRef.getAndSet(null)?.let { sock ->
            runCatching { sock.close() }
        }
        tcpStreams.remove(stream.streamId, stream)
        if (firstClose && sendRst && !closed.get() && stream.rstSentToPeer.compareAndSet(false, true)) {
            // RST is independent of a prior FIN: after remote EOF the peer keeps its write half open.
            stream.finSentToPeer.set(true)
            frameSink.sendTcpClose(stream.streamId, TxProto.TCP_CLOSE_RST)
        }
    }

    fun handleUdpDatagram(flowId: Int, payload: TxProto.UdpDatagramPayload) {
        if (closed.get() || flowId !in 0..0xFFFF || payload.dstPort !in 1..0xFFFF) return

        var flow = udpFlows[flowId]
        if (flow != null && (flow.closed.get() || flow.dstIp != payload.dstIp || flow.dstPort != payload.dstPort)) {
            if (udpFlows.remove(flowId, flow)) {
                flow.close()
            }
            flow = null
        }

        if (flow == null) {
            val network = outboundNetworkProvider() ?: return
            val created = try {
                val sock = datagramSocketFactory()
                try {
                    // Bind to physical non-VPN network BEFORE connect() to prevent VPN routing loops.
                    network.bindSocket(sock)
                    runCatching {
                        sock.receiveBufferSize = UDP_SOCKET_BUF_BYTES
                        sock.sendBufferSize = UDP_SOCKET_BUF_BYTES
                        sock.soTimeout = UDP_SOCKET_READ_TIMEOUT_MS
                    }
                    sock.connect(InetSocketAddress(payload.dstIp, payload.dstPort))
                    UdpFlow(
                        flowId = flowId,
                        srcPort = payload.srcPort,
                        dstIp = payload.dstIp,
                        dstPort = payload.dstPort,
                        socket = sock,
                        lastActivityMs = AtomicLong(clockMs()),
                    )
                } catch (t: Throwable) {
                    runCatching { sock.close() }
                    throw t
                }
            } catch (_: Throwable) {
                return
            }

            var startReader = false
            val existing = udpFlows.putIfAbsent(flowId, created)
            if (existing != null) {
                created.close()
                flow = existing
            } else {
                flow = created
                startReader = true
            }

            flow.lastActivityMs.set(clockMs())
            val dst = InetSocketAddress(payload.dstIp, payload.dstPort)
            val pkt = DatagramPacket(payload.data, payload.data.size, dst)
            val activeFlow = flow
            val spawnReader = startReader
            runCatching {
                udpSendExecutor.execute {
                    if (closed.get() || activeFlow.closed.get()) return@execute
                    synchronized(activeFlow.ioLock) {
                        if (!activeFlow.closed.get()) {
                            runCatching { activeFlow.socket.send(pkt) }
                        }
                    }
                    if (spawnReader && !closed.get() && !activeFlow.closed.get()) {
                        runCatching {
                            udpExecutor.execute {
                                runUdpReader(activeFlow)
                            }
                        }.onFailure {
                            udpFlows.remove(flowId, activeFlow)
                            activeFlow.close()
                        }
                    }
                }
            }.onFailure {
                if (spawnReader) {
                    udpFlows.remove(flowId, activeFlow)
                    activeFlow.close()
                }
            }
            return
        }

        flow.lastActivityMs.set(clockMs())
        val dst = InetSocketAddress(payload.dstIp, payload.dstPort)
        val pkt = DatagramPacket(payload.data, payload.data.size, dst)
        val activeFlow = flow
        runCatching {
            udpSendExecutor.execute {
                if (closed.get() || activeFlow.closed.get()) return@execute
                synchronized(activeFlow.ioLock) {
                    if (!activeFlow.closed.get()) {
                        runCatching { activeFlow.socket.send(pkt) }
                    }
                }
            }
        }
    }

    private fun runUdpReader(flow: UdpFlow) {
        val buf = udpReceiveBuffer.get()!!
        try {
            while (!flow.closed.get() && !closed.get()) {
                val pkt = DatagramPacket(buf, buf.size)
                try {
                    flow.socket.receive(pkt)
                } catch (_: SocketTimeoutException) {
                    if (udpIdleTimeoutMs > 0L && clockMs() - flow.lastActivityMs.get() >= idleTimeoutFor(flow)) {
                        return
                    }
                    continue
                }
                flow.lastActivityMs.set(clockMs())
                val remoteIp = pkt.address ?: flow.dstIp
                val remotePort = if (pkt.port > 0) pkt.port else flow.dstPort
                frameSink.sendUdpDatagram(
                    flow.flowId,
                    TxProto.UdpDatagramPayload(
                        srcPort = remotePort,
                        dstIp = remoteIp,
                        dstPort = flow.srcPort,
                        data = buf.copyOf(pkt.length),
                    ),
                )
            }
        } catch (_: Throwable) {
            // Socket closed or transport failure.
        } finally {
            udpFlows.remove(flow.flowId, flow)
            flow.close()
        }
    }

    /** DNS flows are one query/answer; holding their reader thread for the full idle timeout
     *  is what piles up threads in lookup bursts. */
    private fun idleTimeoutFor(flow: UdpFlow): Long =
        if (flow.dstPort == 53) minOf(udpIdleTimeoutMs, DNS_UDP_IDLE_TIMEOUT_MS) else udpIdleTimeoutMs

    fun evictIdleUdpFlows(nowMs: Long = clockMs()) {
        if (udpIdleTimeoutMs <= 0L) return
        val it = udpFlows.entries.iterator()
        while (it.hasNext()) {
            val entry = it.next()
            val flow = entry.value
            if (flow.closed.get() || nowMs - flow.lastActivityMs.get() >= idleTimeoutFor(flow)) {
                if (udpFlows.remove(entry.key, flow)) {
                    flow.close()
                }
            }
        }
    }

    fun handleIcmpEcho(seqId: Int, payload: TxProto.IcmpPayload) {
        if (closed.get() || seqId !in 0..0xFFFF) return
        val network = outboundNetworkProvider() ?: return
        runCatching {
            icmpExecutor.execute {
                if (closed.get()) return@execute
                val replyData = runCatching { icmpProbe(network, payload) }.getOrNull() ?: return@execute
                if (closed.get()) return@execute
                frameSink.sendIcmpReply(
                    seqId,
                    TxProto.IcmpPayload(
                        dstIp = payload.dstIp,
                        identifier = payload.identifier,
                        sequence = payload.sequence,
                        data = replyData,
                    ),
                )
            }
        }
    }

    /**
     * Proactively tears down existing TCP/UDP sockets bound to a previous physical network
     * so clients reconnect immediately on 5G/LTE handoffs instead of hanging on dead sockets.
     */
    fun resetOnNetworkChange() {
        if (closed.get()) return
        for (stream in tcpStreams.values.toList()) {
            closeStream(stream, sendRst = true)
        }
        for ((flowId, flow) in udpFlows.entries.toList()) {
            if (udpFlows.remove(flowId, flow)) {
                flow.close()
            }
        }
    }

    fun closeAll() {
        if (!closed.compareAndSet(false, true)) return

        for (stream in tcpStreams.values.toList()) {
            closeStream(stream, sendRst = false)
        }
        tcpStreams.clear()

        for (flow in udpFlows.values.toList()) {
            flow.close()
        }
        udpFlows.clear()

        scheduler.shutdownNow()
        tcpExecutor.shutdownNow()
        udpExecutor.shutdownNow()
        udpSendExecutor.shutdownNow()
        icmpExecutor.shutdownNow()
    }

    private fun mapSocketError(t: Throwable): Long = when (t) {
        is SocketTimeoutException -> STATUS_TIMED_OUT
        is ConnectException -> STATUS_CONN_REFUSED
        else -> STATUS_ERROR
    }
}
