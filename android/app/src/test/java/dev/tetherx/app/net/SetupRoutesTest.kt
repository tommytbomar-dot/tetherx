package dev.tetherx.app.net

import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.File
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.charset.StandardCharsets
import java.util.concurrent.atomic.AtomicInteger
import kotlin.random.Random

class SetupRoutesTest {
    private val net = SetupNetwork("DIRECT-ab-TetherX", "s3cretPass", "192.168.49.1", 8282, 1081)
    private val tempFiles = ArrayList<File>()
    private var proxy: StandaloneProxyServer? = null

    @After
    fun tearDown() {
        proxy?.stop()
        tempFiles.forEach { it.delete() }
    }

    private fun tempApk(size: Int): Pair<File, ByteArray> {
        val bytes = Random(42).nextBytes(size)
        val f = File.createTempFile("tetherx-test", ".apk").also { tempFiles += it }
        f.writeBytes(bytes)
        return f to bytes
    }

    private fun route(path: String, method: String = "GET", ua: String? = null, apk: File? = null) =
        SetupRoutes.route(method, path, ua, { net }, { apk })

    /** Splits a raw HTTP/1.1 response into status line, headers (lower-case names) and body. */
    private class Http(raw: ByteArray) {
        val status: String
        val headers: Map<String, String>
        val body: ByteArray

        init {
            val text = String(raw, StandardCharsets.ISO_8859_1)
            val end = text.indexOf("\r\n\r\n")
            require(end > 0) { "no header end in: $text" }
            val lines = text.substring(0, end).split("\r\n")
            status = lines[0]
            headers = lines.drop(1).associate { l ->
                l.substringBefore(':').trim().lowercase() to l.substringAfter(':').trim()
            }
            body = raw.copyOfRange(end + 4, raw.size)
        }

        val bodyText: String get() = String(body, StandardCharsets.UTF_8)
    }

    private fun render(reply: SetupResponse, headOnly: Boolean = false): Http =
        Http(ByteArrayOutputStream().also { reply.writeTo(it, headOnly) }.toByteArray())

    // ------------------------------------------------------------ routing table

    @Test
    fun routesHaveRightContentTypesAndHeaders() {
        val expected = mapOf(
            "/" to SetupRoutes.MIME_HTML,
            "/setup" to SetupRoutes.MIME_HTML,
            "/setup/" to SetupRoutes.MIME_HTML,
            "/tv" to SetupRoutes.MIME_HTML,
            "/tetherx.mobileconfig" to "application/x-apple-aspen-config",
            "/proxy-apple.pac" to "application/x-ns-proxy-autoconfig; charset=utf-8",
            "/windows.ps1.txt" to SetupRoutes.MIME_TEXT,
            "/tetherx-windows.cmd" to "application/octet-stream",
            "/tetherx-windows-undo.cmd" to "application/octet-stream",
            "/linux.sh" to SetupRoutes.MIME_TEXT,
        )
        for ((path, type) in expected) {
            val reply = assertNotNullAndGet(route(path), path)
            val http = render(reply)
            assertEquals(path, "HTTP/1.1 200 OK", http.status)
            assertEquals(path, type, http.headers["content-type"])
            assertEquals(path, http.body.size.toString(), http.headers["content-length"])
            assertEquals(path, "close", http.headers["connection"])
            assertEquals(path, "nosniff", http.headers["x-content-type-options"])
        }
        fun disposition(path: String) = render(route(path)!!).headers["content-disposition"]
        assertEquals("attachment; filename=\"TetherX.mobileconfig\"", disposition("/tetherx.mobileconfig"))
        assertEquals("attachment; filename=\"tetherx-windows.cmd\"", disposition("/tetherx-windows.cmd"))
        assertEquals("attachment; filename=\"tetherx-windows-undo.cmd\"", disposition("/tetherx-windows-undo.cmd"))
        assertNull(disposition("/linux.sh"))
        assertNull(disposition("/windows.ps1.txt"))
        // Anything holding the passphrase is never cached.
        assertEquals("no-store", render(route("/tetherx.mobileconfig")!!).headers["cache-control"])
        assertEquals("no-store", render(route("/setup")!!).headers["cache-control"])
        assertTrue(render(route("/tetherx.mobileconfig")!!).bodyText.contains("<string>s3cretPass</string>"))
        assertTrue(render(route("/linux.sh")!!).bodyText.startsWith("#!/bin/sh\n"))
        assertTrue(render(route("/tetherx-windows.cmd")!!).bodyText.startsWith("@echo off\r\n"))
    }

