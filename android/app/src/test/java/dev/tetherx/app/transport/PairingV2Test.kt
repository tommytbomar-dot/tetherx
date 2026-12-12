package dev.tetherx.app.transport

import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.io.InputStream
import java.security.SecureRandom
import java.security.cert.X509Certificate
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

class PairingV2Test {

    // Golden vectors shared with internal/transport/wireless/pairv2_test.go (keep both in sync).
    private val code = "482915"
    private val nonceL = "bkw4TFNHaHhpbW5nb25jZQ"
    private val nonceP = "cGhvbmVub25jZTEyMzQ1Ng"
    private val reveal = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
    private val fp = "Xc2s9Yv1fp-ABCdef_0123456789abcdefGHIJKLmnop"
    private val clientId = "a1b2c3d4e5f60718"
    private val goldCommit = "c798400fa6bb0e03dcdb2b3a855ba6547c5a623b4e76b7feb2e3ec07435aea0b"
    private val goldPhone = "f2a58dcb901a7ca88da94808f997fdb99ccacf901dc0c8660b88aa8be495774f"
    private val goldLaptop = "aa0239f431daa143293a12af7210a992f0b7bcf1cb46ebccdccc6b71d5f4e38a"

    @Test
    fun goldenVectorsMatchGo() {
        assertEquals(goldCommit, PairingV2.commit(code, nonceL, reveal))
        assertEquals(goldPhone, PairingV2.proof(code, "phone", nonceL, nonceP, fp, clientId, goldCommit))
        assertEquals(goldLaptop, PairingV2.proof(code, "laptop", nonceL, nonceP, fp, clientId, goldCommit))
        assertTrue(PairingV2.verifyLaptop(code, nonceL, nonceP, fp, clientId, goldCommit, reveal, goldLaptop))
    }

    @Test
    fun laptopMustOpenCommitmentToTheCode() {
        // Right proof but a commitment to another code (a rogue that cracked the code from the
        // phone proof after committing): refused.
        val wrongCommit = PairingV2.commit("111111", nonceL, reveal)
        val proof = PairingV2.proof(code, "laptop", nonceL, nonceP, fp, clientId, wrongCommit)
        assertFalse(PairingV2.verifyLaptop(code, nonceL, nonceP, fp, clientId, wrongCommit, reveal, proof))
        // Wrong reveal, wrong proof, wrong phone SPKI.
        assertFalse(PairingV2.verifyLaptop(code, nonceL, nonceP, fp, clientId, goldCommit, reveal.replace('0', '1'), goldLaptop))
        assertFalse(PairingV2.verifyLaptop(code, nonceL, nonceP, fp, clientId, goldCommit, reveal, goldPhone))
        assertFalse(PairingV2.verifyLaptop(code, nonceL, nonceP, "other-fp", clientId, goldCommit, reveal, goldLaptop))
    }

    private class Clock(var now: Long = 1_000_000L) : () -> Long {
        override fun invoke() = now
    }

    private fun guard(clock: Clock): PairingGuard {
        val n = AtomicInteger(100_000)
        return PairingGuard(clock = clock, newCode = { n.incrementAndGet().toString() })
    }

    @Test
    fun windowExpiresAndCodeRotatesAfterEveryAttempt() {
        val clock = Clock()
        val g = guard(clock)
        assertEquals("", g.currentCode()) // closed until the code is shown
        assertTrue(g.begin() is PairingGuard.Begin.Refused)
        g.openWindow()
        val c1 = g.currentCode()
        assertTrue(c1.isNotEmpty())

        val a = (g.begin() as PairingGuard.Begin.Ok).attempt
        assertEquals(c1, a.code)
        // One attempt at a time.
        assertEquals(PairingGuard.Refusal.BUSY, (g.begin() as PairingGuard.Begin.Refused).why)
        g.finish(a, success = false)
        val c2 = g.currentCode()
        assertNotEquals(c1, c2)
        g.finish(a, success = false) // idempotent
        assertEquals(c2, g.currentCode())

        val b = (g.begin() as PairingGuard.Begin.Ok).attempt
        g.finish(b, success = true)
        assertNotEquals(c2, g.currentCode()) // success rotates too

        clock.now += PairingGuard.WINDOW_MS
        assertEquals("", g.currentCode())
        assertEquals(PairingGuard.Refusal.CLOSED, (g.begin() as PairingGuard.Begin.Refused).why)
        g.openWindow()
        assertTrue(g.currentCode().isNotEmpty())
    }

