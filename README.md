# TetherX

**TetherX** is an open-source, clean-room, zero-paywall USB tethering and reverse-tethering bridge for Linux and Android. Share your phone's cellular/Wi-Fi internet with Linux (**Forward Tether**), share your Linux workstation's Ethernet/VPN internet with your Android phone (**Reverse Tether**), and reach local services across a persistent virtual LAN—all **without root on Android**, **without `setuid root` or Electron bloat on Linux**, and **without consuming carrier mobile hotspot quota**.

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

---

## Why TetherX?

| Capability | TetherX | Proprietary Alternatives (e.g. Tetrd) |
| :--- | :--- | :--- |
| **Paywall / Licensing / Telemetry** | **100% Free & MIT Open Source** (zero auth, billing, NTP checks, or device caps) | 3-day trial, paid Pro tiers, device limits |
| **Desktop Footprint** | Single **~15–25 MB** native Go binary (`tetherx`) + standalone app window (`tetherx open`) | ~420 MB Electron/Chromium runtime |
| **Zero-`sudo` Desktop Routing** | **1-step `tetherx install-desktop`**: crash-safe **GNOME (`gsettings`) & KDE Plasma (`kioslaverc`)** auto-proxy routes Chrome/Firefox/apps automatically when plugged in | Requires manual proxy config or `setuid root` |
| **Privilege Model** | **Zero `setuid root`**; unprivileged Forward/Reverse/Desktop Proxy; optional 1-click `pkexec` / `setup-linux` `CAP_NET_ADMIN` `systemd` unit for full TUN (`tetherx0`) | `setuid root` core binary + `unconfined` AppArmor profile |
| **Hotspot Data Bypass** | **Native Android `Socket` + `DatagramSocket`** (`TTL=64`), non-DUN cellular `Network`, **phone-routed IP-literal DoH/DoT**, and **`User-Agent` + `Sec-CH-UA*` stealth** | Varies; often requires separate DNS workaround |
| **Transports** | **Triple Transport**: Pure-Go **ADB** (MTP-safe + auto-wake), **`libusb-1.0` AOA**, & **No-USB Wireless Mode** (Wi-Fi Direct + SPKI-pinned TLS 1.3 + automatic USB ↔ Wi-Fi failover) | AOA-only (disables MTP by default) |
| **Per-App Split Tunneling** | **Built-in** (`All`, `Exclude Selected`, `Include Selected`) | Unavailable |
| **Crash Recovery** | Atomic `netstate.json` & `proxystate.json` snapshots + `tetherx doctor --recover` | Manual cleanup on crash |

---

## How Carrier Hotspot Data Bypass Works

