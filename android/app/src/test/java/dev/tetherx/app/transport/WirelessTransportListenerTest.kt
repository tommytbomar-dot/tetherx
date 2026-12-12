package dev.tetherx.app.transport

import dev.tetherx.app.proto.TxProto
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.InputStream
import java.io.OutputStream
import java.net.Socket
import java.security.KeyStore
import java.security.SecureRandom
import java.security.cert.X509Certificate
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import javax.net.ssl.KeyManagerFactory
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

class WirelessTransportListenerTest {

    @get:Rule
    val tempFolder = TemporaryFolder()

    private fun generateTestSslContext(): Pair<SSLContext, String> {
        val javaHome = System.getProperty("java.home")
        val keytool = File(javaHome, "bin/keytool").absolutePath
        val ksFile = tempFolder.newFile("test-wireless.p12")
        ksFile.delete()
        val proc = ProcessBuilder(
            keytool,
            "-genkeypair",
            "-alias", "tetherx",
            "-keyalg", "EC",
            "-groupname", "secp256r1",
            "-sigalg", "SHA256withECDSA",
            "-dname", "CN=TetherX Test",
            "-validity", "7",
            "-storetype", "PKCS12",
            "-keystore", ksFile.absolutePath,
            "-storepass", "changeit",
            "-keypass", "changeit",
        ).redirectErrorStream(true).start()
        val out = proc.inputStream.bufferedReader().readText()
        require(proc.waitFor() == 0) { "keytool failed: $out" }

        val ks = KeyStore.getInstance("PKCS12")
        ksFile.inputStream().use { ks.load(it, "changeit".toCharArray()) }
        val cert = ks.getCertificate("tetherx") as X509Certificate
        val kmf = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm()).apply {
            init(ks, "changeit".toCharArray())
        }
        val ctx = SSLContext.getInstance("TLSv1.3").apply {
            init(kmf.keyManagers, null, SecureRandom())
        }
        return ctx to WirelessTransportListener.spkiFingerprint(cert)
    }

    private fun dialTrustAllTls(host: String, port: Int): SSLSocket {
        val trustAll = arrayOf<TrustManager>(
            object : X509TrustManager {
                override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}
                override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {}
                override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
            },
        )
        val ssl = SSLContext.getInstance("TLSv1.3").apply {
            init(null, trustAll, SecureRandom())
        }
        return (ssl.socketFactory.createSocket(host, port) as SSLSocket).apply {
            startHandshake()
        }
    }

    private fun readLine(input: InputStream): String {
        val sb = StringBuilder()
        while (true) {
            val b = input.read()
            if (b < 0 || b == '\n'.code) break
            sb.append(b.toChar())
        }
        return sb.toString()
    }

    @Test
    fun pairRejectsBadTokenPinsClientAndRelaysTxFrames() {
        val connectedLatch = CountDownLatch(1)
        val receivedHello = AtomicReference<TxProto.HelloPayload?>(null)
        val serverIo = AtomicReference<Pair<InputStream, OutputStream>?>(null)

        val listener = WirelessTransportListener(
            onClientConnected = { inp, out ->
                serverIo.set(inp to out)
                val f = TxProto.decodeFrame(inp)
                receivedHello.set(TxProto.decodeHello(f.payload))
                connectedLatch.countDown()
            },
            port = 0,
            tlsProvider = ::generateTestSslContext,
            deviceIdProvider = { "DEV-TEST" },
            deviceNameProvider = { "Pixel Test" },
        )
        listener.start()
        try {
            val port = listener.boundPort
            val firstToken = listener.currentPairToken()
            val uri = listener.buildPairingUri("DEV-TEST", "127.0.0.1", "Pixel Test", "DIRECT-TX", "secret99")
            assertTrue(uri.startsWith("tetherx://pair?"))
            assertTrue(uri.contains("id=DEV-TEST"))
            assertTrue(uri.contains("fp=${listener.fingerprint}"))

            val wireJson = Json { ignoreUnknownKeys = true }

            // 1. Bad token is rejected cleanly.
            dialTrustAllTls("127.0.0.1", port).use { s ->
                val out = s.outputStream
                val payload = wireJson.encodeToString(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = "pair",
                        token = "000000",
                        clientId = "pc-1",
                        clientSecret = "supersecret-0123456789",
                    ),
                )
                out.write((payload + "\n").toByteArray())
                out.flush()
                val reply = wireJson.decodeFromString<WirelessTransportListener.Companion.WireAuthResponse>(readLine(s.inputStream))
                assertEquals("error", reply.status)
            }
            // A failed attempt rotates the code.
            val token = listener.currentPairToken()
            assertNotEquals(firstToken, token)

            // 2. Valid token pairs & rotates token so replay fails.
            val secret = "supersecret-0123456789"
            dialTrustAllTls("127.0.0.1", port).use { s ->
                val out = s.outputStream
                val payload = wireJson.encodeToString(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = "pair",
                        token = token,
                        clientId = "pc-1",
                        clientSecret = secret,
                    ),
                )
                out.write((payload + "\n").toByteArray())
                out.flush()
                val reply = wireJson.decodeFromString<WirelessTransportListener.Companion.WireAuthResponse>(readLine(s.inputStream))
                assertEquals("ok", reply.status)
                assertEquals("DEV-TEST", reply.deviceId)
                assertEquals("Pixel Test", reply.deviceName)
            }
            assertNotEquals(token, listener.currentPairToken())

            // 3. Reconnect with pinned secret & relay TX v1 HELLO frame.
            dialTrustAllTls("127.0.0.1", port).use { s ->
                val out = s.outputStream
                val payload = wireJson.encodeToString(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = "connect",
                        clientId = "pc-1",
                        clientSecret = secret,
                    ),
                )
                out.write((payload + "\n").toByteArray())
                out.flush()
                val reply = wireJson.decodeFromString<WirelessTransportListener.Companion.WireAuthResponse>(readLine(s.inputStream))
                assertEquals("ok", reply.status)

                val frameBytes = ByteArrayOutputStream().also { baos ->
                    TxProto.encodeFrame(
                        baos,
                        TxProto.encodeHello(TxProto.TYPE_HELLO, TxProto.HelloPayload(deviceId = "DEV-TEST", mode = "forward")),
                    )
                }.toByteArray()
                out.write(frameBytes)
                out.flush()

                assertTrue(connectedLatch.await(2, TimeUnit.SECONDS))
                assertEquals("DEV-TEST", receivedHello.get()?.deviceId)
                assertFalse(listener.fingerprint.isBlank())
            }
        } finally {
            serverIo.get()?.let { (i, o) ->
                runCatching { i.close() }
                runCatching { o.close() }
            }
            listener.stop()
        }
    }

    @Test
    fun handshakeFloodPastBoundedPoolIsClosedImmediately() {
        val listener = WirelessTransportListener(
            onClientConnected = { _, _ -> },
            port = 0,
            tlsProvider = ::generateTestSslContext,
            maxAuthThreads = 1,
        )
        listener.start()
        try {
            val port = listener.boundPort
            // A peer that never sends a ClientHello holds the only auth thread (10 s handshake timeout).
            Socket("127.0.0.1", port).use { _ ->
                Socket("127.0.0.1", port).use { extra ->
                    extra.soTimeout = 8_000
                    val t0 = System.nanoTime()
                    // Rejected, so closed at once instead of getting a thread of its own.
                    runCatching { extra.getInputStream().readBytes() }
                    val ms = (System.nanoTime() - t0) / 1_000_000
                    assertTrue("rejected connection took $ms ms to close", ms < 3_000)
                }
            }
            // With the holder gone its thread is free again and a real client is served.
            val wireJson = Json { ignoreUnknownKeys = true }
            val deadline = System.currentTimeMillis() + 5_000
            var status = ""
            while (status.isEmpty() && System.currentTimeMillis() < deadline) {
                status = runCatching {
                    dialTrustAllTls("127.0.0.1", port).use { s ->
                        val req = wireJson.encodeToString(
                            WirelessTransportListener.Companion.WireAuthRequest(op = "pair", token = "000000", clientId = "pc"),
                        )
                        s.outputStream.write((req + "\n").toByteArray())
                        s.outputStream.flush()
                        wireJson.decodeFromString<WirelessTransportListener.Companion.WireAuthResponse>(readLine(s.inputStream)).status
                    }
                }.getOrDefault("")
                if (status.isEmpty()) Thread.sleep(50)
            }
            assertEquals("error", status)
        } finally {
            listener.stop()
        }
    }

    @Test
    fun selectBestWirelessEndpoint_prefersHotspotAndExcludesCellularClat() {
        val picked = WifiDirectController.selectBestWirelessEndpoint(
            listOf(
                "v4-rmnet1" to "192.0.0.4",
                "v4-rmnet3" to "192.0.0.5",
                "dummy0" to "10.0.0.1",
                "ap_br_wlan2" to "10.139.255.166",
            ),
        )
        assertEquals("10.139.255.166", picked.ip)
        assertEquals("hotspot", picked.kind)

        val clatOnly = WifiDirectController.selectBestWirelessEndpoint(
            listOf(
                "v4-rmnet1" to "192.0.0.4",
                "rmnet0" to "10.10.10.2",
                "tun0" to "10.214.0.1",
            ),
        )
        assertEquals("", clatOnly.ip)
        assertEquals("", clatOnly.kind)
    }

    @Test
    fun selfSignedPkcs12CertCompletesRealTls13HandshakeAndPersists() {
        val storeFile = File(tempFolder.root, "persisted_wireless_tls.p12")
        val (_, fp1) = SelfSignedTlsCert.loadOrCreatePkcs12Tls(storeFile)
        assertTrue(storeFile.exists() && storeFile.length() > 0L)
        assertFalse(fp1.isBlank())

        val (_, fp2) = SelfSignedTlsCert.loadOrCreatePkcs12Tls(storeFile)
        assertEquals(fp1, fp2)

        val listener = WirelessTransportListener(
            onClientConnected = { _, _ -> },
            port = 0,
            tlsProvider = { SelfSignedTlsCert.loadOrCreatePkcs12Tls(storeFile) },
            deviceIdProvider = { "TX-PKCS12" },
            deviceNameProvider = { "Pixel PKCS12" },
        )
        listener.start()
        try {
            val wireJson = Json { ignoreUnknownKeys = true }
            dialTrustAllTls("127.0.0.1", listener.boundPort).use { s ->
                assertEquals(fp1, listener.fingerprint)
                val out = s.outputStream
                val req = wireJson.encodeToString(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = "pair",
                        token = listener.currentPairToken(),
                        clientId = "pc-pkcs12",
                        clientSecret = "supersecret-0123456789",
                    ),
                )
                out.write((req + "\n").toByteArray())
                out.flush()
                val reply = wireJson.decodeFromString<WirelessTransportListener.Companion.WireAuthResponse>(readLine(s.inputStream))
                assertEquals("ok", reply.status)
                assertEquals("TX-PKCS12", reply.deviceId)
                assertEquals("Pixel PKCS12", reply.deviceName)
            }
        } finally {
            listener.stop()
        }
    }
}