    @Test
    fun failuresLockPairingWithExponentialBackoff() {
        val clock = Clock()
        val g = guard(clock)
        fun failN(n: Int) = repeat(n) {
            g.finish((g.begin() as PairingGuard.Begin.Ok).attempt, success = false)
        }
        g.openWindow()
        failN(PairingGuard.MAX_FAILURES)
        assertEquals(PairingGuard.Refusal.LOCKED, (g.begin() as PairingGuard.Begin.Refused).why)
        assertEquals("", g.currentCode())
        // Reopening the window does not lift the lock.
        g.openWindow()
        assertEquals(PairingGuard.Refusal.LOCKED, (g.begin() as PairingGuard.Begin.Refused).why)
        clock.now += PairingGuard.BASE_LOCKOUT_MS
        g.openWindow()
        failN(PairingGuard.MAX_FAILURES)
        // Second lockout lasts twice as long.
        clock.now += PairingGuard.BASE_LOCKOUT_MS
        g.openWindow()
        assertEquals(PairingGuard.Refusal.LOCKED, (g.begin() as PairingGuard.Begin.Refused).why)
        clock.now += PairingGuard.BASE_LOCKOUT_MS
        g.openWindow()
        val ok = (g.begin() as PairingGuard.Begin.Ok).attempt
        g.finish(ok, success = true)
        assertTrue(g.lockedUntilMs() == 0L)
    }

    @Test
    fun pairingOnlyOnLanAddresses() {
        fun a(s: String) = java.net.InetAddress.getByName(s)
        assertTrue(WirelessTransportListener.isPairingLocalAddress(a("127.0.0.1")))
        assertTrue(WirelessTransportListener.isPairingLocalAddress(a("10.42.0.178")))
        assertTrue(WirelessTransportListener.isPairingLocalAddress(a("192.168.49.1")))
        assertFalse(WirelessTransportListener.isPairingLocalAddress(a("100.64.1.2"))) // CGNAT cellular
        assertFalse(WirelessTransportListener.isPairingLocalAddress(a("192.0.0.4"))) // CLAT
        assertFalse(WirelessTransportListener.isPairingLocalAddress(a("8.8.8.8")))
        assertFalse(WirelessTransportListener.isPairingLocalAddress(a("2001:db8::1")))
        assertFalse(WirelessTransportListener.isPairingLocalAddress(null))
    }

    // ---- listener end to end -------------------------------------------------------------

    private val wireJson = Json { ignoreUnknownKeys = true }

    private fun tlsProvider(): Pair<SSLContext, String> =
        SelfSignedTlsCert.loadOrCreatePkcs12Tls(File.createTempFile("pv2", ".p12").also { it.delete(); it.deleteOnExit() })

