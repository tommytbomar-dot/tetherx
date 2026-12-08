# TetherX

**TetherX** is a fast, lightweight, open-core **Windows, macOS, Linux, and Android** tethering and reverse-tethering bridge. Share your Android phone's cellular or Wi-Fi connection with your computer (**Forward Tether**), share your workstation's Ethernet or VPN with your phone (**Reverse Tether**), and reach devices over a persistent Virtual LAN — all **without Android root**, **without Electron bloat**, and **with zero telemetry**.

🌐 **Website & Downloads:** [tommytbomar-dot.github.io/tetherx](https://tommytbomar-dot.github.io/tetherx/) &bull; 📦 **Releases:** [GitHub Releases](https://github.com/tommytbomar-dot/tetherx/releases/latest)

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

---

## Free vs. TetherX Pro ($9.99 Lifetime)

| Feature | TetherX Free (Open Core) | TetherX Pro (**$9.99 one-time**) |
| :--- | :--- | :--- |
| **Unlimited USB Tethering** (ADB & USB AOA) | Included forever | Included forever |
| **Encrypted Phone-Routed DNS** (DoH / DoT + port-53 capture) | Included | Included |
| **Desktop Auto-Proxy** (Windows, macOS, GNOME/KDE) & Linux `tetherx0` TUN | Included | Included |
| **Forward, Reverse & Virtual LAN** (`10.214.0.0/24`) + Split Tunneling | Included | Included |
| **No-USB Wireless Mode** (TLS 1.3 Wi-Fi / Hotspot bridge + 6-digit pairing) | — | **Unlocked** |
| **Multi-Device Failover** (Simultaneous USB + Wireless uplinks) | — | **Unlocked** |
| **100% Offline Ed25519 License Key** (No subscriptions, no phone-home) | — | **Unlocked** |

Unlock Pro at [tommytbomar-dot.github.io/tetherx/#pricing](https://tommytbomar-dot.github.io/tetherx/#pricing) and activate offline in seconds:
```bash
tetherx activate "TXPRO-1.<payload>.<signature>"
```
*(Or paste your key into the Web Dashboard at `http://127.0.0.1:17420`.)*

---

## Why TetherX?

| Capability | TetherX | Proprietary Alternatives |
| :--- | :--- | :--- |
| **Licensing & Telemetry** | **Open Core MIT + $9.99 lifetime Pro**, 100% offline Ed25519 verification, zero telemetry | Subscriptions, mandatory accounts, device telemetry |
| **Desktop Footprint** | Single **~13 MB** native Go binary (`tetherx`) + local Web Dashboard (`127.0.0.1:17420`) | ~420 MB Electron/Chromium runtime |
| **Cross-Platform Desktop Auto-Proxy** | **Windows** (WinINET registry), **macOS** (`networksetup`), & **Linux** (GNOME `gsettings` / KDE `kioslaverc`) with crash-safe state restore | Often manual proxy config or root daemons |
| **Direct Phone Socket Tunnel** | **Native Android `Socket` + `DatagramSocket`** (`TTL=64`), cellular-direct non-DUN binding, **encrypted DoH/DoT DNS**, and **HTTP client normalization** | Often plaintext DNS or broken IPv6 |
| **Transports** | Pure-Go **ADB** (MTP-safe), **`libusb-1.0` AOA** (Linux), & **Wireless TLS 1.3** (Pro) | AOA-only (breaks MTP) |
| **Per-App Split Tunneling** | Built-in (`All`, `Exclude Selected`, `Include Selected`) | Unavailable |
| **Crash Recovery** | Atomic `netstate.json` & `proxystate.json` snapshots + `tetherx doctor --recover` | Manual network reset after crashes |

---

## How Direct Phone Socket Tunneling Works

1. **Native Android Sockets:** TCP and UDP flows opened through Forward Tether use user-space `Socket` and `DatagramSocket` handles inside the Android app, keeping latency low without root.
2. **Cellular Direct Lock:** Android explicitly requests a standard validated `NET_CAPABILITY_INTERNET` + `NET_CAPABILITY_NOT_VPN` `Network` and binds outbound sockets with `network.bindSocket`, keeping connections resilient even when Reverse Tether or Wireless Mode is active.
3. **Encrypted-Only Phone-Routed DNS:** Local port-53 UDP/TCP queries are captured at the host gateway/proxy and resolved via encrypted DoH (`https://1.1.1.1/dns-query`, `https://8.8.8.8/dns-query`) or DoT (`tls://1.1.1.1:853`) over the phone's `OpenTCP` stream.
4. **HTTP Client Header Normalization:** Plain-HTTP streams optionally normalize `User-Agent` and strip forwarding headers (`X-Forwarded-For`, `Via`, `Forwarded`, `X-Real-IP`), while TLS/SSH/binary streams pass through untouched byte-for-byte.

---

## Platform Quickstart

### 1. Android Companion (`tetherx-v1.1.0-android.apk`)
Install the APK from [Releases](https://github.com/tommytbomar-dot/tetherx/releases/latest), open **TetherX**, and tap **Start Sharing**. Keep USB Debugging enabled in Developer Options for USB mode.

### 2. Windows (`tetherx-windows-amd64.exe`)
Download `tetherx-windows-amd64.exe`, plug in your phone with ADB available in `PATH` (or in the same folder), and run:
```powershell
tetherx-windows-amd64.exe open
```
Enable **Auto-Proxy** in the Web Dashboard (`http://127.0.0.1:17420`) to route Windows browsers and apps through `127.0.0.1:8080` / `127.0.0.1:1080` automatically.

### 3. macOS (`tetherx-macos-arm64` / `tetherx-macos-amd64`)
```bash
chmod +x tetherx-macos-arm64
./tetherx-macos-arm64 open
```
Ensure `adb` is installed (`brew install android-platform-tools`). Auto-Proxy configures your active macOS Wi-Fi/Ethernet proxy via `networksetup` and cleanly restores it on disconnect.

### 4. Linux (`tetherx_1.1.0_amd64.deb` or `tetherx-linux-amd64`)
```bash
# Install via Debian package:
sudo dpkg -i tetherx_1.1.0_amd64.deb

# Or install user desktop launcher + systemd service without sudo:
tetherx install-desktop
tetherx open
```
For full OS-wide L3 routing (`tetherx0` TUN) on Linux:
```bash
sudo tetherx setup-linux
sudo systemctl enable --now tetherx
```

---

## Wireless Mode (No USB — TetherX Pro)

1. Activate your Pro key: `tetherx activate "TXPRO-1..."` (or use the Web UI).
2. Enable **Wireless Mode (No USB)** in the TetherX Android app and connect your computer's Wi-Fi to your phone or shared LAN.
3. Enter the **6-digit Pairing Code** shown on your phone in the Web Dashboard or CLI:
   ```bash
   tetherx pair 482910
   ```

---

## Building from Source

### Prerequisites
- **Go `1.26+`**, optional `libusb-1.0-0-dev` on Linux for AOA (`-tags aoa`), and `adb`.
- **Android Companion:** JDK `17` or `21`, Android SDK Platform `35` & Build-Tools `35.0.0`.

```bash
# Pure-Go desktop build (Windows / macOS / Linux):
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tetherx ./cmd/tetherx

# Linux full build with USB AOA:
go build -trimpath -ldflags="-s -w" -tags aoa -o tetherx ./cmd/tetherx

# Android APK:
cd android && JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64 ./gradlew assembleDebug
```

---

## CLI Reference

| Command | Description |
| :--- | :--- |
| `tetherx activate "<TXPRO-1...>"` | Verify offline & activate a TetherX Pro license key |
| `tetherx license [--deactivate]` | Show current Free/Pro edition & order metadata (or deactivate) |
| `tetherx install-desktop [--bin PATH] [--dry-run]` | Install Linux desktop launcher, icon, and user `systemd` service |
| `tetherx open [--no-browser]` | Start daemon if needed and open TetherX control window |
| `tetherx daemon [--system]` | Run bridge daemon, proxies, DNS engine, and Web UI (`http://127.0.0.1:17420`) |
| `tetherx up [serial] [--mode forward\|both\|reverse\|lan] [--transport auto\|adb\|aoa\|wifi]` | Connect and configure a device |
| `tetherx pair <6-digit-code\|uri>` | Pair a wireless peer (requires Pro) |
| `tetherx down [serial]` | Disconnect a device |
| `tetherx status [--json]` | Show daemon, uplink, RTT, TUN/Auto-Proxy, and license status |
| `tetherx devices [--json]` | List observed ADB / AOA devices |
| `tetherx logs [--limit N] [--follow]` | Show recent daemon events and DNS query logs |
| `tetherx doctor [--recover]` | Diagnose & recover stale routing or proxy snapshots |
| `tetherx setup-linux [--dry-run]` | Install Linux least-privilege `systemd` (`CAP_NET_ADMIN`) & `udev` rules |

---

## Testing & Verification

```bash
go vet ./... && go vet -tags aoa ./...
go test -race ./... && go test -tags aoa -race ./...
cd android && JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64 ./gradlew testDebugUnitTest
```

---

## License

Open-core codebase licensed under MIT — see [LICENSE](LICENSE).
