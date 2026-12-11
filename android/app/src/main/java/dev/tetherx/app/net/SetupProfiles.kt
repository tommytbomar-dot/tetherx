package dev.tetherx.app.net

import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.UUID

/** The Wi-Fi Direct group's name and password, read live from the service for each request. */
data class WifiCredentials(val ssid: String, val passphrase: String)

/** What a guest device needs to reach the phone's proxy. Built fresh for each setup request. */
data class SetupNetwork(
    val ssid: String,
    val passphrase: String,
    val host: String = StandaloneProxyServer.DEFAULT_PAC_HOST,
    val httpPort: Int = StandaloneProxyServer.DEFAULT_HTTP_PORT,
    val socksPort: Int = StandaloneProxyServer.DEFAULT_SOCKS_PORT,
) {
    /** [host] cut down to IPv4/hostname characters, so it is safe in URLs, scripts and markup. */
    val safeHost: String = host
        .filter { it in 'a'..'z' || it in 'A'..'Z' || it in '0'..'9' || it == '.' || it == '-' }
        .ifEmpty { StandaloneProxyServer.DEFAULT_PAC_HOST }
    val proxy: String get() = "$safeHost:$httpPort"
    val baseUrl: String get() = "http://$proxy"

    /** The existing PAC file (PROXY, then SOCKS5, then DIRECT). Unchanged by the setup page. */
    val pacUrl: String get() = "$baseUrl${SetupProfiles.PATH_PAC}"

    /** PROXY-only PAC for Apple devices, see [SetupProfiles.buildApplePac]. */
    val applePacUrl: String get() = "$baseUrl${SetupProfiles.PATH_APPLE_PAC}"
    val setupUrl: String get() = "$baseUrl${SetupProfiles.PATH_SETUP}"
    val apkUrl: String get() = "$baseUrl${SetupProfiles.PATH_APK}"
    val tvUrl: String get() = "$baseUrl${SetupProfiles.PATH_TV}"

    /** False until the group has a name; the Apple profile can't be built before then. */
    val ready: Boolean get() = ssid.isNotBlank()
}

/** Device families the setup page has a path for. [anchor] is the HTML id of its section. */
enum class ClientOs(val label: String, val anchor: String) {
    IOS("iPhone / iPad", "ios"),
    MAC("Mac", "mac"),
    WINDOWS("Windows PC", "windows"),
    ANDROID("Android phone / tablet", "android"),
    CHROMEOS("Chromebook", "chromeos"),
    LINUX("Linux", "linux"),
    TV("TV / game console", "tv"),
    UNKNOWN("Something else", "other"),
}

/**
 * One-tap setup artifacts for guests on the Wi-Fi Direct group: OS detection, the Apple
 * configuration profile and PAC, Windows and Linux scripts. Pure Kotlin with no Android
 * APIs, so all of it is unit tested on the JVM. Pages are in [SetupPages], routing in
 * [SetupRoutes].
 *
 * An unrooted phone can't do WPAD, DHCP options or a captive portal (DHCP and ports below
 * 1024 belong to the system), so a guest opens `http://192.168.49.1:8282/` by QR or by hand.
 */
object SetupProfiles {
    const val PATH_PAC = "/proxy.pac"
    const val PATH_SETUP = "/setup"
    const val PATH_MOBILECONFIG = "/tetherx.mobileconfig"
    const val PATH_APPLE_PAC = "/proxy-apple.pac"
    const val PATH_WINDOWS_TXT = "/windows.ps1.txt"
    const val PATH_WINDOWS_CMD = "/tetherx-windows.cmd"
    const val PATH_WINDOWS_UNDO_CMD = "/tetherx-windows-undo.cmd"
    const val PATH_LINUX = "/linux.sh"
    const val PATH_APK = "/tetherx.apk"
    const val PATH_TV = "/tv"

    /**
     * Whether the served APK has TV/Android client mode (one VPN that sends every app through
     * the phone). Pages only promise it when true. Flip this when client mode ships.
     */
    const val CLIENT_MODE_AVAILABLE = false

    private const val PROFILE_ID_PREFIX = "dev.tetherx.app.setup"

    /** The setup page address shown as the second QR code in the app. */
    fun setupPageUrl(host: String, httpPort: Int): String = SetupNetwork("", "", host, httpPort).setupUrl

    // ---------------------------------------------------------------- OS detection

