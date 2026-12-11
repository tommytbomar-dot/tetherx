package dev.tetherx.app.net

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import org.w3c.dom.Node
import org.xml.sax.InputSource
import java.io.StringReader
import java.nio.charset.StandardCharsets
import javax.xml.parsers.DocumentBuilderFactory

class SetupProfilesTest {
    private val net = SetupNetwork(
        ssid = "DIRECT-ab-TetherX",
        passphrase = "s3cretPass",
        host = "192.168.49.1",
        httpPort = 8282,
        socksPort = 1081,
    )

    // ------------------------------------------------------------ plist helpers

    private fun children(n: Node): List<Element> =
        (0 until n.childNodes.length).map { n.childNodes.item(it) }.filterIsInstance<Element>()

    private fun plistValue(e: Element): Any = when (e.tagName) {
        "dict" -> {
            val kids = children(e)
            assertEquals("dict needs key/value pairs", 0, kids.size % 2)
            val pairs = kids.chunked(2).map { (k, v) ->
                assertEquals("key", k.tagName)
                k.textContent to plistValue(v)
            }
            assertEquals("duplicate keys", pairs.size, pairs.map { it.first }.toSet().size)
            pairs.toMap()
        }
        "array" -> children(e).map { plistValue(it) }
        "string" -> e.textContent
        "integer" -> e.textContent.trim().toLong()
        "true" -> true
        "false" -> false
        else -> throw AssertionError("unexpected plist element <${e.tagName}>")
    }

    /** Parses with a real XML parser (never fetching the DTD) and returns the root dict. */
    @Suppress("UNCHECKED_CAST")
    private fun parsePlist(xml: String): Map<String, Any> {
        val factory = DocumentBuilderFactory.newInstance().apply {
            isValidating = false
            setFeature("http://apache.org/xml/features/nonvalidating/load-external-dtd", false)
        }
        val doc = factory.newDocumentBuilder().parse(InputSource(StringReader(xml)))
        assertEquals("plist", doc.documentElement.tagName)
        assertEquals("1.0", doc.documentElement.getAttribute("version"))
        return plistValue(children(doc.documentElement).single()) as Map<String, Any>
    }

    @Suppress("UNCHECKED_CAST")
    private fun wifiPayload(root: Map<String, Any>): Map<String, Any> =
        (root["PayloadContent"] as List<Any>).single() as Map<String, Any>

    // ------------------------------------------------------------ Apple profile

    @Test
    fun mobileConfigIsValidPlistWithWifiAndPacProxy() {
        val xml = SetupProfiles.buildMobileConfig(net)
        assertTrue(xml.startsWith("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC"))
        val root = parsePlist(xml)
        assertEquals("Configuration", root["PayloadType"])
        assertEquals(1L, root["PayloadVersion"])
        assertEquals(false, root["PayloadRemovalDisallowed"])
        assertEquals(SetupProfiles.stableUuid("profile", net.ssid), root["PayloadUUID"])

        val wifi = wifiPayload(root)
        assertEquals("com.apple.wifi.managed", wifi["PayloadType"])
        assertEquals(1L, wifi["PayloadVersion"])
        assertEquals(SetupProfiles.stableUuid("wifi", net.ssid), wifi["PayloadUUID"])
        assertEquals("DIRECT-ab-TetherX", wifi["SSID_STR"])
        assertEquals("s3cretPass", wifi["Password"])
        assertEquals("WPA2", wifi["EncryptionType"])
        assertEquals(true, wifi["AutoJoin"])
        assertEquals(false, wifi["HIDDEN_NETWORK"])
        assertEquals("Auto", wifi["ProxyType"])
        assertEquals("http://192.168.49.1:8282/proxy-apple.pac", wifi["ProxyPACURL"])
        assertEquals(false, wifi["ProxyPACFallbackAllowed"])
        assertEquals(true, wifi["CaptiveBypass"])
        assertNotEquals(root["PayloadUUID"], wifi["PayloadUUID"])
        assertNotEquals(root["PayloadIdentifier"], wifi["PayloadIdentifier"])
    }