    private fun <T> assertNotNullAndGet(v: T?, msg: String): T {
        assertNotNull(msg, v)
        return v!!
    }

    @Test
    fun nonSetupRequestsFallThrough() {
        assertNull(route("/proxy.pac"))
        assertNull(route("/wpad.dat"))
        assertNull(route("/status"))
        assertNull(route("/nope"))
        assertNull(route("/setup", method = "POST"))
        assertNull(route("http://example.com/setup"))
        val head = render(route("/setup", method = "HEAD")!!, headOnly = true)
        assertEquals("HTTP/1.1 200 OK", head.status)
        assertEquals(0, head.body.size)
        assertTrue(head.headers.getValue("content-length").toInt() > 1000)
    }

    @Test
    fun setupPageDetectsOsFromUserAgent() {
        val ua = "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
        val page = render(route("/setup", ua = ua)!!).bodyText
        assertTrue(page.startsWith("<details id=\"chromeos\" open>", page.indexOf("<details id=\"")))
        assertTrue(page.contains("data-os=\"chromeos\""))
    }

    @Test
    fun mobileConfigIs503UntilTheGroupHasAName() {
        val notReady = SetupRoutes.route("GET", "/tetherx.mobileconfig", null, { net.copy(ssid = "") }, { null })!!
        val http = render(notReady)
        assertTrue(http.status, http.status.startsWith("HTTP/1.1 503"))
        assertEquals(SetupRoutes.MIME_TEXT, http.headers["content-type"])
    }

    @Test
    fun providersAreOnlyCalledWhenNeeded() {
        val netCalls = AtomicInteger()
        val apkCalls = AtomicInteger()
        val netFn = { netCalls.incrementAndGet(); net }
        val apkFn = { apkCalls.incrementAndGet(); null }
        assertNull(SetupRoutes.route("GET", "/other", null, netFn, apkFn))
        assertNull(SetupRoutes.route("CONNECT", "/setup", null, netFn, apkFn))
        assertEquals(0, netCalls.get())
        SetupRoutes.route("GET", "/setup", null, netFn, apkFn)
        assertEquals(1, netCalls.get())
        assertEquals(0, apkCalls.get())
    }

    @Test
    fun localPathRecognizesOnlyThisServer() {
        val self = { h: String -> h == "192.168.49.1" }
        assertEquals("/setup", SetupRoutes.localPath("/setup?x=1", 8282, self))
        assertEquals("/", SetupRoutes.localPath("/", 8282, self))
        assertEquals("/tetherx.apk", SetupRoutes.localPath("http://192.168.49.1:8282/tetherx.apk", 8282, self))
        assertEquals("/tv", SetupRoutes.localPath("HTTP://192.168.49.1:8282/tv?a=b", 8282, self))
        assertEquals("/", SetupRoutes.localPath("http://192.168.49.1:8282", 8282, self))
        assertNull(SetupRoutes.localPath("http://192.168.49.1/setup", 8282, self)) // port 80
        assertNull(SetupRoutes.localPath("http://192.168.49.1:9999/setup", 8282, self))
        assertNull(SetupRoutes.localPath("http://example.com:8282/setup", 8282, self))
        assertNull(SetupRoutes.localPath("https://192.168.49.1:8282/setup", 8282, self))
        assertNull(SetupRoutes.localPath("example.com:443", 8282, self))
        assertNull(SetupRoutes.localPath("http://bad host:8282/", 8282, self))
        var asked = false
        SetupRoutes.localPath("http://example.com/", 8282) { asked = true; false }
        assertFalse("host check only when the port matches", asked)
    }