    private val TV_MARKERS = listOf(
        "smart-tv", "smarttv", "large screen", "tv safari", "hbbtv", "tizen", "web0s", "webos", "netcast",
        "bravia", "roku", "crkey", "chromecast", "googletv", "google tv", "android tv", "androidtv",
        "shield android tv", "mibox", "appletv", "apple tv", "tvos", "playstation", "nintendo", "xbox",
    )

    // Fire TV models identify as "AFTxx", e.g. "(Linux; Android 9; AFTKA Build/PS7633; wv)".
    private val FIRE_TV = Regex("[;(]\\s*aft[a-z0-9]{1,8}[\\s;)]")
    private val TV_WORD = Regex("\\btv\\b")
    private val CROS = Regex("\\bcros\\b")

    /**
     * Best guess at the device from its User-Agent. iPadOS Safari claims to be a Mac by
     * default; the page's script moves those to the iPhone/iPad section (touch points).
     */
    fun detectOs(userAgent: String?): ClientOs {
        val ua = userAgent.orEmpty().lowercase(Locale.US)
        if (ua.isBlank()) return ClientOs.UNKNOWN
        if (TV_MARKERS.any { it in ua } || FIRE_TV.containsMatchIn(ua)) return ClientOs.TV
        if ("android" in ua && TV_WORD.containsMatchIn(ua)) return ClientOs.TV
        return when {
            "iphone" in ua || "ipad" in ua || "ipod" in ua -> ClientOs.IOS
            CROS.containsMatchIn(ua) -> ClientOs.CHROMEOS
            "android" in ua -> ClientOs.ANDROID
            "windows" in ua -> ClientOs.WINDOWS
            "macintosh" in ua || "mac os x" in ua -> ClientOs.MAC
            "linux" in ua || "x11" in ua -> ClientOs.LINUX
            else -> ClientOs.UNKNOWN
        }
    }

    // ---------------------------------------------------------------- Apple profile

    /**
     * Escapes text for a plist `<string>`/`<key>` element. Only `&`, `<` and `>` are
     * escaped (all that element content needs), and characters XML 1.0 can't carry are
     * dropped, so the output parses and round-trips with any XML or plist parser.
     */
    fun plistEscape(s: String): String {
        val sb = StringBuilder(s.length + 16)
        var i = 0
        while (i < s.length) {
            val c = s[i]
            when {
                c == '&' -> sb.append("&amp;")
                c == '<' -> sb.append("&lt;")
                c == '>' -> sb.append("&gt;")
                c == '\t' || c == '\n' || c == '\r' -> sb.append(c)
                c < ' ' || c == '\uFFFE' || c == '\uFFFF' -> Unit
                Character.isHighSurrogate(c) && i + 1 < s.length && Character.isLowSurrogate(s[i + 1]) -> {
                    sb.append(c).append(s[i + 1])
                    i++
                }
                Character.isSurrogate(c) -> Unit // unpaired surrogate: not valid XML
                else -> sb.append(c)
            }
            i++
        }
        return sb.toString()
    }

    /**
     * Name-based (MD5, version 3) UUID: the same [kind] and [ssid] always give the same
     * UUID, so installing the profile again replaces it instead of adding a second copy.
     */
    fun stableUuid(kind: String, ssid: String): String =
        UUID.nameUUIDFromBytes("tetherx-setup:$kind:$ssid".toByteArray(StandardCharsets.UTF_8))
            .toString()
            .uppercase(Locale.US)

