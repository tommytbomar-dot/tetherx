package dev.tetherx.app.client

import java.io.IOException
import java.io.InputStream
import java.net.ConnectException
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.NoRouteToHostException
import java.net.Socket
import java.net.SocketTimeoutException
import java.net.UnknownHostException

/**
 * Checks that the host answers as a SOCKS5 server without a password: TCP connect, send the
 * greeting `05 01 00`, expect `05 00`, then close. Blocking (each step bounded by [timeoutMs],
 * except name resolution); call it only from the service's probe thread.
 */
object SocksProbe {
    const val DEFAULT_TIMEOUT_MS = 3_000

    sealed interface Result {
        data object Ok : Result
        data class Failed(val reason: String) : Result
    }

    fun probe(
        endpoint: HostEndpoint,
        timeoutMs: Int = DEFAULT_TIMEOUT_MS,
        socketFactory: () -> Socket = { Socket() },
    ): Result {
        val address = try {
            InetAddress.getByName(endpoint.host) // IP literals never touch DNS.
        } catch (_: UnknownHostException) {
            return Result.Failed("can't look up ${endpoint.host}")
        } catch (_: SecurityException) {
            return Result.Failed("network access denied")
        }
        return try {
            socketFactory().use { s ->
                s.soTimeout = timeoutMs
                s.tcpNoDelay = true
                s.connect(InetSocketAddress(address, endpoint.port), timeoutMs)
                s.getOutputStream().apply {
                    write(GREETING)
                    flush()
                }
                interpretGreetingReply(readUpTo(s.getInputStream(), 2))
            }
        } catch (_: SocketTimeoutException) {
            Result.Failed("no answer")
        } catch (_: NoRouteToHostException) {
            Result.Failed(NOT_ON_NETWORK)
        } catch (e: ConnectException) {
            Result.Failed(describeConnectFailure(e.message))
        } catch (e: IOException) {
            Result.Failed(e.message?.takeIf { it.isNotBlank() }?.take(80) ?: "network error")
        } catch (_: SecurityException) {
            Result.Failed("network access denied")
        }
    }

    /** Pure: maps the server's reply to the no-auth greeting. */
    fun interpretGreetingReply(reply: ByteArray): Result = when {
        reply.size < 2 -> Result.Failed("host closed the connection")
        reply[0].toInt() != 0x05 -> Result.Failed("not a SOCKS5 server")
        (reply[1].toInt() and 0xFF) == 0x00 -> Result.Ok
        (reply[1].toInt() and 0xFF) == 0xFF -> Result.Failed("host requires a password")
        else -> Result.Failed("host wants an unsupported login method")
    }

    /** Pure: Android reports refused and unreachable connects as ConnectException with an errno name. */
    fun describeConnectFailure(message: String?): String {
        val m = message.orEmpty()
        return when {
            m.contains("ENETUNREACH") || m.contains("EHOSTUNREACH") || m.contains("unreachable", ignoreCase = true) ->
                NOT_ON_NETWORK
            else -> "connection refused; is sharing on?"
        }
    }

    private const val NOT_ON_NETWORK = "not on its network; join the host's Wi-Fi first"

    private val GREETING = byteArrayOf(0x05, 0x01, 0x00)

    private fun readUpTo(input: InputStream, n: Int): ByteArray {
        val buf = ByteArray(n)
        var read = 0
        while (read < n) {
            val r = input.read(buf, read, n - read)
            if (r < 0) break
            read += r
        }
        return buf.copyOf(read)
    }
}
