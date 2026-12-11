package dev.tetherx.app.diag

import java.security.MessageDigest

/**
 * Scrubs text before it is logged or shared: URLs are dropped, MAC and IP addresses become
 * short salted hashes (stable per install, so one device keeps one id across a report).
 * The hotspot's own gateway 192.168.49.1 and loopback/unspecified addresses stay readable.
 *
 * Order matters: URLs first (they embed hosts/IPs), then MACs, then IPv4 (so an IPv4-mapped
 * IPv6 like ::ffff:10.0.0.5 can't leak its tail), then IPv6.
 */
class Redactor(private val salt: String) {

    fun redact(text: String): String {
        if (text.isEmpty()) return text
        var s = URL_RE.replace(text, "<url>")
        s = MAC_RE.replace(s) { m -> "mac#" + hash(m.value.lowercase().replace('-', ':')) }
        s = IPV4_RE.replace(s) { m -> if (m.value in KEEP) m.value else "ip#" + hash(m.value) }
        s = IPV6_CANDIDATE_RE.replace(s) { m ->
            val v = m.value
            val core = v.substringBefore('%')
            when {
                !looksLikeIpv6(core) -> v
                core.lowercase() in KEEP -> v
                else -> "ip6#" + hash(core.lowercase())
            }
        }
        return s
    }

    fun hash(value: String): String {
        val digest = MessageDigest.getInstance("SHA-256").digest((salt + "|" + value).toByteArray(Charsets.UTF_8))
        val sb = StringBuilder(8)
        for (i in 0 until 4) {
            val b = digest[i].toInt() and 0xFF
            sb.append(HEX[b ushr 4]).append(HEX[b and 0xF])
        }
        return sb.toString()
    }

    companion object {
        private val HEX = "0123456789abcdef".toCharArray()

        /** Addresses that identify nobody. */
        val KEEP = setOf("192.168.49.1", "127.0.0.1", "0.0.0.0", "::1", "::")

        private val URL_RE = Regex("""(?i)\b[a-z][a-z0-9+.\-]{1,15}://[^\s"'<>]+""")
        private val MAC_RE = Regex("""(?<![0-9A-Fa-f:\-])[0-9A-Fa-f]{2}(?:([:\-])[0-9A-Fa-f]{2})(?:\1[0-9A-Fa-f]{2}){4}(?![0-9A-Fa-f:\-])""")
        private const val OCTET = """(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)"""
        private val IPV4_RE = Regex("""(?<![\w.])$OCTET\.$OCTET\.$OCTET\.$OCTET(?!\w|\.\d)""")
        private val IPV6_CANDIDATE_RE = Regex("""(?<![\w:#])[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:%[\w.\-]+)?(?![\w:])""")

        /** Rejects clock times (14:02:33), Kotlin refs (Foo::bar) and MAC-like runs. */
        internal fun looksLikeIpv6(core: String): Boolean {
            val colons = core.count { it == ':' }
            if (colons < 2 || colons > 7 || core.contains(":::")) return false
            val groups = core.split(':')
            if (groups.any { it.length > 4 }) return false
            val nonEmpty = groups.count { it.isNotEmpty() }
            if (nonEmpty == 0) return false
            return if (core.contains("::")) nonEmpty <= 7 else groups.size == 8
        }
    }
}