    /**
     * Unsigned iOS/iPadOS/macOS configuration profile: one `com.apple.wifi.managed` payload
     * that joins the group and sets that network's proxy to the Apple PAC. Installs as
     * "Not Verified", which is expected for an unsigned profile.
     *
     * - `ProxyPACFallbackAllowed=false`: the group has no direct internet, so falling back
     *   to DIRECT when the PAC can't be fetched would only fail silently.
     * - `CaptiveBypass=true` (iOS only; macOS ignores it): stops the captive-portal sheet on
     *   a network whose connectivity probes always fail.
     * - `EncryptionType=WPA2` joins WPA2 or WPA3 on iOS 16+/macOS 13+.
     */
    fun buildMobileConfig(net: SetupNetwork): String {
        val ssid = plistEscape(net.ssid)
        val profileUuid = stableUuid("profile", net.ssid)
        val wifiUuid = stableUuid("wifi", net.ssid)
        val identifier = "$PROFILE_ID_PREFIX.$profileUuid"
        val security = if (net.passphrase.isEmpty()) {
            "      <key>EncryptionType</key>\n      <string>None</string>\n"
        } else {
            "      <key>EncryptionType</key>\n      <string>WPA2</string>\n" +
                "      <key>Password</key>\n      <string>${plistEscape(net.passphrase)}</string>\n"
        }
        return buildString {
            append("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
            append("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
            append("<plist version=\"1.0\">\n<dict>\n")
            append("  <key>PayloadContent</key>\n  <array>\n    <dict>\n")
            append("      <key>AutoJoin</key>\n      <true/>\n")
            append("      <key>CaptiveBypass</key>\n      <true/>\n")
            append(security)
            append("      <key>HIDDEN_NETWORK</key>\n      <false/>\n")
            append("      <key>PayloadDisplayName</key>\n      <string>Wi-Fi: $ssid</string>\n")
            append("      <key>PayloadIdentifier</key>\n      <string>$identifier.wifi</string>\n")
            append("      <key>PayloadType</key>\n      <string>com.apple.wifi.managed</string>\n")
            append("      <key>PayloadUUID</key>\n      <string>$wifiUuid</string>\n")
            append("      <key>PayloadVersion</key>\n      <integer>1</integer>\n")
            append("      <key>ProxyPACFallbackAllowed</key>\n      <false/>\n")
            append("      <key>ProxyPACURL</key>\n      <string>${plistEscape(net.applePacUrl)}</string>\n")
            append("      <key>ProxyType</key>\n      <string>Auto</string>\n")
            append("      <key>SSID_STR</key>\n      <string>$ssid</string>\n")
            append("    </dict>\n  </array>\n")
            append("  <key>PayloadDescription</key>\n")
            append("  <string>Joins the Wi-Fi network $ssid and sends web traffic through the phone running TetherX. ")
            append("Remove this profile to undo both.</string>\n")
            append("  <key>PayloadDisplayName</key>\n  <string>TetherX: $ssid</string>\n")
            append("  <key>PayloadIdentifier</key>\n  <string>$identifier</string>\n")
            append("  <key>PayloadOrganization</key>\n  <string>TetherX</string>\n")
            append("  <key>PayloadRemovalDisallowed</key>\n  <false/>\n")
            append("  <key>PayloadType</key>\n  <string>Configuration</string>\n")
            append("  <key>PayloadUUID</key>\n  <string>$profileUuid</string>\n")
            append("  <key>PayloadVersion</key>\n  <integer>1</integer>\n")
            append("</dict>\n</plist>\n")
        }
    }

    /**
     * PAC for Apple devices: HTTP proxy only. Apple documents push (APNs) through an HTTP
     * proxy from a PAC, while SOCKS from a PAC is never used for QUIC and lets some
     * networking APIs go direct, which fails here. Local names use only string tests (no
     * DNS lookups), since offline name lookups can stall PAC evaluation.
     */
    fun buildApplePac(net: SetupNetwork): String = """
        function FindProxyForURL(url, host) {
          if (isPlainHostName(host) ||
              host == "localhost" ||
              host == "${net.safeHost}" ||
              shExpMatch(host, "*.local") ||
              shExpMatch(host, "127.*") ||
              shExpMatch(host, "192.168.49.*")) {
            return "DIRECT";
          }
          return "PROXY ${net.proxy}";
        }
    """.trimIndent() + "\n"

    // ---------------------------------------------------------------- Windows

    private const val INET_KEY_PS = "HKCU:\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings"
    private const val BACKUP_KEY_PS = "HKCU:\\Software\\TetherX"
    private const val INET_KEY_REG = "HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings"
    private const val BACKUP_KEY_REG = "HKCU\\Software\\TetherX"

    // Tells running apps to re-read the proxy setting now (INTERNET_OPTION_SETTINGS_CHANGED
    // 39, then INTERNET_OPTION_REFRESH 37). Best effort: wrapped in try so a locked-down
    // PowerShell (Constrained Language) still applies the registry change without errors.
    private const val REFRESH_PS = "try{\$w='TetherX.WinInet' -as [type];" +
        "if(!\$w){\$w=Add-Type -Namespace TetherX -Name WinInet -PassThru -ErrorAction Stop -MemberDefinition " +
        "'[DllImport(\"wininet.dll\")] public static extern bool InternetSetOption(IntPtr h, int o, IntPtr b, int l);'};" +
        "\$null=\$w::InternetSetOption([IntPtr]::Zero,39,[IntPtr]::Zero,0);" +
        "\$null=\$w::InternetSetOption([IntPtr]::Zero,37,[IntPtr]::Zero,0)}catch{}"

    /**
     * One line to paste into PowerShell: sets this user's "Use setup script" proxy
     * (HKCU AutoConfigURL) to the PAC. A pasted command has no Mark-of-the-Web, so Smart
     * App Control and SmartScreen don't block it. Saves any other PAC URL it replaces so
     * [windowsOffCommand] can put it back.
     */
    fun windowsOnCommand(net: SetupNetwork): String =
        "\$k='$INET_KEY_PS';\$p='${net.pacUrl}';" +
            "\$o=(Get-ItemProperty \$k).AutoConfigURL;" +
            "if(\$o -and \$o -ne \$p){\$null=New-Item '$BACKUP_KEY_PS' -Force;" +
            "Set-ItemProperty '$BACKUP_KEY_PS' PrevAutoConfigURL \$o};" +
            "Set-ItemProperty \$k AutoConfigURL \$p;" +
            REFRESH_PS + ";" +
            "\"TetherX proxy ON: \$p\""

    /** Undo for [windowsOnCommand]: removes the TetherX PAC (or restores the saved one). */
    fun windowsOffCommand(net: SetupNetwork): String =
        "\$k='$INET_KEY_PS';\$p='${net.pacUrl}';\$b='$BACKUP_KEY_PS';" +
            "\$o=(Get-ItemProperty \$b -ErrorAction SilentlyContinue).PrevAutoConfigURL;" +
            "if((Get-ItemProperty \$k).AutoConfigURL -eq \$p){" +
            "if(\$o){Set-ItemProperty \$k AutoConfigURL \$o}else{Remove-ItemProperty \$k AutoConfigURL}};" +
            "Remove-Item \$b -ErrorAction SilentlyContinue;" +
            REFRESH_PS + ";" +
            "'TetherX proxy OFF'"

    /**
     * Optional, needs an administrator prompt: WinHTTP (Windows Update and other services)
     * doesn't read the per-user setting. A fixed proxy works on Windows 10 and 11.
     */
    fun windowsAdminOnCommand(net: SetupNetwork): String =
        "netsh winhttp set proxy ${net.proxy} \"<local>;192.168.49.*\""

    const val WINDOWS_ADMIN_OFF_COMMAND = "netsh winhttp reset proxy"

    /** Plain-text copy of the Windows commands, for /windows.ps1.txt. */
    fun buildWindowsHelpText(net: SetupNetwork): String = buildString {
        append("# TetherX for Windows: use the phone's internet on this PC.\n")
        append("# This is a page to copy from, not a script to run. Copy ONE line at a time.\n")
        append("#\n")
        append("# Open PowerShell: right-click Start > Terminal (or Windows PowerShell).\n")
        append("# Paste the line (right-click or Ctrl+V) and press Enter. No admin needed.\n")
        append("# It sets Settings > Network & internet > Proxy > \"Use setup script\" to\n")
        append("#   ${net.pacUrl}\n")
        append("\n# --- Turn ON ---\n")
        append(windowsOnCommand(net)).append('\n')
        append("\n# --- Turn OFF (undo; puts back any setup script you had before) ---\n")
        append(windowsOffCommand(net)).append('\n')
        append("\n# --- Optional: Windows services such as Windows Update (administrator Terminal) ---\n")
        append(windowsAdminOnCommand(net)).append('\n')
        append("# Undo (this clears any WinHTTP proxy, not just TetherX's):\n")
        append(WINDOWS_ADMIN_OFF_COMMAND).append('\n')
        append("\n# Last resort, if pasting isn't possible: download ${net.baseUrl}$PATH_WINDOWS_CMD\n")
        append("# and ${net.baseUrl}$PATH_WINDOWS_UNDO_CMD to undo. Windows 11 with Smart App\n")
        append("# Control on blocks downloaded .cmd files with no way around it; use the lines above.\n")
    }

    /**
     * Double-clickable `.cmd` that does the same as [windowsOnCommand] / [windowsOffCommand]
     * with `reg.exe` only. It deliberately starts no PowerShell, so it looks like nothing
     * more than what it is; Chrome and Edge watch the registry and pick the change up.
     * CRLF line endings and ASCII only, as cmd.exe expects. Never echoes registry values:
     * a URL containing `&` would run as a command.
     */
    fun buildWindowsCmd(net: SetupNetwork, enable: Boolean): String {
        val read = "for /f \"tokens=2,*\" %%a in ('reg query \"%KEY%\" /v AutoConfigURL 2^>nul ^| findstr /i \"AutoConfigURL\"') do set \"OLD=%%b\""
        val common = listOf(
            "@echo off",
            if (enable) {
                "rem TetherX: send this Windows user's web traffic through the phone. No admin needed."
            } else {
                "rem TetherX undo: remove the phone's proxy setup script for this Windows user."
            },
            "rem Changes Settings, Network and internet, Proxy, Use setup script.",
            "setlocal",
            "set \"KEY=$INET_KEY_REG\"",
            "set \"BACKUP=$BACKUP_KEY_REG\"",
            "set \"PAC=${net.pacUrl}\"",
            "set \"OLD=\"",
            read,
        )
        val body = if (enable) {
            listOf(
                "if defined OLD if /i not \"%OLD%\"==\"%PAC%\" reg add \"%BACKUP%\" /v PrevAutoConfigURL /t REG_SZ /d \"%OLD%\" /f >nul",
                "reg add \"%KEY%\" /v AutoConfigURL /t REG_SZ /d \"%PAC%\" /f >nul",
                "if errorlevel 1 goto fail",
                "echo TetherX proxy ON: %PAC%",
                "echo If a browser still shows no internet, close and reopen it.",
                "echo To undo, run tetherx-windows-undo.cmd from ${net.baseUrl}$PATH_SETUP",
                "goto end",
            )
        } else {
            listOf(
                "set \"PREV=\"",
                "for /f \"tokens=2,*\" %%a in ('reg query \"%BACKUP%\" /v PrevAutoConfigURL 2^>nul ^| findstr /i \"PrevAutoConfigURL\"') do set \"PREV=%%b\"",
                "if /i not \"%OLD%\"==\"%PAC%\" goto notset",
                "if defined PREV goto restore",
                "reg delete \"%KEY%\" /v AutoConfigURL /f >nul",
                "if errorlevel 1 goto fail",
                "echo TetherX proxy OFF.",
                "goto cleanup",
                ":restore",
                "reg add \"%KEY%\" /v AutoConfigURL /t REG_SZ /d \"%PREV%\" /f >nul",
                "if errorlevel 1 goto fail",
                "echo TetherX proxy OFF. Your previous setup script is back.",
                "goto cleanup",
                ":notset",
                "echo The TetherX setup script is not set. Nothing to undo.",
                ":cleanup",
                "reg delete \"%BACKUP%\" /f >nul 2>&1",
                "goto end",
            )
        }
        val tail = listOf(
            ":fail",
            "echo Could not change the proxy setting.",
            ":end",
            "echo.",
            "pause",
            "endlocal",
        )
        return (common + body + tail).joinToString("\r\n", postfix = "\r\n")
    }

    // ---------------------------------------------------------------- Linux

    /** Paste-into-terminal line. `--noproxy` so an already-set proxy can't intercept it. */
    fun linuxCommand(net: SetupNetwork, undo: Boolean): String =
        "curl --noproxy '*' -fsSL ${net.baseUrl}$PATH_LINUX | sh" + if (undo) " -s undo" else ""

    /**
     * POSIX `sh` script for /linux.sh. KDE (kioslaverc via kwriteconfig6/5) or anything
     * with GNOME's proxy schema (GNOME, Cinnamon, Budgie, ...) gets the PAC URL; terminal
     * programs get printed `export` lines. `sh -s undo` turns it off again, but only when
     * the setting is still TetherX's. LF line endings.
     */
    fun buildLinuxScript(net: SetupNetwork): String {
        val pac = net.pacUrl
        val proxy = net.baseUrl
        val socks = "socks5h://${net.safeHost}:${net.socksPort}"
        val noProxy = "localhost,127.0.0.1,${net.safeHost}"
        return """
#!/bin/sh
# TetherX: send this Linux desktop's web traffic through the phone (this user only).
#   Turn on: ${linuxCommand(net, undo = false)}
#   Undo:    ${linuxCommand(net, undo = true)}
# Run it as yourself, not with sudo: desktop proxy settings belong to your user.

PAC='$pac'

case "${'$'}{1:-on}" in
  on) MODE=on ;;
  undo|off) MODE=undo ;;
  *) echo "Usage: sh linux.sh [undo]" >&2; exit 2 ;;
esac

if [ "${'$'}(id -u)" = "0" ]; then
  echo "Run this without sudo: proxy settings are per user." >&2
  exit 1
fi

first_tool() {
  for t in "${'$'}@"; do
    if command -v "${'$'}t" >/dev/null 2>&1; then
      echo "${'$'}t"
      return 0
    fi
  done
  return 1
}

handled=0
desktop=${'$'}(printf '%s:%s' "${'$'}{XDG_CURRENT_DESKTOP:-}" "${'$'}{DESKTOP_SESSION:-}" | tr '[:lower:]' '[:upper:]')

case "${'$'}desktop" in
  *KDE*|*PLASMA*)
    KW=${'$'}(first_tool kwriteconfig6 kwriteconfig5) || KW=""
    KR=${'$'}(first_tool kreadconfig6 kreadconfig5) || KR=""
    if [ -n "${'$'}KW" ]; then
      handled=1
      if [ "${'$'}MODE" = on ]; then
        if "${'$'}KW" --file kioslaverc --group 'Proxy Settings' --key 'Proxy Config Script' "${'$'}PAC" &&
          "${'$'}KW" --file kioslaverc --group 'Proxy Settings' --key ProxyType 2; then
          echo "KDE: proxy set to automatic: ${'$'}PAC"
        else
          echo "KDE: could not change the proxy setting." >&2
        fi
      else
        current=""
        if [ -n "${'$'}KR" ]; then
          current=${'$'}("${'$'}KR" --file kioslaverc --group 'Proxy Settings' --key 'Proxy Config Script' 2>/dev/null)
        fi
        if [ -z "${'$'}KR" ] || [ "${'$'}current" = "${'$'}PAC" ]; then
          "${'$'}KW" --file kioslaverc --group 'Proxy Settings' --key ProxyType 0 && echo "KDE: proxy turned off."
        else
          echo "KDE: the proxy setting is not TetherX's. Left it alone."
        fi
      fi
      # Ask running KDE apps to re-read the setting (KF5 and KF6 names).
      dbus-send --type=signal /KIO/Scheduler org.kde.KIO.Scheduler.reparseSlaveConfiguration string:'' >/dev/null 2>&1 || true
      dbus-send --type=signal /KIO/Scheduler org.kde.KIO.Scheduler.reparseConfiguration string:'' >/dev/null 2>&1 || true
    fi
    ;;
esac

if [ "${'$'}handled" = 0 ] && command -v gsettings >/dev/null 2>&1 &&
  gsettings list-keys org.gnome.system.proxy >/dev/null 2>&1; then
  handled=1
  if [ "${'$'}MODE" = on ]; then
    if gsettings set org.gnome.system.proxy autoconfig-url "${'$'}PAC" &&
      gsettings set org.gnome.system.proxy mode 'auto'; then
      echo "GNOME: proxy set to automatic: ${'$'}PAC"
    else
      echo "GNOME: could not change the proxy setting." >&2
    fi
  else
    if [ "${'$'}(gsettings get org.gnome.system.proxy autoconfig-url)" = "'${'$'}PAC'" ]; then
      gsettings set org.gnome.system.proxy mode 'none'
      gsettings reset org.gnome.system.proxy autoconfig-url
      echo "GNOME: proxy turned off."
    else
      echo "GNOME: the proxy setting is not TetherX's. Left it alone."
    fi
  fi
fi

if [ "${'$'}handled" = 0 ]; then
  echo "No GNOME or KDE proxy setting found. In your desktop's network settings, set the proxy to"
  echo "automatic (PAC) with this URL: ${'$'}PAC"
fi

echo
if [ "${'$'}MODE" = on ]; then
  echo "Terminal programs (curl, git, pip) ignore the desktop setting. To use the phone there"
  echo "too, add these lines to ~/.profile and open a new terminal:"
  echo "  export http_proxy=$proxy https_proxy=$proxy all_proxy=$socks"
  echo "  export no_proxy=$noProxy"
  echo "  export HTTP_PROXY=\${'$'}http_proxy HTTPS_PROXY=\${'$'}https_proxy ALL_PROXY=\${'$'}all_proxy NO_PROXY=\${'$'}no_proxy"
  echo "Undo later: ${linuxCommand(net, undo = true)}"
else
  echo "If you added the TetherX export lines to ~/.profile, remove them too."
fi
""".trimStart('\n')
    }
}