    @Test
    fun mobileConfigEscapesSsidAndPassphrase() {
        val tricky = net.copy(ssid = "Tom & Jerry's <\"Net\">", passphrase = "a&b<c>d\"e'f]]>g")
        val xml = SetupProfiles.buildMobileConfig(tricky)
        assertFalse(xml.contains("Tom & Jerry"))
        assertFalse(xml.contains("<\"Net\">"))
        val wifi = wifiPayload(parsePlist(xml))
        assertEquals("Tom & Jerry's <\"Net\">", wifi["SSID_STR"])
        assertEquals("a&b<c>d\"e'f]]>g", wifi["Password"])
    }

    @Test
    fun openNetworkProfileHasNoPassword() {
        val wifi = wifiPayload(parsePlist(SetupProfiles.buildMobileConfig(net.copy(passphrase = ""))))
        assertEquals("None", wifi["EncryptionType"])
        assertFalse(wifi.containsKey("Password"))
    }

    @Test
    fun plistEscapeDropsCharactersXmlCannotCarry() {
        assertEquals("a&amp;b&lt;c&gt;d\"e'f", SetupProfiles.plistEscape("a&b<c>d\"e'f"))
        assertEquals("ab", SetupProfiles.plistEscape("a\u0000\u0001\u001Fb"))
        assertEquals("tab\there", SetupProfiles.plistEscape("tab\there"))
        assertEquals("x", SetupProfiles.plistEscape("x\uFFFE\uFFFF"))
        // Paired surrogates (emoji) stay; a lone surrogate is dropped.
        assertEquals("ok\uD83D\uDE00", SetupProfiles.plistEscape("ok\uD83D\uDE00"))
        assertEquals("lone", SetupProfiles.plistEscape("lo\uD83Dne"))
        val wifi = wifiPayload(parsePlist(SetupProfiles.buildMobileConfig(net.copy(ssid = "Caf\u00e9\u0007\uD83D\uDE00"))))
        assertEquals("Caf\u00e9\uD83D\uDE00", wifi["SSID_STR"])
    }

    @Test
    fun payloadUuidsAreStablePerSsid() {
        val a = SetupProfiles.stableUuid("profile", "DIRECT-ab-TetherX")
        assertEquals(a, SetupProfiles.stableUuid("profile", "DIRECT-ab-TetherX"))
        assertNotEquals(a, SetupProfiles.stableUuid("profile", "DIRECT-cd-TetherX"))
        assertNotEquals(a, SetupProfiles.stableUuid("wifi", "DIRECT-ab-TetherX"))
        assertTrue(a, Regex("[0-9A-F]{8}-[0-9A-F]{4}-3[0-9A-F]{3}-[89AB][0-9A-F]{3}-[0-9A-F]{12}").matches(a))
        // Same SSID, new password or port: same profile identity, so it replaces the old one.
        val first = parsePlist(SetupProfiles.buildMobileConfig(net))
        val second = parsePlist(SetupProfiles.buildMobileConfig(net.copy(passphrase = "changed99", httpPort = 9000)))
        assertEquals(first["PayloadUUID"], second["PayloadUUID"])
        assertEquals(first["PayloadIdentifier"], second["PayloadIdentifier"])
        assertEquals(wifiPayload(first)["PayloadUUID"], wifiPayload(second)["PayloadUUID"])
        assertEquals(SetupProfiles.buildMobileConfig(net), SetupProfiles.buildMobileConfig(net))
    }

