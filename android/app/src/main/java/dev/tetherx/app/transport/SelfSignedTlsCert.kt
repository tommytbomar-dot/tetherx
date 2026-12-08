package dev.tetherx.app.transport

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.math.BigInteger
import java.nio.charset.StandardCharsets
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.PrivateKey
import java.security.SecureRandom
import java.security.Signature
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import javax.net.ssl.KeyManagerFactory
import javax.net.ssl.SSLContext
import javax.security.auth.x500.X500Principal

/**
 * Pure-Kotlin self-signed ECDSA P-256 X.509 v3 + isolated PKCS#12 keystore manager.
 *
 * Avoids AndroidKeyStore / KeyMint HAL `NONEwithECDSA` (`INCOMPATIBLE_DIGEST`) upcall failures
 * across Android 8-17 while keeping SPKI fingerprint stability across restarts.
 */
internal object SelfSignedTlsCert {

    private const val CERT_ALIAS = "tetherx_wireless"
    private val STORE_PASS = "tetherx".toCharArray()
    private val RNG = SecureRandom()

    fun loadOrCreatePkcs12Tls(storeFile: File): Pair<SSLContext, String> {
        loadExistingPkcs12(storeFile)?.let { return it }

        val pair = generateKeyPair()
        val cert = buildSelfSignedCertificate(pair)
        val ks = KeyStore.getInstance("PKCS12").apply {
            load(null, STORE_PASS)
            setKeyEntry(CERT_ALIAS, pair.private, STORE_PASS, arrayOf(cert))
        }
        writeKeystoreAtomically(ks, storeFile)
        return buildSslContext(ks) to WirelessTransportListener.spkiFingerprint(cert)
    }

    internal fun generateEphemeralTls(): Pair<SSLContext, String> {
        val pair = generateKeyPair()
        val cert = buildSelfSignedCertificate(pair)
        val ks = KeyStore.getInstance("PKCS12").apply {
            load(null, STORE_PASS)
            setKeyEntry(CERT_ALIAS, pair.private, STORE_PASS, arrayOf(cert))
        }
        return buildSslContext(ks) to WirelessTransportListener.spkiFingerprint(cert)
    }

    private fun loadExistingPkcs12(storeFile: File): Pair<SSLContext, String>? {
        if (!storeFile.exists() || storeFile.length() == 0L) return null
        return runCatching {
            val ks = KeyStore.getInstance("PKCS12")
            storeFile.inputStream().use { inp ->
                ks.load(inp, STORE_PASS)
            }
            val cert = ks.getCertificate(CERT_ALIAS) as? X509Certificate ?: return@runCatching null
            val key = ks.getKey(CERT_ALIAS, STORE_PASS) as? PrivateKey ?: return@runCatching null
            cert.checkValidity()
            require(key.algorithm.isNotEmpty())
            buildSslContext(ks) to WirelessTransportListener.spkiFingerprint(cert)
        }.getOrNull()
    }

