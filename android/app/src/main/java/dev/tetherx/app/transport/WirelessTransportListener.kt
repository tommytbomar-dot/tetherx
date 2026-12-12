package dev.tetherx.app.transport

import android.content.Context
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.io.Closeable
import java.io.File
import java.io.FilterInputStream
import java.io.FilterOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.net.InetSocketAddress
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import java.security.KeyStore
import java.security.MessageDigest
import java.security.SecureRandom
import java.security.cert.X509Certificate
import java.util.Base64
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.SynchronousQueue
import java.util.concurrent.ThreadFactory
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket

/**
 * SPKI-pinned TLS 1.3 TCP server listener for USB-free Wi-Fi Direct / LAN tethering.
 * Mirrors the desktop Go client's pair/connect handshake using a 1-line JSON control exchange
 * inside TLS before attaching streams to SessionEngine.
 */
class WirelessTransportListener(
    private val onClientConnected: (InputStream, OutputStream) -> Unit,
    private val port: Int = DEFAULT_PORT,
    private val credentialStore: CredentialStore = InMemoryCredentialStore(),
    private val tlsProvider: () -> Pair<SSLContext, String> = { throw IllegalStateException("TLS provider required") },
    private val deviceIdProvider: () -> String = { "" },
    private val deviceNameProvider: () -> String = { "" },
    private val onPaired: (() -> Unit)? = null,
    /** Concurrent pre-auth handshakes; connections past this are closed at once. */
    private val maxAuthThreads: Int = MAX_AUTH_THREADS,
    /** Pairing window, attempt limit and code rotation (see [PairingGuard]). */
    private val pairingGuard: PairingGuard = PairingGuard(),
    /** Called when the shown code changes (rotation, window expiry), from any thread. */
    private val onPairingStateChanged: (() -> Unit)? = null,
    /** Called with the client id of each newly paired computer, from an auth thread. */
    private val onNewClientPaired: ((String) -> Unit)? = null,
) {

    interface CredentialStore {
        fun getSecretHash(clientId: String): String?
        fun putSecretHash(clientId: String, secretHashHex: String)
        fun clear()
        fun remove(clientId: String) {}
    }

    class InMemoryCredentialStore : CredentialStore {
        private val map = ConcurrentHashMap<String, String>()
        override fun getSecretHash(clientId: String): String? = map[clientId]
        override fun putSecretHash(clientId: String, secretHashHex: String) {
            map[clientId] = secretHashHex
        }
        override fun clear() = map.clear()
        override fun remove(clientId: String) {
            map.remove(clientId)
        }
    }

    class SharedPrefsCredentialStore(context: Context) : CredentialStore {
        private val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        override fun getSecretHash(clientId: String): String? = prefs.getString(clientId, null)
        override fun putSecretHash(clientId: String, secretHashHex: String) {
            prefs.edit().putString(clientId, secretHashHex).apply()
        }
        override fun clear() {
            prefs.edit().clear().apply()
        }
        override fun remove(clientId: String) {
            prefs.edit().remove(clientId).apply()
        }
    }

    companion object {
        const val DEFAULT_PORT = 17421

        /** Whole TLS handshake + auth line must finish within this, or the socket is closed. */
        const val HANDSHAKE_DEADLINE_MS = 15_000L

        /**
         * Pre-auth TLS handshakes run on a bounded pool: any LAN peer can open connections, and
         * an unbounded pool let a connect storm grow threads without limit (ANR / OOM).
         */
        const val MAX_AUTH_THREADS = 16

        /**
         * Explicit, smaller-than-default stacks. Half the 1 MiB default rather than the relay
         * pools' 256 KiB: these threads run the native TLS handshake and the session hand-off.
         */
        internal const val AUTH_THREAD_STACK_BYTES = 512L * 1024L
        private const val TLS_STORE_FILENAME = "tetherx_wireless_tls.p12"
        private const val PREFS_NAME = "tetherx_wireless_clients"

        @Serializable
        internal data class WireAuthRequest(
            val op: String = "",
            val token: String = "",
            @SerialName("client_id") val clientId: String = "",
            @SerialName("client_secret") val clientSecret: String = "",
            // Pairing v2 (PairingV2).
            val nonce: String = "",
            val commit: String = "",
            val reveal: String = "",
            val proof: String = "",
        )

        @Serializable
        internal data class WireAuthResponse(
            val status: String = "",
            val error: String = "",
            @SerialName("device_id") val deviceId: String = "",
            @SerialName("device_name") val deviceName: String = "",
            val nonce: String = "",
            val proof: String = "",
        )

        private val wireJson = Json { ignoreUnknownKeys = true }

        fun forAndroid(
            context: Context,
            port: Int = DEFAULT_PORT,
            deviceIdProvider: () -> String = { "" },
            deviceNameProvider: () -> String = { "" },
            onPaired: (() -> Unit)? = null,
            onPairingStateChanged: (() -> Unit)? = null,
            onNewClientPaired: ((String) -> Unit)? = null,
            onClientConnected: (InputStream, OutputStream) -> Unit,
        ): WirelessTransportListener {
            val storeFile = File(context.filesDir, TLS_STORE_FILENAME)
            return WirelessTransportListener(
                onClientConnected = onClientConnected,
                port = port,
                credentialStore = SharedPrefsCredentialStore(context),
                tlsProvider = {
                    cleanupLegacyAndroidKeyStoreEntries()
                    SelfSignedTlsCert.loadOrCreatePkcs12Tls(storeFile)
                },
                deviceIdProvider = deviceIdProvider,
                deviceNameProvider = deviceNameProvider,
                onPaired = onPaired,
                onPairingStateChanged = onPairingStateChanged,
                onNewClientPaired = onNewClientPaired,
            )
        }

        /**
         * Pairing is accepted only on a LAN-side local address (hotspot, Wi-Fi, Wi-Fi Direct,
         * loopback): never on a cellular/public address, even when the socket is bound wide.
         */
        internal fun isPairingLocalAddress(addr: java.net.InetAddress?): Boolean {
            if (addr == null) return false
            val v4 = when (addr) {
                is java.net.Inet4Address -> addr
                is java.net.Inet6Address -> {
                    val b = addr.address
                    val mapped = (0 until 10).all { b[it] == 0.toByte() } && b[10] == 0xff.toByte() && b[11] == 0xff.toByte()
                    if (mapped) java.net.InetAddress.getByAddress(b.copyOfRange(12, 16)) as java.net.Inet4Address else return addr.isLoopbackAddress
                }
                else -> return false
            }
            val b0 = v4.address[0].toInt() and 0xff
            val b1 = v4.address[1].toInt() and 0xff
            // 192.0.0.0/24 is the cellular CLAT range (464XLAT), never a LAN.
            if (b0 == 192 && b1 == 0 && (v4.address[2].toInt() and 0xff) == 0) return false
            return v4.isLoopbackAddress || v4.isSiteLocalAddress || v4.isLinkLocalAddress
        }

        fun spkiFingerprint(cert: X509Certificate): String {
            val digest = MessageDigest.getInstance("SHA-256").digest(cert.publicKey.encoded)
            return Base64.getUrlEncoder().withoutPadding().encodeToString(digest)
        }

        fun sha256Hex(value: String): String {
            val digest = MessageDigest.getInstance("SHA-256").digest(value.toByteArray(StandardCharsets.UTF_8))
            return digest.joinToString("") { "%02x".format(it) }
        }

        private fun cleanupLegacyAndroidKeyStoreEntries() {
            runCatching {
                val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
                for (alias in listOf("tetherx_wireless_tls", "tetherx_wireless_tls_v2")) {
                    if (ks.containsAlias(alias)) {
                        ks.deleteEntry(alias)
                    }
                }
            }
        }

        private fun constantTimeEquals(a: String?, b: String?): Boolean {
            if (a == null || b == null) return false
            return MessageDigest.isEqual(
                a.toByteArray(StandardCharsets.UTF_8),
                b.toByteArray(StandardCharsets.UTF_8),
            )
        }
    }

    private val running = AtomicBoolean(false)
    private val serverRef = AtomicReference<SSLServerSocket?>(null)
    private val acceptThread = AtomicReference<Thread?>(null)
    private val clientExecutor = ThreadPoolExecutor(
        0,
        maxAuthThreads,
        30L,
        TimeUnit.SECONDS,
        SynchronousQueue(),
        authThreadFactory(),
        ThreadPoolExecutor.AbortPolicy(),
    )
    private val rng = SecureRandom()
    private val fingerprintRef = AtomicReference("")
    /** Local address the server socket binds to; null = all interfaces. See [bindTo]. */
    @Volatile private var bindAddress: java.net.InetAddress? = null

    val isRunning: Boolean
        get() = running.get()

    val boundPort: Int
        get() = serverRef.get()?.localPort ?: port

    val fingerprint: String
        get() = fingerprintRef.get()

    init {
        // The code is shown as soon as the bridge starts: that opens the first pairing window
        // (its expiry refresh is scheduled by start(); handshakeDeadline isn't initialized yet).
        pairingGuard.openWindow()
    }

    /** The pairing code to show, or "" while pairing is closed or locked. */
    fun currentPairToken(): String = pairingGuard.currentCode()

    /** Opens a fresh pairing window (new code, valid [PairingGuard.windowMs]); call when the code is shown. */
    fun openPairingWindow() {
        pairingGuard.openWindow()
        schedulePairingRefresh(pairingGuard.windowEndsAt())
    }

    fun closePairingWindow() {
        pairingGuard.closeWindow()
        onPairingStateChanged?.invoke()
    }

    /** Human-readable pairing state when no code is shown ("" while a code is shown). */
    fun pairingStatus(): String {
        val locked = pairingGuard.lockedUntilMs()
        return when {
            locked > 0L -> {
                val mins = ((locked - System.currentTimeMillis()) / 60_000L + 1).coerceAtLeast(1)
                "Pairing locked after failed attempts. Try again in $mins min."
            }
            pairingGuard.currentCode().isEmpty() -> "Pairing code expired."
            else -> ""
        }
    }

    /** Forgets [clientId]'s credential so that computer can no longer connect. */
    fun revokeClient(clientId: String) {
        if (clientId.isNotBlank()) credentialStore.remove(clientId)
    }

    private fun schedulePairingRefresh(atMs: Long) {
        val cb = onPairingStateChanged ?: return
        if (atMs <= 0L) return
        val delay = (atMs - System.currentTimeMillis() + 250L).coerceAtLeast(0L)
        runCatching { handshakeDeadline.schedule({ cb() }, delay, TimeUnit.MILLISECONDS) }
    }

    fun buildPairingUri(
        deviceId: String,
        host: String,
        deviceName: String = "",
        ssid: String = "",
        psk: String = "",
    ): String {
        val fp = fingerprintRef.get()
        if (deviceId.isBlank() || host.isBlank() || fp.isBlank()) return ""
        val sb = StringBuilder("tetherx://pair?")
        fun addParam(k: String, v: String, first: Boolean = false) {
            if (v.isBlank()) return
            if (!first) sb.append('&')
            sb.append(k).append('=').append(URLEncoder.encode(v, "UTF-8"))
        }
        addParam("id", deviceId, first = true)
        addParam("host", host)
        addParam("port", boundPort.toString())
        val token = pairingGuard.currentCode()
        if (token.isBlank()) return ""
        addParam("fp", fp)
        addParam("token", token)
        addParam("name", deviceName)
        addParam("ssid", ssid)
        addParam("psk", psk)
        return sb.toString()
    }

    fun start() {
        if (!running.compareAndSet(false, true)) return
        try {
            val (sslCtx, fp) = tlsProvider()
            fingerprintRef.set(fp)
            val srv = (sslCtx.serverSocketFactory.createServerSocket() as SSLServerSocket).apply {
                reuseAddress = true
                runCatching { enabledProtocols = arrayOf("TLSv1.3", "TLSv1.2") }
                bind(InetSocketAddress(bindAddress, port))
            }
            serverRef.set(srv)
            val thread = Thread({ acceptLoop(srv) }, "tx-wifi-accept").apply {
                isDaemon = true
                start()
            }
            acceptThread.set(thread)
            schedulePairingRefresh(pairingGuard.windowEndsAt())
        } catch (t: Throwable) {
            running.set(false)
            runCatching { serverRef.getAndSet(null)?.close() }
            throw t
        }
    }

    /**
     * Rebinds the server socket to [address] (the phone's IPv4 on the laptop's hotspot), or to all
     * interfaces for null. Established sessions are untouched. Falls back to all interfaces if the
     * address can't be bound. Returns true if the socket was rebound.
     */
    @Synchronized
    fun bindTo(address: java.net.InetAddress?): Boolean {
        if (address == bindAddress) return false
        bindAddress = address
        if (!running.get()) return false
        stop()
        val ok = runCatching { start() }.isSuccess
        if (!ok && address != null) {
            bindAddress = null
            runCatching { start() }
        }
        return true
    }

    fun stop() {
        if (!running.compareAndSet(true, false)) return
        runCatching { serverRef.getAndSet(null)?.close() }
        acceptThread.getAndSet(null)?.interrupt()
    }

    private fun acceptLoop(server: SSLServerSocket) {
        while (running.get()) {
            val sock = try {
                server.accept() as SSLSocket
            } catch (_: Throwable) {
                // A closed socket means stop() or a rebind: never spin on it.
                if (!running.get() || server.isClosed) return
                continue
            }
            try {
                clientExecutor.execute {
                    handleClient(sock)
                }
            } catch (_: RejectedExecutionException) {
                // All handshake slots busy: drop this peer; it can retry.
                runCatching { sock.close() }
            }
        }
    }

    private fun authThreadFactory(): ThreadFactory {
        val counter = AtomicInteger(1)
        return ThreadFactory { runnable ->
            Thread(null, runnable, "tx-wifi-auth-${counter.getAndIncrement()}", AUTH_THREAD_STACK_BYTES).apply {
                isDaemon = true
            }
        }
    }

    /**
     * Closes a pre-auth socket that hasn't finished TLS + the auth line within
     * [HANDSHAKE_DEADLINE_MS] in total (soTimeout is per read, so a byte-every-9-s peer could
     * otherwise hold one of the few auth slots for hours). One lazy daemon thread.
     */
    private val handshakeDeadline by lazy {
        java.util.concurrent.ScheduledThreadPoolExecutor(1) { r ->
            Thread(r, "tx-wifi-auth-deadline").apply { isDaemon = true }
        }.apply { removeOnCancelPolicy = true }
    }

    private fun handleClient(sock: SSLSocket) {
        var handedOff = false
        val released = AtomicBoolean(false)
        val deadline = runCatching {
            handshakeDeadline.schedule(
                { if (!released.get()) runCatching { sock.close() } },
                HANDSHAKE_DEADLINE_MS,
                TimeUnit.MILLISECONDS,
            )
        }.getOrNull()
        try {
            sock.soTimeout = 10_000
            sock.tcpNoDelay = true
            sock.startHandshake()

            val rawIn = sock.inputStream
            val rawOut = sock.outputStream
            val line = readLineLimited(rawIn, 4096) ?: return
            val req = wireJson.decodeFromString<WireAuthRequest>(line)
            val op = req.op
            val clientId = req.clientId
            val clientSecret = req.clientSecret

            when (op) {
                "pair", PairingV2.OP_HELLO -> {
                    if (!isPairingLocalAddress(sock.localAddress)) {
                        writeReply(rawOut, status = "error", error = "pairing is only allowed on the local hotspot/Wi-Fi")
                        return
                    }
                    if (op == "pair") handleLegacyPair(req, rawOut) else handlePairV2(req, rawIn, rawOut)
                }

                "connect" -> {
                    val wantHash = credentialStore.getSecretHash(clientId)
                    val gotHash = if (clientSecret.isNotBlank()) sha256Hex(clientSecret) else ""
                    if (wantHash == null || !constantTimeEquals(wantHash, gotHash)) {
                        writeReply(rawOut, status = "error", error = "unauthorized wireless client")
                        return
                    }
                    writeReply(rawOut, status = "ok")
                    sock.soTimeout = 0
                    val closer = Closeable {
                        runCatching { sock.close() }
                    }
                    val wrappedIn = SocketClosingInputStream(rawIn, closer)
                    val wrappedOut = SocketClosingOutputStream(rawOut, closer)
                    released.set(true)
                    deadline?.cancel(false)
                    handedOff = true
                    onClientConnected(wrappedIn, wrappedOut)
                }

                else -> {
                    writeReply(rawOut, status = "error", error = "unsupported op")
                }
            }
        } catch (t: Throwable) {
            runCatching { android.util.Log.w("TetherXWireless", "TLS client failed: ${t.message}", t) }
        } finally {
            deadline?.cancel(false)
            if (!handedOff) {
                runCatching { sock.close() }
            }
        }
    }

    /** Legacy "pair": the token is the code (QR/URI pairing over a pinned TLS session). */
    private fun handleLegacyPair(req: WireAuthRequest, out: OutputStream) {
        val attempt = when (val b = pairingGuard.begin()) {
            is PairingGuard.Begin.Refused -> {
                writeReply(out, status = "error", error = b.why.message)
                return
            }
            is PairingGuard.Begin.Ok -> b.attempt
        }
        var ok = false
        try {
            if (req.clientId.isBlank() || req.clientSecret.length < 16 ||
                !constantTimeEquals(req.token, attempt.code)
            ) {
                writeReply(out, status = "error", error = "invalid pairing token")
                return
            }
            ok = completePairing(attempt, req.clientId, req.clientSecret)
            writeReply(out, status = "ok", deviceId = deviceIdProvider(), deviceName = deviceNameProvider())
        } finally {
            if (!ok) pairingGuard.finish(attempt, success = false)
            onPairingStateChanged?.invoke()
            schedulePairingRefresh(pairingGuard.lockedUntilMs())
        }
    }

    /**
     * Pairing v2 (PairingV2): prove the code to the laptop first, then require the laptop to
     * open its hello commitment to the same code. Any attempt that does not complete rotates
     * the code, so a code cracked from our proof is already dead.
     */
    private fun handlePairV2(hello: WireAuthRequest, input: InputStream, out: OutputStream) {
        if (hello.clientId.isBlank() || hello.clientId.length > 128 || hello.nonce.length !in 16..128 ||
            hello.commit.length != 64
        ) {
            writeReply(out, status = "error", error = "bad pairing hello")
            return
        }
        val attempt = when (val b = pairingGuard.begin()) {
            is PairingGuard.Begin.Refused -> {
                writeReply(out, status = "error", error = b.why.message)
                return
            }
            is PairingGuard.Begin.Ok -> b.attempt
        }
        var ok = false
        try {
            val fp = fingerprintRef.get()
            val nonceP = ByteArray(32).also { rng.nextBytes(it) }
                .let { Base64.getUrlEncoder().withoutPadding().encodeToString(it) }
            writeReply(
                out,
                status = "ok",
                deviceId = deviceIdProvider(),
                deviceName = deviceNameProvider(),
                nonce = nonceP,
                proof = PairingV2.proof(attempt.code, "phone", hello.nonce, nonceP, fp, hello.clientId, hello.commit),
            )
            val line = readLineLimited(input, 4096) ?: return
            val fin = wireJson.decodeFromString<WireAuthRequest>(line)
            if (fin.op != PairingV2.OP_FINISH || fin.clientId != hello.clientId || fin.clientSecret.length < 16 ||
                !PairingV2.verifyLaptop(
                    attempt.code, hello.nonce, nonceP, fp, hello.clientId, hello.commit, fin.reveal, fin.proof,
                )
            ) {
                writeReply(out, status = "error", error = "pairing proof mismatch")
                return
            }
            ok = completePairing(attempt, fin.clientId, fin.clientSecret)
            writeReply(out, status = "ok", deviceId = deviceIdProvider(), deviceName = deviceNameProvider())
        } finally {
            if (!ok) pairingGuard.finish(attempt, success = false)
            onPairingStateChanged?.invoke()
            schedulePairingRefresh(pairingGuard.lockedUntilMs())
        }
    }

    private fun completePairing(attempt: PairingGuard.Attempt, clientId: String, clientSecret: String): Boolean {
        credentialStore.putSecretHash(clientId, sha256Hex(clientSecret))
        pairingGuard.finish(attempt, success = true)
        onPaired?.invoke()
        runCatching { onNewClientPaired?.invoke(clientId) }
        return true
    }

    private fun readLineLimited(input: InputStream, maxBytes: Int): String? {
        val sb = StringBuilder(128)
        while (sb.length < maxBytes) {
            val b = input.read()
            if (b < 0) return null
            if (b == '\n'.code) break
            if (b != '\r'.code) {
                sb.append(b.toChar())
            }
        }
        return sb.toString().trim().takeIf { it.isNotEmpty() }
    }

    private fun writeReply(
        out: OutputStream,
        status: String,
        error: String = "",
        deviceId: String = "",
        deviceName: String = "",
        nonce: String = "",
        proof: String = "",
    ) {
        val payload = wireJson.encodeToString(
            WireAuthResponse(
                status = status,
                error = error,
                deviceId = deviceId,
                deviceName = deviceName,
                nonce = nonce,
                proof = proof,
            ),
        )
        out.write((payload + "\n").toByteArray(StandardCharsets.UTF_8))
        out.flush()
    }

    private class SocketClosingInputStream(
        delegate: InputStream,
        private val closer: Closeable,
    ) : FilterInputStream(delegate) {
        override fun close() {
            closer.close()
        }
    }

    private class SocketClosingOutputStream(
        delegate: OutputStream,
        private val closer: Closeable,
    ) : FilterOutputStream(delegate) {
        override fun write(b: ByteArray, off: Int, len: Int) {
            out.write(b, off, len)
        }

        override fun close() {
            closer.close()
        }
    }
}