Carrier mobile-hotspot metering typically inspects four signals: IP packet **TTL/HL** decrements (e.g., `TTL=63` vs Android's native `TTL=64`), Android's **`NET_CAPABILITY_DUN`** tethering APN/network slice, unencrypted carrier DNS leaks, and plain-HTTP **`User-Agent`** headers (`Linux x86_64`, `Roku/...`, `APT-HTTP`, etc.). TetherX bypasses all four cleanly:

1. **Native Android Sockets (`TTL=64`):** All TCP/UDP connections forwarded from Linux are opened directly by `ForwardProxyEngine` inside the Android user-space process (`Socket` / `DatagramSocket`), so the Android kernel emits fresh packets with native **`TTL=64`** (identical to on-device apps).
2. **Regular Non-DUN Physical Network:** Android requests a standard `NET_CAPABILITY_INTERNET` + `NET_CAPABILITY_NOT_VPN` `Network` (never `NET_CAPABILITY_DUN`) and binds outbound sockets with `network.bindSocket`, keeping traffic on your regular cellular data path even during simultaneous Forward + Reverse Tether.
3. **Encrypted-Only Phone-Routed DNS (Port-53 Capture):** TetherX defaults to encrypted IP-literal DNS (`https://1.1.1.1/dns-query`, `https://8.8.8.8/dns-query`, `tls://1.1.1.1:853`, `tls://8.8.8.8:853`) and strictly ranks encrypted DoH/DoT ahead of any plaintext UDP/TCP fallback. Both UDP and TCP port `53` traffic hitting the TUN gateway (or any public DNS IP via TUN) is intercepted locally and tunneled through the phone's `OpenTCP` stream—preventing DNS leaks from the desktop or shared LAN/Wi-Fi devices.
4. **Transparent Plain-HTTP `User-Agent` & Client-Hints Masking:** On connect, the Android companion sends its native WebView mobile Chrome `User-Agent` (`WebSettings.getDefaultUserAgent`) in `HELLO`. Outbound plain-HTTP streams over TUN, SOCKS5, and HTTP proxy rewrite `User-Agent` and `Sec-CH-UA*` Client-Hints (`Sec-CH-UA-Platform`, `Sec-CH-UA-Mobile`, etc.) to match Android Chrome and strip proxy headers (`X-Forwarded-For`, `Via`, `Forwarded`, `X-Real-IP`, `Proxy-Connection`), while leaving TLS/SSH/binary streams untouched byte-for-byte.
5. **Cellular-Only Lock in Wireless Mode:** When **Wireless Mode (No USB)** is enabled, Android strictly locks outbound internet sockets to cellular data (`TRANSPORT_CELLULAR`, non-DUN) so traffic never loops back over Wi-Fi Direct and stays off mobile hotspot metering.

---

## Architecture Overview

```text
Linux Host (tetherx Go binary)                    Android Companion (dev.tetherx.app)
+-------------------------------+                 +-----------------------------------+
| Desktop App (tetherx open)    |                 | Material 3 Compose UI             |
| GNOME Auto-Proxy (gsettings)  |                 | TetherXService (VpnService)       |
| Optional tetherx0 TUN | SOCKS5|                 |   - Reverse Tether + Split Tunnel |
| gVisor dual-stack netstack    |                 | ForwardProxyEngine                |
| miekg/dns -> Phone Mux (DoH)  |                 |   - Bound to NOT_VPN Network      |
| TX v1 Multiplexer (256KiB win)|=== ADB / AOA ===|   - Native Sockets (TTL=64)       |
+-------------------------------+    USB Cable    +-----------------------------------+
```

- **Clean-room `TX` v1 Wire Protocol:** 12-byte big-endian framed multiplexer (`0x5458`), 2 MiB per-stream TCP flow control window, prioritized UDP/QUIC lane, gVisor CUBIC + SACK netstack, 256 KiB coalesced batching, zero-drop cellular radio handoff reset, and `2s`/`6s` USB (`3s`/`10s` Wi-Fi) keepalives.
- **MTP-Safe `auto` Transport & Seamless USB ↔ Wireless Failover:** Under default `auto`, TetherX prefers USB ADB (MTP-safe with auto-wake) and seamlessly falls back to paired **No-USB Wireless** sessions whenever unplugged.
- **Android Quick Settings Tile & Multi-Device Virtual LAN:** Toggle TetherX directly from Android's Quick Settings shade; active primary Forward Tether uplink fails over automatically on disconnect with deterministic IPs in `10.214.0.0/24` (`fd7e:7e40::/64`).

---

## Wireless Mode (No USB)

Use TetherX without any USB cable — even over your phone's **Mobile Hotspot** (without using your hotspot data quota):

1. Turn on **Mobile Hotspot** on your phone and toggle on **Wireless Mode (No USB)** in the **TetherX Android app** (locks outbound phone sockets strictly to normal non-DUN cellular data and starts a TLS 1.3 listener on port `17421`).
2. Connect your Linux laptop's Wi-Fi to your phone's hotspot (or Wi-Fi LAN).
3. Pair once by typing the **6-digit Pairing Code** shown on your phone into the **Web UI** (`Wireless Mode (No USB)` card) or running:
   ```bash
   tetherx pair 482910
   ```
   *(Advanced users can also pass a full `tetherx://pair?...` URI.)*
4. Once paired, TetherX automatically discovers your phone's current hotspot gateway IP and seamlessly switches between USB and Wireless without dropping your setup.

---

## Building from Source

### Prerequisites
- **Linux Desktop:** Go `1.26+`, `adb` (Android Platform Tools), optional `libusb-1.0-0-dev` for USB AOA support (`-tags aoa`).
- **Android Companion:** JDK `17` or `21` (note: Kotlin 2.0.21 requires `JAVA_HOME` set to JDK 17/21 rather than JDK 25+), Android SDK Platform `35` & Build-Tools `35.0.0`.

### 1. Build Desktop Binary (`tetherx`)

**Pure-Go build (ADB transport, zero cgo):**
```bash
CGO_ENABLED=0 go build -o tetherx ./cmd/tetherx
```

**Full build with USB AOA (`libusb-1.0`) support:**
```bash
go build -tags aoa -o tetherx ./cmd/tetherx
```

### 2. Build & Install Android App (`dev.tetherx.app`)

```bash
cd android
JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64 ./gradlew assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
```

---

## Quickstart

### 1-Step Desktop Install & Zero-`sudo` Auto-Proxy (Recommended)
Install the desktop application launcher, icon, and user `systemd` background service (`~/.local/share/applications/tetherx.desktop` + `~/.config/systemd/user/tetherx.service`):

```bash
# Install desktop launcher, icon, and user daemon service (no sudo required)
./tetherx install-desktop

# Launch TetherX standalone window (starts daemon automatically if needed)
./tetherx open
```

With default `mode = "forward"`:
- Plug in your Android phone over USB (with USB Debugging enabled); TetherX auto-wakes the companion app and connects without stealing your Wi-Fi or existing connections.
- Click **Turn On Browser & App Auto-Proxy (No Password)** in the desktop app (or set `auto_system_proxy = true`) on Linux GNOME desktops to atomically snapshot `org.gnome.system.proxy` to `proxystate.json` and route browsers/apps through `127.0.0.1:8080` (HTTP/HTTPS CONNECT) and `127.0.0.1:1080` (SOCKS5) automatically—restoring your exact previous proxy settings on toggle-off, unplug, `tetherx down`, exit, or crash recovery.
- Explicit proxy endpoints (`127.0.0.1:1080` SOCKS5, `127.0.0.1:8080` HTTP CONNECT) remain active for any CLI/app (`curl --socks5-hostname 127.0.0.1:1080 https://ifconfig.me`).

### Optional System-Wide TUN (`tetherx0`) for CLI, Games & Non-Proxy Apps
To route **all** Linux OS traffic (including raw TCP/UDP CLI tools, games, and containers) through `tetherx0`, either click **Install System TUN** in the TetherX Web UI (`pkexec` prompt) or run:

```bash
# Preview exact files & actions first:
./tetherx setup-linux --dry-run

# Install systemd unit (AmbientCapabilities=CAP_NET_ADMIN), udev & PolicyKit rules:
sudo ./tetherx setup-linux
sudo systemctl enable --now tetherx
```

When `tetherx0` TUN is active, TetherX uses kernel-level routing directly and keeps GNOME desktop proxy disabled.

If an unclean crash ever interrupts system-wide or GNOME proxy mode, recover your original host routes, DNS, and desktop proxy cleanly:
```bash
tetherx doctor --recover
sudo tetherx doctor --system --recover
```

---

## CLI Reference

| Command | Description |
| :--- | :--- |
| `tetherx install-desktop [--bin PATH] [--dry-run]` | Install desktop app icon, `.desktop` launcher, and user `systemd` service |
| `tetherx open [--no-browser]` | Start user daemon if needed and open TetherX in a standalone app window |
| `tetherx daemon [--system]` | Run the bridge daemon, proxies, phone-routed DNS engine, and Web UI (`http://127.0.0.1:17420`) |
| `tetherx up [serial] [--mode forward\|both\|reverse\|lan] [--transport auto\|adb\|aoa\|wifi]` | Connect and wake/configure a device |
| `tetherx pair <6-digit-code\|uri>` | Pair a phone for No-USB Wireless Mode (`482910` or `tetherx://pair?...`) |
| `tetherx down [serial]` | Disconnect a device (suppresses auto-reconnect until next `up` or replug) |
| `tetherx status [--json]` | Show daemon, primary uplink, RTT, TUN, GNOME proxy, and session stats |
| `tetherx devices [--json]` | List observed ADB / AOA devices |
| `tetherx forward <serial> <localPort:remotePort>` | Forward a local TCP port into a device's Virtual LAN IP |
| `tetherx logs [--limit N] [--follow]` | Show recent daemon events and DNS query/block logs |
| `tetherx doctor [--recover]` | Run diagnostics and optionally restore stale `netstate.json` / `proxystate.json` state |
| `tetherx setup-linux [--dry-run]` | Install least-privilege `systemd` (`CAP_NET_ADMIN`), `udev`, and PolicyKit configuration |

---

## Testing & Benchmarking

```bash
# Go tests (pure-Go and AOA race suite)
go test -race ./...
go test -tags aoa -race ./...
go vet ./...

# Android unit tests
cd android && JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64 ./gradlew testDebugUnitTest

# Live ADB throughput & latency benchmark
bash scripts/bench.sh
```

---

## License

MIT — see [LICENSE](LICENSE).