    private fun dial(port: Int): SSLSocket {
        val trustAll = arrayOf<TrustManager>(
            object : X509TrustManager {
                override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}
                override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {}
                override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
            },
        )
        val ssl = SSLContext.getInstance("TLSv1.3").apply { init(null, trustAll, SecureRandom()) }
        return (ssl.socketFactory.createSocket("127.0.0.1", port) as SSLSocket).apply {
            soTimeout = 5_000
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

    private fun SSLSocket.send(req: WirelessTransportListener.Companion.WireAuthRequest): WirelessTransportListener.Companion.WireAuthResponse {
        outputStream.write((wireJson.encodeToString(req) + "\n").toByteArray())
        outputStream.flush()
        return wireJson.decodeFromString(readLine(inputStream))
    }

    private fun randHex(n: Int) = ByteArray(n).also { SecureRandom().nextBytes(it) }.joinToString("") { "%02x".format(it) }

    @Test
    fun listenerV2PairsHonestLaptopAndDefeatsCodeCrackingRogue() {
        val paired = AtomicLong(0)
        val store = WirelessTransportListener.InMemoryCredentialStore()
        val listener = WirelessTransportListener(
            onClientConnected = { _, _ -> },
            port = 0,
            credentialStore = store,
            tlsProvider = ::tlsProvider,
            deviceIdProvider = { "TX-V2" },
            onNewClientPaired = { paired.incrementAndGet() },
        )
        listener.start()
        try {
            val port = listener.boundPort
            val fp = listener.fingerprint

            // Rogue laptop: commits to a guess, gets the phone proof, "cracks" the code (we hand it
            // the real one), and tries to finish with it. The commitment doesn't open: refused,
            // and the code it cracked is already rotated.
            val shown = listener.currentPairToken()
            dial(port).use { s ->
                val nL = "rogue-nonce-0123456789"
                val reveal = randHex(32)
                val commit = PairingV2.commit("000000", nL, reveal)
                val hello = s.send(WirelessTransportListener.Companion.WireAuthRequest(op = PairingV2.OP_HELLO, clientId = "rogue", nonce = nL, commit = commit))
                assertEquals("ok", hello.status)
                assertEquals(PairingV2.proof(shown, "phone", nL, hello.nonce, fp, "rogue", commit), hello.proof)
                val fin = s.send(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = PairingV2.OP_FINISH, clientId = "rogue", clientSecret = "rogue-secret-0123456789",
                        reveal = reveal, proof = PairingV2.proof(shown, "laptop", nL, hello.nonce, fp, "rogue", commit),
                    ),
                )
                assertEquals("error", fin.status)
            }
            assertNull(store.getSecretHash("rogue"))
            assertNotEquals(shown, listener.currentPairToken())

            // Honest laptop with the current code.
            val code = listener.currentPairToken()
            dial(port).use { s ->
                val nL = "laptop-nonce-0123456789"
                val reveal = randHex(32)
                val commit = PairingV2.commit(code, nL, reveal)
                val hello = s.send(WirelessTransportListener.Companion.WireAuthRequest(op = PairingV2.OP_HELLO, clientId = "pc-v2", nonce = nL, commit = commit))
                assertEquals("ok", hello.status)
                assertEquals(PairingV2.proof(code, "phone", nL, hello.nonce, fp, "pc-v2", commit), hello.proof)
                val fin = s.send(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = PairingV2.OP_FINISH, clientId = "pc-v2", clientSecret = "laptop-secret-0123456789",
                        reveal = reveal, proof = PairingV2.proof(code, "laptop", nL, hello.nonce, fp, "pc-v2", commit),
                    ),
                )
                assertEquals("ok", fin.status)
                assertEquals("TX-V2", fin.deviceId)
            }
            assertEquals(WirelessTransportListener.sha256Hex("laptop-secret-0123456789"), store.getSecretHash("pc-v2"))
            assertEquals(1L, paired.get())
            assertNotEquals(code, listener.currentPairToken())

            listener.revokeClient("pc-v2")
            assertNull(store.getSecretHash("pc-v2"))

            // Closed window: no proof is revealed at all.
            listener.closePairingWindow()
            dial(port).use { s ->
                val hello = s.send(
                    WirelessTransportListener.Companion.WireAuthRequest(
                        op = PairingV2.OP_HELLO, clientId = "late", nonce = "late-nonce-0123456789", commit = "0".repeat(64),
                    ),
                )
                assertEquals("error", hello.status)
                assertEquals("", hello.proof)
            }
        } finally {
            listener.stop()
        }
    }
}
