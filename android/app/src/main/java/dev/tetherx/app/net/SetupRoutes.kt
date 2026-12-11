package dev.tetherx.app.net

import java.io.File
import java.io.FileInputStream
import java.io.IOException
import java.io.OutputStream
import java.net.URI
import java.nio.charset.StandardCharsets
import java.util.Locale

/**
 * One finished HTTP response for a setup route: a small in-memory body, or a file streamed
 * in [STREAM_BUFFER_BYTES] chunks (the APK). Always `Connection: close`.
 */
class SetupResponse private constructor(
    val status: Int,
    val reason: String,
    val contentType: String,
    val headers: List<Pair<String, String>>,
    private val body: ByteArray?,
    private val file: File?,
) {
    companion object {
        /** Read size for file bodies; one buffer per download, never the whole file. */
        const val STREAM_BUFFER_BYTES = 32 * 1024

        fun bytes(
            contentType: String,
            body: ByteArray,
            headers: List<Pair<String, String>> = emptyList(),
            status: Int = 200,
            reason: String = "OK",
        ) = SetupResponse(status, reason, contentType, headers, body, null)

        fun text(
            contentType: String,
            body: String,
            headers: List<Pair<String, String>> = emptyList(),
            status: Int = 200,
            reason: String = "OK",
        ) = bytes(contentType, body.toByteArray(StandardCharsets.UTF_8), headers, status, reason)

        fun file(contentType: String, file: File, headers: List<Pair<String, String>> = emptyList()) =
            SetupResponse(200, "OK", contentType, headers, null, file)
    }

    fun header(name: String): String? = headers.firstOrNull { it.first.equals(name, ignoreCase = true) }?.second

    /** In-memory body, or null for a streamed file. */
    fun bodyBytes(): ByteArray? = body

    /**
     * Writes status line, headers and (unless [headOnly]) the body. A file that can't be
     * opened becomes a 404. A file body is cut at the length announced in Content-Length.
     */
    fun writeTo(out: OutputStream, headOnly: Boolean = false) {
        val f = file
        if (f == null) {
            val b = body ?: ByteArray(0)
            out.write(head(status, reason, contentType, b.size.toLong(), headers))
            if (!headOnly) out.write(b)
            out.flush()
            return
        }
        val input = try {
            FileInputStream(f)
        } catch (_: IOException) {
            SetupRoutes.notFound("The download isn't available on this phone.\n").writeTo(out, headOnly)
            return
        }
        input.use { stream ->
            val length = stream.channel.size()
            out.write(head(status, reason, contentType, length, headers))
            if (!headOnly) {
                val buf = ByteArray(STREAM_BUFFER_BYTES)
                var remaining = length
                while (remaining > 0) {
                    val n = stream.read(buf, 0, minOf(buf.size.toLong(), remaining).toInt())
                    if (n < 0) break
                    out.write(buf, 0, n)
                    remaining -= n
                }
            }
            out.flush()
        }
    }

    private fun head(
        status: Int,
        reason: String,
        contentType: String,
        length: Long,
        extra: List<Pair<String, String>>,
    ): ByteArray = buildString {
        append("HTTP/1.1 ").append(status).append(' ').append(reason).append("\r\n")
        append("Content-Type: ").append(contentType).append("\r\n")
        append("Content-Length: ").append(length).append("\r\n")
        append("X-Content-Type-Options: nosniff\r\n")
        for ((k, v) in extra) append(k).append(": ").append(v).append("\r\n")
        append("Connection: close\r\n\r\n")
    }.toByteArray(StandardCharsets.US_ASCII)
}

/**
 * Routes for the one-tap setup page, served by [StandaloneProxyServer] on its HTTP port.
 * [route] returns null for anything that isn't a setup route, so the proxy carries on.
 */
object SetupRoutes {
    const val MIME_HTML = "text/html; charset=utf-8"
    const val MIME_TEXT = "text/plain; charset=utf-8"
    const val MIME_PAC = "application/x-ns-proxy-autoconfig; charset=utf-8"
    const val MIME_MOBILECONFIG = "application/x-apple-aspen-config"
    const val MIME_APK = "application/vnd.android.package-archive"
    const val MIME_DOWNLOAD = "application/octet-stream"

    // Pages and profiles hold the Wi-Fi passphrase or live details: never cache them.
    private val NO_STORE = "Cache-Control" to "no-store"

