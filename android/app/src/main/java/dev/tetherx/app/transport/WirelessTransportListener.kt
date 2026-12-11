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
) {

    interface CredentialStore {
        fun getSecretHash(clientId: String): String?
        fun putSecretHash(clientId: String, secretHashHex: String)
        fun clear()
    }

    class InMemoryCredentialStore : CredentialStore {
        private val map = ConcurrentHashMap<String, String>()
        override fun getSecretHash(clientId: String): String? = map[clientId]
        override fun putSecretHash(clientId: String, secretHashHex: String) {
            map[clientId] = secretHashHex
        }
        override fun clear() = map.clear()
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
        )

        @Serializable
        internal data class WireAuthResponse(
            val status: String = "",
            val error: String = "",
            @SerialName("device_id") val deviceId: String = "",
            @SerialName("device_name") val deviceName: String = "",
        )

        private val wireJson = Json { ignoreUnknownKeys = true }

        fun forAndroid(
            context: Context,
            port: Int = DEFAULT_PORT,
            deviceIdProvider: () -> String = { "" },
            deviceNameProvider: () -> String = { "" },
            onPaired: (() -> Unit)? = null,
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
            )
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
    private val pairTokenRef = AtomicReference(generatePairToken())
    private val fingerprintRef = AtomicReference("")

    val isRunning: Boolean
        get() = running.get()

    val boundPort: Int
        get() = serverRef.get()?.localPort ?: port

    val fingerprint: String
        get() = fingerprintRef.get()

    fun currentPairToken(): String = pairTokenRef.get()

    fun rotatePairToken(): String {
        val next = generatePairToken()
        pairTokenRef.set(next)
        return next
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
        addParam("fp", fp)
        addParam("token", pairTokenRef.get())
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
                bind(InetSocketAddress(port))
            }
            serverRef.set(srv)
            val thread = Thread({ acceptLoop(srv) }, "tx-wifi-accept").apply {
                isDaemon = true
                start()
            }
            acceptThread.set(thread)
        } catch (t: Throwable) {
            running.set(false)
            runCatching { serverRef.getAndSet(null)?.close() }
            throw t
        }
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
                if (!running.get()) return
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
                "pair" -> {
                    val token = req.token
                    if (clientId.isBlank() || clientSecret.length < 16 ||
                        !constantTimeEquals(token, pairTokenRef.get())
                    ) {
                        writeReply(rawOut, status = "error", error = "invalid pairing token")
                        return
                    }
                    credentialStore.putSecretHash(clientId, sha256Hex(clientSecret))
                    rotatePairToken()
                    onPaired?.invoke()
                    writeReply(
                        rawOut,
                        status = "ok",
                        deviceId = deviceIdProvider(),
                        deviceName = deviceNameProvider(),
                    )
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
    ) {
        val payload = wireJson.encodeToString(
            WireAuthResponse(
                status = status,
                error = error,
                deviceId = deviceId,
                deviceName = deviceName,
            ),
        )
        out.write((payload + "\n").toByteArray(StandardCharsets.UTF_8))
        out.flush()
    }

    private fun generatePairToken(): String {
        val num = rng.nextInt(900_000) + 100_000
        return num.toString()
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
