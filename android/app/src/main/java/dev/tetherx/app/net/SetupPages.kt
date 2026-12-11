package dev.tetherx.app.net

/**
 * HTML for the one-tap setup page (`/`, `/setup`) and the TV page (`/tv`). Self-contained:
 * inline CSS and a few lines of inline script, no external resources (the guest has no
 * internet until setup is done). Pure Kotlin; see [SetupProfiles] for the artifacts.
 */
object SetupPages {

    /** HTML text/attribute escaping. */
    fun htmlEscape(s: String): String {
        val sb = StringBuilder(s.length + 16)
        for (c in s) {
            when (c) {
                '&' -> sb.append("&amp;")
                '<' -> sb.append("&lt;")
                '>' -> sb.append("&gt;")
                '"' -> sb.append("&quot;")
                '\'' -> sb.append("&#39;")
                else -> sb.append(c)
            }
        }
        return sb.toString()
    }

    private const val STYLE = """
:root{color-scheme:light dark;--bg:#0b0f14;--fg:#e6edf3;--card:#121922;--code:#1a222d;--acc:#2f81f7;--warn:#f0a35e;--dim:#9aa7b4}
@media (prefers-color-scheme:light){:root{--bg:#f6f8fa;--fg:#1f2328;--card:#fff;--code:#eef1f4;--acc:#0969da;--warn:#9a6700;--dim:#59636e}}
body{font:16px/1.45 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;background:var(--bg);color:var(--fg);margin:0 auto;padding:16px;max-width:680px}
h1{font-size:1.4em;margin:.3em 0}h2{font-size:1.05em;margin:1.4em 0 .4em}a{color:var(--acc)}
details{background:var(--card);border-radius:12px;padding:10px 14px;margin:10px 0}
summary{cursor:pointer;font-weight:600;padding:4px 0}
.badge{background:var(--acc);color:#fff;border-radius:10px;padding:1px 8px;font-size:.75em;margin-left:6px}
.btn{display:block;text-align:center;background:var(--acc);color:#fff;text-decoration:none;font-weight:600;padding:14px;border-radius:12px;margin:10px 0}
code{background:var(--code);padding:2px 6px;border-radius:6px;word-break:break-all}
.cmd{display:flex;gap:8px;align-items:flex-start;margin:6px 0 10px}
.cmd code{flex:1;display:block;padding:8px;white-space:pre-wrap;font-size:.82em;-webkit-user-select:all;user-select:all}
button{background:var(--acc);color:#fff;border:0;border-radius:8px;padding:8px 12px;font:inherit;font-size:.9em}
.dim{color:var(--dim);font-size:.92em}.warn{color:var(--warn)}li{margin:6px 0}
"""

    // Copy without the async clipboard API: it needs a secure context, and this page is
    // plain http on a LAN address. The command text is also select-all on tap.
    private const val SCRIPT = """
function cp(id,b){var t=document.getElementById(id).textContent,ok=false;
try{var a=document.createElement('textarea');a.value=t;a.setAttribute('readonly','');a.style.position='fixed';a.style.opacity='0';
document.body.appendChild(a);a.select();a.setSelectionRange(0,t.length);ok=document.execCommand('copy');document.body.removeChild(a)}catch(e){}
b.textContent=ok?'Copied':'Select it and copy';}
(function(){var b=document.body;if(b.getAttribute('data-os')!=='mac'||!(navigator.maxTouchPoints>1))return;
var i=document.getElementById('ios'),m=document.getElementById('mac'),g=m&&m.querySelector('.badge');if(!i||!m)return;
i.open=true;m.open=false;if(g)i.querySelector('summary').appendChild(g);m.parentNode.insertBefore(i,m);})();
"""

    private fun code(value: String) = "<code>${htmlEscape(value)}</code>"

    private fun copyBlock(id: String, value: String) =
        "<div class=\"cmd\"><code id=\"$id\">${htmlEscape(value)}</code>" +
            "<button type=\"button\" onclick=\"cp('$id',this)\">Copy</button></div>"

    private fun section(os: ClientOs, detected: Boolean, body: String): String {
        val badge = if (detected) " <span class=\"badge\">This device</span>" else ""
        return "<details id=\"${os.anchor}\"${if (detected) " open" else ""}>" +
            "<summary>${htmlEscape(os.label)}$badge</summary>\n$body\n</details>\n"
    }