    @Test
    fun applePacIsHttpProxyOnlyWithoutDnsLookups() {
        val pac = SetupProfiles.buildApplePac(net)
        assertTrue(pac, pac.contains("return \"PROXY 192.168.49.1:8282\";"))
        assertFalse(pac.contains("SOCKS"))
        assertFalse(pac.contains("PROXY 192.168.49.1:8282;"))
        assertFalse(pac.contains("isInNet"))
        assertFalse(pac.contains("dnsResolve"))
        assertTrue(pac.contains("shExpMatch(host, \"192.168.49.*\")"))
        assertTrue(pac.contains("function FindProxyForURL(url, host)"))
    }

    // ------------------------------------------------------------ Windows

    @Test
    fun windowsOneLinerSetsAutoConfigUrlOnly() {
        val on = SetupProfiles.windowsOnCommand(net)
        assertFalse("must be one line", on.contains('\n') || on.contains('\r'))
        assertTrue(on.startsWith("\$k='HKCU:\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings';"))
        assertTrue(on.contains("\$p='http://192.168.49.1:8282/proxy.pac'"))
        assertTrue(on.contains("Set-ItemProperty \$k AutoConfigURL \$p"))
        assertTrue(on.contains("PrevAutoConfigURL"))
        assertTrue(on.contains("InternetSetOption([IntPtr]::Zero,39,"))
        assertTrue(on.endsWith("\"TetherX proxy ON: \$p\""))
        assertFalse(on.contains("AutoDetect"))
        assertFalse(on.contains("ProxyEnable"))
        assertBalanced(on)
    }

    @Test
    fun windowsUndoRemovesOrRestoresOnlyTetherXSetting() {
        val off = SetupProfiles.windowsOffCommand(net)
        assertFalse(off.contains('\n'))
        assertTrue(off.contains("if((Get-ItemProperty \$k).AutoConfigURL -eq \$p){"))
        assertTrue(off.contains("if(\$o){Set-ItemProperty \$k AutoConfigURL \$o}else{Remove-ItemProperty \$k AutoConfigURL}"))
        assertTrue(off.contains("Remove-Item \$b -ErrorAction SilentlyContinue"))
        assertTrue(off.endsWith("'TetherX proxy OFF'"))
        assertBalanced(off)
        assertEquals("netsh winhttp set proxy 192.168.49.1:8282 \"<local>;192.168.49.*\"", SetupProfiles.windowsAdminOnCommand(net))
        assertEquals("netsh winhttp reset proxy", SetupProfiles.WINDOWS_ADMIN_OFF_COMMAND)
        val txt = SetupProfiles.buildWindowsHelpText(net)
        assertTrue(txt.contains(SetupProfiles.windowsOnCommand(net) + "\n"))
        assertTrue(txt.contains(off + "\n"))
        assertTrue(txt.contains("netsh winhttp reset proxy"))
        assertTrue(txt.contains("Smart App"))
    }

    /** Quotes, braces and brackets pair up (outside quoted strings). */
    private fun assertBalanced(ps: String) {
        var single = false
        var double = false
        val stack = ArrayDeque<Char>()
        for (c in ps) {
            when {
                single -> if (c == '\'') single = false
                double -> if (c == '"') double = false
                c == '\'' -> single = true
                c == '"' -> double = true
                c == '{' || c == '(' || c == '[' -> stack.addLast(c)
                c == '}' -> assertEquals(ps, '{', stack.removeLast())
                c == ')' -> assertEquals(ps, '(', stack.removeLast())
                c == ']' -> assertEquals(ps, '[', stack.removeLast())
            }
        }
        assertFalse(ps, single || double)
        assertTrue(ps, stack.isEmpty())
    }