    private fun attachment(name: String) = "Content-Disposition" to "attachment; filename=\"$name\""

    internal fun notFound(message: String) =
        SetupResponse.text(MIME_TEXT, message, listOf(NO_STORE), status = 404, reason = "Not Found")

    /**
     * The path (query removed) of a request this server answers itself: an origin-form
     * target such as `/setup`, or an absolute-form one naming this server, such as
     * `http://192.168.49.1:8282/tetherx.apk` from a device whose proxy is already set to the
     * phone. Returns null for requests to be proxied elsewhere. [isSelfHost] is consulted
     * only when the port matches.
     */
    fun localPath(target: String, selfPort: Int, isSelfHost: (String) -> Boolean): String? {
        if (target.startsWith("/")) return target.substringBefore('?')
        if (!target.startsWith("http://", ignoreCase = true)) return null
        val uri = runCatching { URI(target) }.getOrNull() ?: return null
        val host = uri.host ?: return null
        val port = if (uri.port == -1) 80 else uri.port
        if (port != selfPort || !isSelfHost(host.lowercase(Locale.US))) return null
        return uri.rawPath?.ifEmpty { null } ?: "/"
    }

    /**
     * Answers GET/HEAD for a setup [path], or returns null if [path] isn't one. [network]
     * and [apkFile] are only called for routes that need them.
     */
    fun route(
        method: String,
        path: String,
        userAgent: String?,
        network: () -> SetupNetwork,
        apkFile: () -> File?,
    ): SetupResponse? {
        if (method != "GET" && method != "HEAD") return null
        return when (path) {
            "/", SetupProfiles.PATH_SETUP, "${SetupProfiles.PATH_SETUP}/" -> SetupResponse.text(
                MIME_HTML,
                SetupPages.buildSetupPage(network(), SetupProfiles.detectOs(userAgent)),
                listOf(NO_STORE),
            )
            SetupProfiles.PATH_MOBILECONFIG -> {
                val net = network()
                // No passphrase = not ready, or withheld from this requester (loopback / foreign Host).
                if (!net.ready || net.passphrase.isBlank()) {
                    SetupResponse.text(
                        MIME_TEXT,
                        "The phone's Wi-Fi isn't ready yet. Try again in a few seconds.\n",
                        listOf(NO_STORE),
                        status = 503,
                        reason = "Service Unavailable",
                    )
                } else {
                    SetupResponse.text(
                        MIME_MOBILECONFIG,
                        SetupProfiles.buildMobileConfig(net),
                        listOf(attachment("TetherX.mobileconfig"), NO_STORE),
                    )
                }
            }
            SetupProfiles.PATH_APPLE_PAC -> SetupResponse.text(MIME_PAC, SetupProfiles.buildApplePac(network()))
            SetupProfiles.PATH_WINDOWS_TXT -> SetupResponse.text(
                MIME_TEXT,
                SetupProfiles.buildWindowsHelpText(network()),
                listOf(NO_STORE),
            )
            SetupProfiles.PATH_WINDOWS_CMD -> SetupResponse.text(
                MIME_DOWNLOAD,
                SetupProfiles.buildWindowsCmd(network(), enable = true),
                listOf(attachment("tetherx-windows.cmd"), NO_STORE),
            )
            SetupProfiles.PATH_WINDOWS_UNDO_CMD -> SetupResponse.text(
                MIME_DOWNLOAD,
                SetupProfiles.buildWindowsCmd(network(), enable = false),
                listOf(attachment("tetherx-windows-undo.cmd"), NO_STORE),
            )
            SetupProfiles.PATH_LINUX -> SetupResponse.text(
                MIME_TEXT,
                SetupProfiles.buildLinuxScript(network()),
                listOf(NO_STORE),
            )
            SetupProfiles.PATH_TV, "${SetupProfiles.PATH_TV}/" -> SetupResponse.text(
                MIME_HTML,
                SetupPages.buildTvPage(network()),
                listOf(NO_STORE),
            )
            SetupProfiles.PATH_APK -> {
                val apk = runCatching { apkFile() }.getOrNull()
                if (apk == null || !apk.isFile) {
                    notFound("This phone can't share its TetherX installer (it was installed as split APKs or isn't readable).\n")
                } else {
                    SetupResponse.file(MIME_APK, apk, listOf(attachment("TetherX.apk")))
                }
            }
            else -> null
        }
    }
}
