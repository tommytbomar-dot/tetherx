package dev.tetherx.app.transport

import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.security.SecureRandom
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

/**
 * Gate for 6-digit code pairing: a code is only accepted inside a pairing window (opened when
 * the code is shown, closed after [windowMs]), one attempt runs at a time, every attempt that
 * does not complete rotates the code (so anything an attacker derived from it is dead), and
 * [maxFailures] failures lock pairing for [baseLockoutMs], doubling per lockout.
 * Pure logic with an injectable clock, so it is unit-tested without Android.
 */
class PairingGuard(
    private val clock: () -> Long = System::currentTimeMillis,
    private val newCode: () -> String = ::randomPairCode,
    val windowMs: Long = WINDOW_MS,
    val maxFailures: Int = MAX_FAILURES,
    val baseLockoutMs: Long = BASE_LOCKOUT_MS,
) {
    enum class Refusal(val message: String) {
        CLOSED("pairing closed: open TetherX on the phone for a new pairing code"),
        LOCKED("pairing locked after failed attempts: try again later"),
        BUSY("another pairing attempt is in progress"),
    }

    /** One in-flight pairing attempt, holding the code it must be checked against. */
    class Attempt internal constructor(val code: String)

    sealed interface Begin {
        data class Ok(val attempt: Attempt) : Begin
        data class Refused(val why: Refusal) : Begin
    }

    private var code: String = newCode()
    private var windowUntil = 0L
    private var lockedUntil = 0L
    private var failures = 0
    private var lockouts = 0
    private var inFlight: Attempt? = null

    /** Opens (or restarts) the pairing window with a fresh code. Does not lift a lockout. */
    @Synchronized
    fun openWindow() {
        code = newCode()
        windowUntil = clock() + windowMs
    }

    @Synchronized
    fun closeWindow() {
        windowUntil = 0L
        code = newCode()
    }

    /** The code to show, or "" while the window is closed/expired or pairing is locked. */
    @Synchronized
    fun currentCode(): String {
        val now = clock()
        return if (now < windowUntil && now >= lockedUntil) code else ""
    }

    /** Epoch ms when the window closes (0 when closed). */
    @Synchronized
    fun windowEndsAt(): Long = if (clock() < windowUntil) windowUntil else 0L

    /** Epoch ms when a lockout ends (0 when not locked). */
    @Synchronized
    fun lockedUntilMs(): Long = if (clock() < lockedUntil) lockedUntil else 0L

    @Synchronized
    fun begin(): Begin {
        val now = clock()
        if (now >= windowUntil) return Begin.Refused(Refusal.CLOSED)
        if (now < lockedUntil) return Begin.Refused(Refusal.LOCKED)
        if (inFlight != null) return Begin.Refused(Refusal.BUSY)
        return Attempt(code).also { inFlight = it }.let { Begin.Ok(it) }
    }

    /**
     * Ends [attempt]. Success or not, the code rotates; failures count toward a lockout.
     * Idempotent: only the first call for the in-flight attempt has an effect.
     */
    @Synchronized
    fun finish(attempt: Attempt, success: Boolean) {
        if (inFlight !== attempt) return
        inFlight = null
        code = newCode()
        if (success) {
            failures = 0
            lockouts = 0
            return
        }
        failures++
        if (failures >= maxFailures) {
            failures = 0
            val shift = lockouts.coerceAtMost(MAX_LOCKOUT_DOUBLINGS)
            lockedUntil = clock() + (baseLockoutMs shl shift)
            lockouts++
        }
    }

    companion object {
        const val WINDOW_MS = 5 * 60_000L
        const val MAX_FAILURES = 5
        const val BASE_LOCKOUT_MS = 10 * 60_000L
        const val MAX_LOCKOUT_DOUBLINGS = 6

        private val rng = SecureRandom()

        fun randomPairCode(): String = (rng.nextInt(900_000) + 100_000).toString()
    }
}

/**
 * Pairing v2 crypto (mirror of internal/transport/wireless/pairv2.go; golden vectors shared
 * by PairingV2Test and pairv2_test.go). The code is never sent: the laptop commits to it,
 * the phone proves it first, then the laptop opens its commitment and proves it.
 */
object PairingV2 {
    const val OP_HELLO = "pair2_hello"
    const val OP_FINISH = "pair2_finish"
    private const val LABEL = "tx-pair-v2"

    fun commit(code: String, nonceL: String, revealHex: String): String =
        hex(MessageDigest.getInstance("SHA-256").digest("$LABEL|commit|$nonceL|$revealHex|$code".utf8()))

    fun proof(
        code: String,
        role: String,
        nonceL: String,
        nonceP: String,
        phoneFp: String,
        clientId: String,
        commit: String,
    ): String {
        val mac = Mac.getInstance("HmacSHA256").apply { init(SecretKeySpec(code.utf8(), "HmacSHA256")) }
        return hex(mac.doFinal("$LABEL|$role|$nonceL|$nonceP|$phoneFp|$clientId|$commit".utf8()))
    }

    /** True if the laptop's finish opens its hello commitment to [code] and proves the transcript. */
    fun verifyLaptop(
        code: String,
        nonceL: String,
        nonceP: String,
        phoneFp: String,
        clientId: String,
        commit: String,
        revealHex: String,
        laptopProof: String,
    ): Boolean {
        if (revealHex.length != 64 || commit.length != 64) return false
        val opens = eq(commit(code, nonceL, revealHex), commit.lowercase())
        val proves = eq(proof(code, "laptop", nonceL, nonceP, phoneFp, clientId, commit), laptopProof.lowercase())
        return opens and proves
    }

    private fun eq(a: String, b: String) = MessageDigest.isEqual(a.utf8(), b.utf8())
    private fun String.utf8() = toByteArray(StandardCharsets.UTF_8)
    private fun hex(b: ByteArray) = b.joinToString("") { "%02x".format(it) }
}