    @Test
    fun windowsCmdFilesAreCrlfAsciiAndUseRegOnly() {
        for (enable in listOf(true, false)) {
            val cmd = SetupProfiles.buildWindowsCmd(net, enable)
            assertTrue(cmd.endsWith("\r\n"))
            assertFalse("bare LF", cmd.replace("\r\n", "").contains('\n'))
            assertTrue(cmd.all { it.code in 0x20..0x7E || it == '\r' || it == '\n' })
            assertTrue(cmd.startsWith("@echo off\r\n"))
            assertTrue(cmd.contains("set \"PAC=http://192.168.49.1:8282/proxy.pac\"\r\n"))
            assertFalse(cmd.contains("powershell", ignoreCase = true))
            // Registry values are never echoed: a URL with '&' would run as a command.
            assertFalse(Regex("(?im)^echo.*%(OLD|PREV)%").containsMatchIn(cmd))
            assertTrue(cmd.contains("\r\npause\r\n"))
        }
        val on = SetupProfiles.buildWindowsCmd(net, enable = true)
        assertTrue(on.contains("reg add \"%KEY%\" /v AutoConfigURL /t REG_SZ /d \"%PAC%\" /f"))
        assertTrue(on.contains("reg add \"%BACKUP%\" /v PrevAutoConfigURL"))
        val off = SetupProfiles.buildWindowsCmd(net, enable = false)
        assertTrue(off.contains("reg delete \"%KEY%\" /v AutoConfigURL /f"))
        assertTrue(off.contains("if /i not \"%OLD%\"==\"%PAC%\" goto notset"))
        assertTrue(off.contains("reg add \"%KEY%\" /v AutoConfigURL /t REG_SZ /d \"%PREV%\" /f"))
        assertFalse(off.contains("reg add \"%KEY%\" /v AutoConfigURL /t REG_SZ /d \"%PAC%\""))
    }

    // ------------------------------------------------------------ Linux

    @Test
    fun linuxScriptCoversGnomeKdeEnvAndUndo() {
        val sh = SetupProfiles.buildLinuxScript(net)
        assertTrue(sh.startsWith("#!/bin/sh\n"))
        assertFalse(sh.contains('\r'))
        assertTrue(sh.contains("PAC='http://192.168.49.1:8282/proxy.pac'"))
        // GNOME (and GNOME-schema desktops)
        assertTrue(sh.contains("gsettings set org.gnome.system.proxy autoconfig-url \"\$PAC\""))
        assertTrue(sh.contains("gsettings set org.gnome.system.proxy mode 'auto'"))
        assertTrue(sh.contains("gsettings set org.gnome.system.proxy mode 'none'"))
        assertTrue(sh.contains("[ \"\$(gsettings get org.gnome.system.proxy autoconfig-url)\" = \"'\$PAC'\" ]"))
        // KDE
        assertTrue(sh.contains("*KDE*|*PLASMA*)"))
        assertTrue(sh.contains("first_tool kwriteconfig6 kwriteconfig5"))
        assertTrue(sh.contains("--file kioslaverc --group 'Proxy Settings' --key 'Proxy Config Script' \"\$PAC\""))
        assertTrue(sh.contains("--group 'Proxy Settings' --key ProxyType 2"))
        assertTrue(sh.contains("--group 'Proxy Settings' --key ProxyType 0"))
        // Undo switch and env exports (printed, with $ kept literal for the user's profile)
        assertTrue(sh.contains("undo|off) MODE=undo ;;"))
        assertTrue(sh.contains("export http_proxy=http://192.168.49.1:8282 https_proxy=http://192.168.49.1:8282 all_proxy=socks5h://192.168.49.1:1081"))
        assertTrue(sh.contains("export no_proxy=localhost,127.0.0.1,192.168.49.1"))
        assertTrue(sh.contains("HTTP_PROXY=\\\$http_proxy"))
        assertTrue(sh.contains("sudo"))
        assertEquals("curl --noproxy '*' -fsSL http://192.168.49.1:8282/linux.sh | sh", SetupProfiles.linuxCommand(net, undo = false))
        assertEquals("curl --noproxy '*' -fsSL http://192.168.49.1:8282/linux.sh | sh -s undo", SetupProfiles.linuxCommand(net, undo = true))
    }

    // ------------------------------------------------------------ OS detection