    /** Setup page: the detected device's section first and open, all others collapsed below. */
    fun buildSetupPage(net: SetupNetwork, detected: ClientOs): String {
        val ssid = htmlEscape(net.ssid.ifBlank { "the TetherX Wi-Fi" })
        val host = htmlEscape(net.safeHost)
        val port = net.httpPort.toString()
        val pac = net.pacUrl
        val applePac = net.applePacUrl

        val profileButton = if (net.ready) {
            "<a class=\"btn\" href=\"${SetupProfiles.PATH_MOBILECONFIG}\">Install Wi-Fi + proxy profile</a>"
        } else {
            "<p class=\"warn\">The phone's Wi-Fi name isn't ready yet. Reload this page in a moment.</p>"
        }

        val sections = linkedMapOf<ClientOs, String>()
        sections[ClientOs.IOS] = """
<p>One profile joins this Wi-Fi and sets its proxy.</p>
$profileButton
<ol>
<li>Open this page in <b>Safari</b>, tap the button, then <b>Allow</b>.</li>
<li>Open <b>Settings</b>, tap <b>Profile Downloaded</b> near the top, then <b>Install</b> and enter your passcode. Do it within 8 minutes or iOS deletes the download.</li>
<li>&ldquo;Not Verified&rdquo; is normal: the profile isn't signed.</li>
</ol>
<p class="dim">Undo: Settings &rsaquo; General &rsaquo; VPN &amp; Device Management &rsaquo; TetherX &rsaquo; Remove Profile (this also forgets the Wi-Fi).
Without a profile: Settings &rsaquo; Wi-Fi &rsaquo; (i) next to $ssid &rsaquo; Configure Proxy &rsaquo; Automatic, URL:</p>
${copyBlock("ios-pac", applePac)}
""".trim()
        sections[ClientOs.MAC] = """
<p>One profile joins this Wi-Fi and sets its proxy.</p>
$profileButton
<ol>
<li>Click the button. The profile downloads.</li>
<li>Open <b>System Settings</b> &rsaquo; General &rsaquo; <b>Device Management</b> (older macOS: System Preferences &rsaquo; Profiles).</li>
<li>Double-click <b>TetherX</b>, click <b>Install</b> and enter your Mac password.</li>
</ol>
<p class="dim">Undo: remove the TetherX profile there. Without a profile: System Settings &rsaquo; Wi-Fi &rsaquo; Details next to $ssid &rsaquo; Proxies &rsaquo; <b>Automatic proxy configuration</b>, URL:</p>
${copyBlock("mac-pac", applePac)}
""".trim()
        sections[ClientOs.WINDOWS] = """
<ol>
<li>Right-click <b>Start</b> &rsaquo; <b>Terminal</b> (or <b>Windows PowerShell</b>). No admin needed.</li>
<li>Copy this line, paste it there (right-click or Ctrl+V) and press <b>Enter</b>. It should print &ldquo;TetherX proxy ON&rdquo;.</li>
</ol>
${copyBlock("win-on", SetupProfiles.windowsOnCommand(net))}
<p>It sets this user's <b>Use setup script</b> proxy to ${code(pac)}. If a browser still has no internet, close and reopen it.</p>
<p class="dim">Undo (puts back any setup script you had before):</p>
${copyBlock("win-off", SetupProfiles.windowsOffCommand(net))}
<p class="dim"><b>Can't paste?</b> Settings &rsaquo; Network &amp; internet &rsaquo; Proxy &rsaquo; <b>Use setup script</b> (Windows 11: click Set up): turn it on, Script address ${code(pac)}, Save.
(Shortcut: Win+R, type ${code("ms-settings:network-proxy")}.)</p>
<p class="dim"><b>Last resort:</b> <a href="${SetupProfiles.PATH_WINDOWS_CMD}">tetherx-windows.cmd</a> (undo: <a href="${SetupProfiles.PATH_WINDOWS_UNDO_CMD}">tetherx-windows-undo.cmd</a>).
<span class="warn">Windows 11 with Smart App Control on blocks downloaded .cmd files with no way around it; use the paste or Settings method instead.</span>
Otherwise, if Windows says &ldquo;Windows protected your PC&rdquo;, click More info &rsaquo; Run anyway.</p>
<p class="dim">Optional, for Windows Update and other services (administrator Terminal):</p>
${copyBlock("win-admin", SetupProfiles.windowsAdminOnCommand(net))}
<p class="dim">Undo: ${code(SetupProfiles.WINDOWS_ADMIN_OFF_COMMAND)}. All commands as text: <a href="${SetupProfiles.PATH_WINDOWS_TXT}">windows.ps1.txt</a></p>
""".trim()
        sections[ClientOs.ANDROID] = """
<p>Android can't take a proxy from a web page or QR code, so this is one short manual step.</p>
<ol>
<li>To join: on the TetherX phone tap <b>Show QR</b>, then on this device open Settings &rsaquo; Wi-Fi and tap the QR icon (or use the camera) to scan <b>Scan to join</b>.</li>
<li>Long-press <b>$ssid</b> (or tap its gear) &rsaquo; Modify / Edit &rsaquo; <b>Advanced options</b> &rsaquo; Proxy &rsaquo; <b>Proxy Auto-Config</b>, PAC URL:
${copyBlock("android-pac", pac)}
No Auto-Config option? Choose <b>Manual</b>: host ${code(net.safeHost)}, port ${code(port)}.</li>
<li>If Android says the Wi-Fi has <b>no internet</b>, tap <b>Stay connected</b>. If apps still use mobile data, turn mobile data off on this device.</li>
</ol>
<p class="dim">${clientModeNote()}</p>
""".trim()
        sections[ClientOs.CHROMEOS] = """
<ol>
<li>Settings &rsaquo; Network &rsaquo; Wi-Fi &rsaquo; <b>$ssid</b> &rsaquo; <b>Proxy</b>.</li>
<li>If the proxy settings are greyed out, first turn on <b>Allow proxies for shared networks</b>.</li>
<li>Connection type <b>Automatic proxy configuration</b>, URL:
${copyBlock("cros-pac", pac)}</li>
</ol>
<p class="dim">Linux apps on the Chromebook don't use this setting; in their terminal, use the <code>export</code> lines from the Linux section.</p>
""".trim()
        sections[ClientOs.LINUX] = """
<p>Paste in a terminal (as yourself, not sudo). It sets GNOME or KDE to the phone's proxy and prints lines for terminal programs:</p>
${copyBlock("linux-on", SetupProfiles.linuxCommand(net, undo = false))}
<p class="dim">Undo:</p>
${copyBlock("linux-off", SetupProfiles.linuxCommand(net, undo = true))}
<p class="dim">Read it first: <a href="${SetupProfiles.PATH_LINUX}">linux.sh</a>. By hand: Settings &rsaquo; Network &rsaquo; Proxy &rsaquo; Automatic, URL ${code(pac)}.</p>
""".trim()
        sections[ClientOs.TV] = """
<p><b>There is no one-tap setup for TVs and consoles.</b> They can use the phone only through a proxy setting, and even then online games, voice chat and apps that ignore the proxy won't work.</p>
<ul>
<li><b>Fire TV / Google TV / Android TV</b>: <a href="${SetupProfiles.PATH_TV}">TV page</a> (open ${code(net.tvUrl)} in the Downloader app).
Or from a computer with adb: ${code("adb shell settings put global http_proxy ${net.proxy}")}, undo ${code("adb shell settings put global http_proxy :0")}.</li>
<li><b>PlayStation 4 / 5</b>: Settings &rsaquo; Network &rsaquo; Set Up Internet Connection &rsaquo; $ssid &rsaquo; Advanced Settings &rsaquo; Proxy Server &rsaquo; <b>Use</b>: address ${code(net.safeHost)}, port ${code(port)}. Store and downloads may work; online play won't.</li>
<li><b>Nintendo Switch</b>: System Settings &rsaquo; Internet &rsaquo; Internet Settings &rsaquo; $ssid &rsaquo; Change Settings &rsaquo; Proxy Settings &rsaquo; <b>On</b>: server ${code(net.safeHost)}, port ${code(port)}. The connection test may still fail.</li>
<li class="warn"><b>Xbox, Roku, most Samsung / LG TVs</b> have no proxy setting and can't use the phone this way.</li>
</ul>
""".trim()
        sections[ClientOs.UNKNOWN] = """
<ul>
<li>Automatic proxy (PAC) URL: ${code(pac)}</li>
<li>Manual HTTP proxy: server ${code(net.safeHost)}, port ${code(port)}</li>
<li>SOCKS5, for apps that ask for it: ${code("${net.safeHost}:${net.socksPort}")}</li>
</ul>
""".trim()

        val order = listOf(detected) + sections.keys.filter { it != detected }
        val body = order.joinToString("") { os -> section(os, os == detected, sections.getValue(os)) }

        return """<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>TetherX setup</title>
<style>$STYLE</style>
</head><body data-os="${detected.anchor}">
<h1>Use this phone's internet</h1>
<p>You're on <b>$ssid</b>. One more step sends this device's web traffic through the phone ($host).
We guessed your device; others are below.</p>
$body
<h2>What won't work</h2>
<ul class="dim">
<li>This Wi-Fi has no direct internet, so anything that ignores the proxy gets <b>no connection</b>: online games, game voice chat and some call apps (UDP), and apps with their own networking.</li>
<li>iPhone, iPad, Mac: iCloud sync and Photos, Siri, FaceTime and iMessage calls, and some App Store downloads may fail. Apple doesn't support proxies for most of those.</li>
<li>Your device may label this Wi-Fi &ldquo;No internet&rdquo;. That's expected; stay connected.</li>
</ul>
<script>$SCRIPT</script>
</body></html>
"""
    }