    // ------------------------------------------------------------ APK streaming

    @Test
    fun apkStreamsFromFileInChunks() {
        val (file, bytes) = tempApk(SetupResponse.STREAM_BUFFER_BYTES * 3 + 12_345)
        val http = render(route("/tetherx.apk", apk = file)!!)
        assertEquals("HTTP/1.1 200 OK", http.status)
        assertEquals("application/vnd.android.package-archive", http.headers["content-type"])
        assertEquals("attachment; filename=\"TetherX.apk\"", http.headers["content-disposition"])
        assertEquals(bytes.size.toString(), http.headers["content-length"])
        assertArrayEquals(bytes, http.body)

        val head = render(route("/tetherx.apk", method = "HEAD", apk = file)!!, headOnly = true)
        assertEquals(bytes.size.toString(), head.headers["content-length"])
        assertEquals(0, head.body.size)
    }

    @Test
    fun missingApkIs404() {
        val http = render(route("/tetherx.apk", apk = null)!!)
        assertTrue(http.status, http.status.startsWith("HTTP/1.1 404"))
        val gone = File.createTempFile("tetherx-gone", ".apk").also { it.delete() }
        assertTrue(render(route("/tetherx.apk", apk = gone)!!).status.startsWith("HTTP/1.1 404"))
        // Deleted between the route and the write: still a clean 404.
        val (file, _) = tempApk(10)
        val reply = route("/tetherx.apk", apk = file)!!
        file.delete()
        assertTrue(render(reply).status.startsWith("HTTP/1.1 404"))
    }

    // ------------------------------------------------------------ through the proxy server

    /** Fails the test if the proxy tries to go out to the internet. */
    private class NoOutbound : OutboundNetwork {
        val used = AtomicInteger()
        override fun bindSocket(socket: Socket) { used.incrementAndGet() }
        override fun bindSocket(socket: DatagramSocket) { used.incrementAndGet() }
        override fun resolveAllByName(host: String): Array<InetAddress> {
            used.incrementAndGet()
            return arrayOf(InetAddress.getLoopbackAddress())
        }
    }

    private fun startProxy(outbound: OutboundNetwork, apk: File?): StandaloneProxyServer =
        StandaloneProxyServer(
            httpPort = 0,
            socksPort = 0,
            outboundNetworkProvider = { outbound },
            pacHostProvider = { "192.168.49.1" },
            wifiCredentialsProvider = { WifiCredentials("DIRECT-xy-TetherX", "pass & <word>") },
            apkFileProvider = { apk },
        ).also { it.start(); proxy = it }

    private fun exchange(port: Int, request: String): Http =
        Socket().use { c ->
            c.soTimeout = 5_000
            c.connect(InetSocketAddress(InetAddress.getLoopbackAddress(), port), 5_000)
            c.getOutputStream().write(request.toByteArray(StandardCharsets.ISO_8859_1))
            c.getOutputStream().flush()
            Http(c.getInputStream().readBytes())
        }