    @Test
    fun detectsOsFromUserAgent() {
        val table = listOf(
            "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1" to ClientOs.IOS,
            "Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1" to ClientOs.IOS,
            // iPadOS desktop-class Safari looks like a Mac; the page script fixes it with touch points.
            "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15" to ClientOs.MAC,
            "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36" to ClientOs.MAC,
            "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0" to ClientOs.WINDOWS,
            "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0" to ClientOs.WINDOWS,
            "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36" to ClientOs.ANDROID,
            "Mozilla/5.0 (Linux; Android 14; SAMSUNG SM-S921B) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/26.0 Chrome/122.0.0.0 Mobile Safari/537.36" to ClientOs.ANDROID,
            "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36" to ClientOs.CHROMEOS,
            "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0" to ClientOs.LINUX,
            "Mozilla/5.0 (X11; Ubuntu; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0" to ClientOs.LINUX,
            "Mozilla/5.0 (Linux; Android 9; AFTKA Build/PS7633.3445N; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/130.0.6723.102 Mobile Safari/537.36" to ClientOs.TV,
            "Mozilla/5.0 (Linux; Android 9; AFTMM) AppleWebKit/537.36 (KHTML, like Gecko) Silk/131.3.1 like Chrome/131.0.6778.260 Safari/537.36" to ClientOs.TV,
            "Mozilla/5.0 (Linux; Android 12; BRAVIA 4K UR3 Build/STT1.211025.001.Z4; wv) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36" to ClientOs.TV,
            "Mozilla/5.0 (Linux; Android 11; SHIELD Android TV Build/RQ1A.210105.003; wv) AppleWebKit/537.36" to ClientOs.TV,
            "Mozilla/5.0 (Linux; Android 12.0; Build/STTL.240206.002) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/114.0.0.0 Safari/537.36 CrKey/1.56.500000 DeviceType/AndroidTV" to ClientOs.TV,
            "Mozilla/5.0 (SMART-TV; LINUX; Tizen 6.0) AppleWebKit/537.36 (KHTML, like Gecko) 76.0.3809.146/6.0 TV Safari/537.36" to ClientOs.TV,
            "Mozilla/5.0 (Web0S; Linux/SmartTV) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/79.0.3945.79 Safari/537.36 WebAppManager" to ClientOs.TV,
            "Mozilla/5.0 (Windows NT 10.0; Win64; x64; Xbox; Xbox Series X) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/48.0.2564.82 Safari/537.36 Edge/20.02" to ClientOs.TV,
            "Mozilla/5.0 (PlayStation; PlayStation 5/2.26) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/13.0 Safari/605.1.15" to ClientOs.TV,
            "Mozilla/5.0 (Nintendo Switch; WifiWebAuthApplet) AppleWebKit/606.4 (KHTML, like Gecko) NF/6.0.1.15.4 NintendoBrowser/5.1.0.20393" to ClientOs.TV,
            "Roku/DVP-9.10 (519.10E04111A)" to ClientOs.TV,
            "curl/8.5.0" to ClientOs.UNKNOWN,
            "" to ClientOs.UNKNOWN,
        )
        for ((ua, expected) in table) assertEquals(ua, expected, SetupProfiles.detectOs(ua))
        assertEquals(ClientOs.UNKNOWN, SetupProfiles.detectOs(null))
    }

    // ------------------------------------------------------------ network + pages

    @Test
    fun setupUrlsAndHostSanitizing() {
        assertEquals("http://192.168.49.1:8282/setup", SetupProfiles.setupPageUrl("192.168.49.1", 8282))
        assertEquals("http://192.168.49.1:8282/proxy.pac", net.pacUrl)
        assertEquals("http://192.168.49.1:8282/proxy-apple.pac", net.applePacUrl)
        assertEquals("http://192.168.49.1:8282/tetherx.apk", net.apkUrl)
        val hostile = SetupNetwork("s", "p", host = "1.2.3.4'\"><script>;rm -rf", httpPort = 8282)
        assertEquals("1.2.3.4scriptrm-rf", hostile.safeHost)
        assertEquals(StandaloneProxyServer.DEFAULT_PAC_HOST, SetupNetwork("s", "p", host = "'\"<>").safeHost)
    }

