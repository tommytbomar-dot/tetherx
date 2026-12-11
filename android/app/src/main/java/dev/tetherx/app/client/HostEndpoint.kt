package dev.tetherx.app.client

import java.util.Locale

/**
 * SOCKS5 endpoint of the TetherX host phone. [host] is either a normalized dotted IPv4 literal
 * or a lowercase DNS host name; [port] is 1..65535. Build one with [parse] so both are validated.
 */
data class HostEndpoint(val host: String, val port: Int) {

    /** The IPv4 address as an unsigned 32-bit value in an Int, or null for a host name. */
    val ipv4: Int? get() = Ipv4.parse(host)

    /** `host:port`, as shown in the UI and stored in prefs. */
    fun display(): String = "$host:$port"

    companion object {
        const val DEFAULT_HOST = "192.168.49.1"
        const val DEFAULT_PORT = 1081
        val DEFAULT = HostEndpoint(DEFAULT_HOST, DEFAULT_PORT)

        private const val MAX_NAME_LENGTH = 253
        private const val MAX_LABEL_LENGTH = 63

        /**
         * Validates the host address field. Accepts `192.168.49.1`, `192.168.49.1:1081`,
         * `tetherx.lan:1081` and an optional `socks5://` / `socks5h://` prefix. Blank input means
         * [DEFAULT]. IPv6 is rejected: the Wi-Fi Direct group is IPv4-only and the route logic
         * that keeps the host's LAN outside the tunnel is IPv4-only.
         */
        fun parse(input: String): HostParseResult {
            var s = input.trim()
            if (s.isEmpty()) return HostParseResult.Valid(DEFAULT)
            val lower = s.lowercase(Locale.US)
            for (scheme in listOf("socks5h://", "socks5://")) {
                if (lower.startsWith(scheme)) {
                    s = s.substring(scheme.length)
                    break
                }
            }
            if (s.contains("://")) return invalid("Enter just the address and port, like 192.168.49.1:1081")
            if (s.endsWith("/")) s = s.dropLast(1)
            if (s.isEmpty()) return invalid("Enter the host phone's address")
            if (s.any { it.isWhitespace() || it.isISOControl() }) return invalid("The address can't contain spaces")
            if (s.startsWith("[") || s.count { it == ':' } > 1) {
                return invalid("IPv6 isn't supported. Use the host's IPv4 address, like 192.168.49.1")
            }

            val hostPart = s.substringBefore(':')
            val portPart = if (s.contains(':')) s.substringAfter(':') else null
            val port = when {
                portPart == null -> DEFAULT_PORT
                portPart.isEmpty() -> return invalid("Add the port after ':', like :1081")
                else -> parsePort(portPart) ?: return invalid("Port must be a number from 1 to 65535")
            }
            if (hostPart.isEmpty()) return invalid("Enter the host phone's address")

            // Anything made only of digits and dots must be a real IPv4 address, so a typo like
            // 192.168.49 or 192.168.49.300 is reported instead of being treated as a name.
            if (hostPart.all { it.isDigit() || it == '.' }) {
                val ip = Ipv4.parse(hostPart) ?: return invalid("Not a valid IPv4 address")
                ipv4Problem(ip)?.let { return invalid(it) }
                return HostParseResult.Valid(HostEndpoint(Ipv4.format(ip), port))
            }

            val name = hostPart.lowercase(Locale.US).removeSuffix(".")
            if (!isValidHostName(name)) return invalid("Enter an IP address like 192.168.49.1, or a host name")
            return HostParseResult.Valid(HostEndpoint(name, port))
        }

        fun parsePort(text: String): Int? {
            if (text.isEmpty() || text.length > 5 || !text.all { it in '0'..'9' }) return null
            val p = text.toInt()
            return if (p in 1..65535) p else null
        }

        private fun ipv4Problem(ip: Int): String? {
            val first = ip ushr 24
            return when {
                first == 0 -> "That address can't be a host"
                first >= 224 -> "That's a multicast or reserved address, not a host"
                ClientTunnel.RESERVED_TUN_RANGE.contains(ip) -> "That range is used inside the tunnel; pick another address"
                else -> null
            }
        }

        private fun isValidHostName(name: String): Boolean {
            if (name.isEmpty() || name.length > MAX_NAME_LENGTH) return false
            val labels = name.split('.')
            if (labels.any { it.isEmpty() || it.length > MAX_LABEL_LENGTH }) return false
            if (labels.any { label -> !label.all { it in 'a'..'z' || it in '0'..'9' || it == '-' } }) return false
            if (labels.any { it.startsWith('-') || it.endsWith('-') }) return false
            // A purely numeric last label is never a valid name (RFC 3696 section 2).
            return !labels.last().all { it.isDigit() }
        }

        private fun invalid(message: String) = HostParseResult.Invalid(message)
    }
}

sealed interface HostParseResult {
    data class Valid(val endpoint: HostEndpoint) : HostParseResult
    data class Invalid(val message: String) : HostParseResult
}

/** IPv4 helpers on an unsigned 32-bit address stored in an Int. */
object Ipv4 {
    /** Strict dotted quad (4 parts of 1..3 digits, each 0..255), or null. */
    fun parse(text: String): Int? {
        val parts = text.split('.')
        if (parts.size != 4) return null
        var value = 0
        for (part in parts) {
            if (part.isEmpty() || part.length > 3 || !part.all { it in '0'..'9' }) return null
            val octet = part.toInt()
            if (octet > 255) return null
            value = (value shl 8) or octet
        }
        return value
    }

    /** A 4-byte network-order address, or null for any other length. */
    fun fromBytes(bytes: ByteArray): Int? {
        if (bytes.size != 4) return null
        return ((bytes[0].toInt() and 0xFF) shl 24) or ((bytes[1].toInt() and 0xFF) shl 16) or
            ((bytes[2].toInt() and 0xFF) shl 8) or (bytes[3].toInt() and 0xFF)
    }

    fun format(ip: Int): String =
        "${(ip ushr 24) and 0xFF}.${(ip ushr 16) and 0xFF}.${(ip ushr 8) and 0xFF}.${ip and 0xFF}"
}

/** An IPv4 network prefix. [address] is masked to [prefixLength] on construction. */
class Ipv4Prefix(address: Int, val prefixLength: Int) {
    init {
        require(prefixLength in 0..32) { "bad prefix length $prefixLength" }
    }

    val address: Int = address and mask(prefixLength)

    fun contains(ip: Int): Boolean = (ip and mask(prefixLength)) == address

    fun addressString(): String = Ipv4.format(address)

    override fun equals(other: Any?): Boolean =
        other is Ipv4Prefix && other.address == address && other.prefixLength == prefixLength

    override fun hashCode(): Int = 31 * address + prefixLength

    override fun toString(): String = "${addressString()}/$prefixLength"

    companion object {
        fun mask(prefixLength: Int): Int = if (prefixLength == 0) 0 else (-1 shl (32 - prefixLength))

        fun parse(cidr: String): Ipv4Prefix? {
            val ip = Ipv4.parse(cidr.substringBefore('/')) ?: return null
            val len = cidr.substringAfter('/', "").toIntOrNull() ?: return null
            if (len !in 0..32) return null
            return Ipv4Prefix(ip, len)
        }
    }
}