    private fun clientModeNote(): String = if (SetupProfiles.CLIENT_MODE_AVAILABLE) {
        "Apps that ignore the proxy (most games, some video apps) need TetherX client mode: install " +
            "<a href=\"${SetupProfiles.PATH_APK}\">TetherX</a> on this device and turn on client mode (Android 10 or newer)."
    } else {
        "Apps that ignore Android's proxy setting (most games, some video apps) won't connect. " +
            "A TetherX client mode that covers every app isn't in this version yet."
    }

    /** Big-text page for TV browsers and the Downloader app: one focused download button. */
    fun buildTvPage(net: SetupNetwork): String {
        val apk = htmlEscape(net.apkUrl)
        val host = htmlEscape(net.safeHost)
        val port = net.httpPort.toString()
        val clientMode = if (SetupProfiles.CLIENT_MODE_AVAILABLE) {
            "<p>After installing, open TetherX and choose <b>client mode</b>. Every app then uses the phone; no proxy setting needed. " +
                "Needs Android 10 or newer: on older Fire TV sticks (3rd Gen, Lite, 4K Max 1st Gen) use the proxy setting below.</p>"
        } else {
            "<p class=\"warn\">This TetherX version has no TV client mode yet, so the app alone won't share the phone's internet. " +
                "Set the TV's proxy instead (below).</p>"
        }
        return """<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>TetherX for TV</title>
<style>
body{font:22px/1.45 system-ui,sans-serif;background:#0b0f14;color:#e6edf3;margin:0 auto;padding:28px;max-width:960px}
h1{font-size:1.5em;margin:.2em 0}h2{font-size:1.1em;margin:1.2em 0 .3em}code{background:#1a222d;padding:2px 8px;border-radius:6px}
.btn{display:inline-block;background:#2f81f7;color:#fff;text-decoration:none;font-weight:700;padding:18px 32px;border-radius:14px;margin:12px 0;outline:none}
.btn:focus{box-shadow:0 0 0 6px #fff}.warn{color:#f0a35e}li{margin:6px 0}
</style></head><body>
<h1>TetherX for TV</h1>
<a id="dl" class="btn" href="${SetupProfiles.PATH_APK}" tabindex="0">Download TetherX.apk</a>
<p>Download address: <code>$apk</code></p>
$clientMode
<h2>Fire TV</h2>
<ol>
<li>Settings &rsaquo; My Fire TV &rsaquo; About: click the device name 7 times to turn on Developer options.</li>
<li>Install <b>Downloader</b> (search for it on the home screen).</li>
<li>Settings &rsaquo; My Fire TV &rsaquo; Developer options &rsaquo; Install unknown apps &rsaquo; <b>Downloader: On</b>.</li>
<li>In Downloader, enter <code>$apk</code> and install.</li>
</ol>
<p>Newer Fire TV sticks running Vega OS can't install Android apps. If Downloader is missing from the Install unknown apps list (a known Fire OS bug), update Fire OS or use another installer.</p>
<h2>Google TV / Android TV</h2>
<ol>
<li>Install <b>Downloader</b> from the Play Store.</li>
<li>Settings &rsaquo; Apps &rsaquo; Security &amp; restrictions &rsaquo; Unknown sources (or Special app access &rsaquo; Install unknown apps) &rsaquo; <b>Downloader: On</b>.</li>
<li>In Downloader, enter <code>$apk</code> and install.</li>
</ol>
<h2>Proxy setting</h2>
<ul>
<li>Google TV / Android TV: Settings &rsaquo; Network &amp; Internet &rsaquo; this Wi-Fi &rsaquo; Proxy settings &rsaquo; <b>Manual</b>: host <code>$host</code>, port <code>$port</code>.</li>
<li>Fire TV: Developer Tools menu (hold Select and Down for 4 seconds, then press Menu) &rsaquo; Network Proxy &rsaquo; host <code>$host</code>, port <code>$port</code>.</li>
</ul>
<p>Apps that ignore the proxy setting, and online games, won't work through it.</p>
<script>var d=document.getElementById('dl');if(d)d.focus();</script>
</body></html>
"""
    }
}