    @Test
    fun setupPageLeadsWithDetectedOsAndEscapesSsid() {
        val page = SetupPages.buildSetupPage(net.copy(ssid = "<b>Evil</b> & 'co'"), ClientOs.WINDOWS)
        assertFalse(page.contains("<b>Evil</b>"))
        assertTrue(page.contains("&lt;b&gt;Evil&lt;/b&gt; &amp; &#39;co&#39;"))
        val first = page.indexOf("<details id=\"")
        assertTrue(page.startsWith("<details id=\"windows\" open>", first))
        assertEquals(1, Regex("<details[^>]* open>").findAll(page).count())
        assertEquals(1, Regex("class=\"badge\"").findAll(page).count())
        for (os in ClientOs.entries) assertTrue(os.name, page.contains("<details id=\"${os.anchor}\""))
        // Windows: paste line first, Settings fallback next, .cmd last with the SAC warning.
        val oneLiner = page.indexOf("id=\"win-on\"")
        val settings = page.indexOf("Use setup script</b> (Windows 11: click Set up)")
        val cmd = page.indexOf("href=\"/tetherx-windows.cmd\"")
        assertTrue(oneLiner in 0 until settings)
        assertTrue(settings < cmd)
        assertTrue(page.contains("Smart App Control"))
        assertTrue(page.contains(SetupPages.htmlEscape(SetupProfiles.windowsOnCommand(net))))
        assertTrue(page.contains(SetupPages.htmlEscape(SetupProfiles.windowsOffCommand(net))))
        // Other paths
        assertTrue(page.contains("href=\"/tetherx.mobileconfig\""))
        assertTrue(page.contains("href=\"/tv\""))
        assertTrue(page.contains(SetupPages.htmlEscape(SetupProfiles.linuxCommand(net, undo = false))))
        assertTrue(page.contains("Automatic proxy configuration"))
        assertTrue(page.contains("What won't work"))
        assertTrue(page.contains("iCloud"))
        assertTrue(page.contains("Siri"))
        assertTrue(page.contains("UDP"))
        // Self-contained: nothing fetched from elsewhere.
        assertFalse(page.contains("src="))
        assertFalse(page.contains("<link"))
        assertFalse(page.contains("url("))
        assertFalse(page.contains("https://"))
    }

    @Test
    fun setupPageWithoutSsidHidesProfileButton() {
        val page = SetupPages.buildSetupPage(net.copy(ssid = ""), ClientOs.IOS)
        assertFalse(page.contains("href=\"/tetherx.mobileconfig\""))
        assertTrue(page.contains("isn't ready yet"))
        assertTrue(page.startsWith("<details id=\"ios\" open>", page.indexOf("<details id=\"")))
    }

    @Test
    fun tvPageHasFocusedDownloadAndSideloadSteps() {
        val page = SetupPages.buildTvPage(net)
        assertTrue(page.contains("<a id=\"dl\" class=\"btn\" href=\"/tetherx.apk\""))
        assertTrue(page.contains("d.focus()"))
        assertTrue(page.contains("http://192.168.49.1:8282/tetherx.apk"))
        assertTrue(page.contains("Downloader"))
        assertTrue(page.contains("Install unknown apps"))
        assertTrue(page.contains("Fire TV"))
        assertTrue(page.contains("Google TV"))
        assertFalse(page.contains("src="))
        assertFalse(page.contains("https://"))
        assertEquals(SetupProfiles.CLIENT_MODE_AVAILABLE, !page.contains("no TV client mode yet"))
        assertTrue(page.toByteArray(StandardCharsets.UTF_8).size < 8_000)
    }
}