    private fun buildSslContext(ks: KeyStore): SSLContext {
        val kmf = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm()).apply {
            init(ks, STORE_PASS)
        }
        return SSLContext.getInstance("TLS").apply {
            init(kmf.keyManagers, null, RNG)
        }
    }

    private fun writeKeystoreAtomically(ks: KeyStore, storeFile: File) {
        val parent = storeFile.parentFile
        if (parent != null && !parent.exists()) {
            parent.mkdirs()
        }
        val tmp = File(parent ?: File("."), ".${storeFile.name}.tmp-${System.nanoTime()}")
        try {
            FileOutputStream(tmp).use { out ->
                ks.store(out, STORE_PASS)
                out.fd.sync()
            }
            runCatching {
                tmp.setReadable(false, false)
                tmp.setReadable(true, true)
                tmp.setWritable(false, false)
                tmp.setWritable(true, true)
            }
            if (!tmp.renameTo(storeFile)) {
                storeFile.delete()
                check(tmp.renameTo(storeFile)) { "Failed to persist wireless TLS keystore" }
            }
        } finally {
            if (tmp.exists()) {
                tmp.delete()
            }
        }
    }

    private fun generateKeyPair(): KeyPair {
        val kpg = KeyPairGenerator.getInstance("EC")
        kpg.initialize(ECGenParameterSpec("secp256r1"), RNG)
        return kpg.generateKeyPair()
    }

    private fun buildSelfSignedCertificate(keyPair: KeyPair): X509Certificate {
        val nowMs = System.currentTimeMillis()
        val notBefore = Date(nowMs - 24L * 60L * 60L * 1000L)
        val notAfter = Date(nowMs + 10L * 365L * 24L * 60L * 60L * 1000L)
        val serial = BigInteger(63, RNG).let { if (it.signum() <= 0) BigInteger.ONE else it }
        val principal = X500Principal("CN=TetherX Wireless").encoded

        // RFC 5758 ecdsa-with-SHA256 (1.2.840.10045.4.3.2), no NULL parameter.
        val sigAlgId = derSequence(derOid(byteArrayOf(0x2A, 0x86.toByte(), 0x48, 0xCE.toByte(), 0x3D, 0x04, 0x03, 0x02)))

        val versionField = derExplicit(0, derInteger(BigInteger.valueOf(2)))
        val serialField = derInteger(serial)
        val validityField = derSequence(derUtcTime(notBefore), derUtcTime(notAfter))
        val spkiField = keyPair.public.encoded
        val extensionsField = derExplicit(3, buildV3Extensions())

        val tbsCert = derSequence(
            versionField,
            serialField,
            sigAlgId,
            principal,
            validityField,
            principal,
            spkiField,
            extensionsField,
        )

        val signer = Signature.getInstance("SHA256withECDSA")
        signer.initSign(keyPair.private, RNG)
        signer.update(tbsCert)
        val sigBytes = signer.sign()

        val fullCert = derSequence(
            tbsCert,
            sigAlgId,
            derBitString(sigBytes),
        )
        return fullCert.inputStream().use { inp ->
            CertificateFactory.getInstance("X.509").generateCertificate(inp) as X509Certificate
        }
    }

    private fun buildV3Extensions(): ByteArray {
        // BasicConstraints (2.5.29.19), critical=true, CA=false -> empty SEQUENCE 30 00
        val basicConstraints = derSequence(
            derOid(byteArrayOf(0x55, 0x1D, 0x13)),
            byteArrayOf(0x01, 0x01, 0xFF.toByte()),
            derOctetString(derSequence()),
        )
        // KeyUsage (2.5.29.15), critical=true, digitalSignature (bit 0) -> BIT STRING 03 02 07 80
        val keyUsage = derSequence(
            derOid(byteArrayOf(0x55, 0x1D, 0x0F)),
            byteArrayOf(0x01, 0x01, 0xFF.toByte()),
            derOctetString(byteArrayOf(0x03, 0x02, 0x07, 0x80.toByte())),
        )
        // ExtKeyUsage (2.5.29.37), id-kp-serverAuth (1.3.6.1.5.5.7.3.1)
        val eku = derSequence(
            derOid(byteArrayOf(0x55, 0x1D, 0x25)),
            derOctetString(
                derSequence(
                    derOid(byteArrayOf(0x2B, 0x06, 0x01, 0x05, 0x05, 0x07, 0x03, 0x01)),
                ),
            ),
        )
        return derSequence(basicConstraints, keyUsage, eku)
    }

    private fun derTag(tag: Int, content: ByteArray): ByteArray {
        val out = ByteArrayOutputStream(content.size + 6)
        out.write(tag)
        writeLength(out, content.size)
        out.write(content)
        return out.toByteArray()
    }

    private fun writeLength(out: ByteArrayOutputStream, len: Int) {
        when {
            len < 0x80 -> out.write(len)
            len <= 0xFF -> {
                out.write(0x81)
                out.write(len)
            }
            len <= 0xFFFF -> {
                out.write(0x82)
                out.write(len ushr 8)
                out.write(len and 0xFF)
            }
            else -> {
                out.write(0x83)
                out.write((len ushr 16) and 0xFF)
                out.write((len ushr 8) and 0xFF)
                out.write(len and 0xFF)
            }
        }
    }

    private fun derSequence(vararg elements: ByteArray): ByteArray {
        val inner = ByteArrayOutputStream()
        for (el in elements) inner.write(el)
        return derTag(0x30, inner.toByteArray())
    }

    private fun derExplicit(tagNo: Int, inner: ByteArray): ByteArray =
        derTag(0xA0 or (tagNo and 0x1F), inner)

    private fun derInteger(value: BigInteger): ByteArray =
        derTag(0x02, value.toByteArray())

    private fun derOid(encodedOidBytes: ByteArray): ByteArray =
        derTag(0x06, encodedOidBytes)

    private fun derOctetString(value: ByteArray): ByteArray =
        derTag(0x04, value)

    private fun derBitString(value: ByteArray): ByteArray {
        val content = ByteArray(value.size + 1)
        content[0] = 0x00
        System.arraycopy(value, 0, content, 1, value.size)
        return derTag(0x03, content)
    }

    private fun derUtcTime(date: Date): ByteArray {
        val fmt = SimpleDateFormat("yyMMddHHmmss'Z'", Locale.US).apply {
            timeZone = TimeZone.getTimeZone("UTC")
        }
        return derTag(0x17, fmt.format(date).toByteArray(StandardCharsets.US_ASCII))
    }
}