    @Test
    fun proxyServesSetupRoutesWithLiveCredentials() {
        val outbound = NoOutbound()
        val (file, bytes) = tempApk(100_000)
        val p = startProxy(outbound, file)
        val port = p.boundHttpPort

        // Other apps on the phone (loopback) never get the Wi-Fi passphrase.
        val local = exchange(port, "GET /tetherx.mobileconfig HTTP/1.1\r\nHost: 192.168.49.1:$port\r\n\r\n")
        assertEquals("HTTP/1.1 503 Service Unavailable", local.status)
        assertFalse(local.bodyText.contains("pass &amp;"))

        p.loopbackMaySeePassphrase = true // stand in for a Wi-Fi Direct group member
        // A rebinding page (foreign Host header) doesn't get it either.
        val rebound = exchange(port, "GET /tetherx.mobileconfig HTTP/1.1\r\nHost: evil.example:$port\r\n\r\n")
        assertEquals("HTTP/1.1 503 Service Unavailable", rebound.status)

        val profile = exchange(port, "GET /tetherx.mobileconfig HTTP/1.1\r\nHost: 192.168.49.1:$port\r\n\r\n")
        assertEquals("HTTP/1.1 200 OK", profile.status)
        assertEquals("application/x-apple-aspen-config", profile.headers["content-type"])
        assertTrue(profile.bodyText.contains("<string>DIRECT-xy-TetherX</string>"))
        assertTrue(profile.bodyText.contains("<string>pass &amp; &lt;word&gt;</string>"))
        assertTrue(profile.bodyText.contains("<string>http://192.168.49.1:$port/proxy-apple.pac</string>"))

        val applePac = exchange(port, "GET /proxy-apple.pac HTTP/1.1\r\n\r\n")
        assertTrue(applePac.bodyText.contains("return \"PROXY 192.168.49.1:$port\";"))
        assertFalse(applePac.bodyText.contains("SOCKS"))

        // The default PAC is unchanged for existing users.
        val pac = exchange(port, "GET /proxy.pac HTTP/1.1\r\n\r\n")
        assertTrue(pac.bodyText.contains("PROXY 192.168.49.1:$port; SOCKS5 192.168.49.1:${p.boundSocksPort}; DIRECT"))

        val windowsUa = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
        val page = exchange(port, "GET /setup HTTP/1.1\r\nUser-Agent: $windowsUa\r\n\r\n")
        assertEquals(SetupRoutes.MIME_HTML, page.headers["content-type"])
        assertTrue(page.bodyText.contains("<details id=\"windows\" open>"))
        assertTrue(page.bodyText.contains("http://192.168.49.1:$port/proxy.pac"))

        val apk = exchange(port, "GET /tetherx.apk HTTP/1.1\r\n\r\n")
        assertEquals("application/vnd.android.package-archive", apk.headers["content-type"])
        assertEquals(bytes.size.toString(), apk.headers["content-length"])
        assertArrayEquals(bytes, apk.body)

        val head = exchange(port, "HEAD /tetherx.apk HTTP/1.1\r\n\r\n")
        assertEquals(bytes.size.toString(), head.headers["content-length"])
        assertEquals(0, head.body.size)

        // /status keeps the old info page.
        val status = exchange(port, "GET /status HTTP/1.1\r\n\r\n")
        assertTrue(status.bodyText.contains("TetherX phone proxy is running"))

        assertEquals("setup routes never touch the uplink", 0, outbound.used.get())
    }

    @Test
    fun proxyAnswersAbsoluteFormRequestsForItselfLocally() {
        val outbound = NoOutbound()
        val (file, bytes) = tempApk(5_000)
        val p = startProxy(outbound, file)
        val port = p.boundHttpPort
        // A TV whose proxy is already the phone fetches the APK through the proxy.
        val apk = exchange(port, "GET http://192.168.49.1:$port/tetherx.apk HTTP/1.1\r\nHost: 192.168.49.1:$port\r\n\r\n")
        assertEquals("HTTP/1.1 200 OK", apk.status)
        assertArrayEquals(bytes, apk.body)
        val tv = exchange(port, "GET http://192.168.49.1:$port/tv HTTP/1.1\r\n\r\n")
        assertTrue(tv.bodyText.contains("TetherX for TV"))
        val pac = exchange(port, "GET http://192.168.49.1:$port/proxy.pac HTTP/1.1\r\n\r\n")
        assertTrue(pac.bodyText.contains("FindProxyForURL"))
        assertEquals(0, outbound.used.get())
    }
}
