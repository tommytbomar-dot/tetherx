<div align="center">

<img src="docs/og-card.png" alt="TetherX v1.5.0 — Private USB & Wireless Tethering" width="100%" />

# TetherX

**Unlimited USB tethering free forever. One-time $9.99 Pro unlocking 13+ wireless, bonding, routing, and privacy superpowers — zero bloat, zero subscriptions, zero telemetry.**

[![Release v1.5.0](https://img.shields.io/badge/Release-v1.5.0-38bdf8?style=flat-square)](https://github.com/tommytbomar-dot/tetherx/releases/tag/v1.5.0)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20macOS%20%7C%20Linux%20%7C%20Android%20%7C%20iOS-818cf8?style=flat-square)](#downloads-v150)
[![Zero Telemetry](https://img.shields.io/badge/Telemetry-0%20Bytes-34d399?style=flat-square)](https://tommytbomar-dot.github.io/tetherx/privacy.html)
[![SHA-256 Verified](https://img.shields.io/badge/Checksums-SHA--256%20Verified-fbbf24?style=flat-square)](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/SHA256SUMS.txt)

[Website & Download Center](https://tommytbomar-dot.github.io/tetherx/) &bull; [Upgrade to Pro ($9.99 One-Time)](https://tommytbomar-dot.github.io/tetherx/upgrade.html) &bull; [iOS Setup Guide](https://tommytbomar-dot.github.io/tetherx/ios.html) &bull; [Privacy Policy](https://tommytbomar-dot.github.io/tetherx/privacy.html) &bull; [Report an Issue](https://github.com/tommytbomar-dot/tetherx/issues)

</div>

---

## Why Switch to TetherX?

TetherX replaces clunky tethering apps, recurring subscriptions, and bloated Electron wrappers with a compact **~13 MB native engine** across Windows, macOS, Linux, Android, and iOS — **no root required, no accounts, no cloud relay servers**.

### Head-to-Head Comparison

| Capability | **TetherX** | PdaNet+ | EasyTether | Tetrd | NetShare | PairVPN |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **Free USB Mode** | **Unlimited, zero disconnects** | Periodic disconnects | Blocks HTTPS/SSL | Limited | No USB mode | Tunnel relay |
| **Full HTTPS / SSL / Gaming (Free)** | **Yes** | Limited free | **No (Pro only)** | Yes | Proxy only | Yes |
| **Pricing Model** | **$9.99 one-time** (1 key = PC + phone) | ~$7.95 (legacy app) | $9.99 (dated UI) | Subscription / fee | Ad-supported / paid | Free w/ limits |
| **No-USB TLS 1.3 Wireless + QR Pairing** | **Yes (Pro)** | Legacy Wi-Fi Direct | No | No | Wi-Fi Direct only | Paired VPN |
| **Multi-Phone Bonding & Auto-Failover** | **Yes (Pro)** | No | No | No | No | No |
| **Reverse Tether (PC → Phone)** | **Yes (Pro)** | No | No | Partial | No | Yes |
| **Encrypted DoH / DoT DNS (Free)** | **Yes** | No | No | No | No | No |
| **Standalone Hotspot (No PC Needed)** | **Yes (Pro)** | Yes | No | No | Yes | No |
| **Linux TUN (`tetherx0`) + Auto-Proxy** | **Yes (Win/Mac/Linux)** | Windows only | Older drivers | Partial | Manual proxy | No TUN router |
| **Privacy Shield / Smooth QoS / Data Caps** | **Yes (Pro)** | No | No | No | No | No |
| **Throttle Test + Latency Profiler** | **Yes (Pro)** | No | No | No | No | No |
| **Local AI Copilot & MCP Server** | **Yes (Pro)** | No | No | No | No | No |
| **Zero Telemetry & Offline Ed25519 Key** | **Yes** | Legacy licensing | Legacy licensing | Account / telemetry | Ads / trackers | External relay |
| **iOS Companion & Android TV Receiver** | **FREE (No double-charge)** | No | No | No | Limited | Limited |

---

## Free vs. TetherX Pro ($9.99 One-Time)

**1 `TXPRO-1` key unlocks both your PC and your phone for life** — no subscriptions, no accounts, no license server phone-home. iOS Companion (`dev.tetherx.ios` & `.mobileconfig`) and Android TV Client Mode receiver remain **100% free** with zero double-charging.

| Feature | TetherX Free (**$0 Forever**) | TetherX Pro (**$9.99 One-Time**) |
| :--- | :---: | :---: |
| **Unlimited USB-to-PC Forward Tether** (ADB & USB AOA, zero disconnects) | Included | Included |
| **Full HTTPS / SSL / SSH / Gaming Traffic** | Included | Included |
| **Encrypted Phone-Routed DNS** (DoH / DoT + port-53 capture) | Included | Included |
| **Local SOCKS5 (`1080`) & HTTP (`8080`) Proxy + Web Dashboard (`17420`)** | Included | Included |
| **iOS Companion App & 1-Tap `.mobileconfig` Profile** | **Included Free** | **Included Free** |
| **Android TV Receiver (Client Mode)** | **Included Free** | **Included Free** |
| **SHA-256 Verified Downloads & Ed25519-Signed Updates** | Included | Included |
| **No-USB Wireless Mode** (SPKI-pinned TLS 1.3 Wi-Fi / Hotspot bridge) | — | **Unlocked** |
| **QR & 6-Digit Instant Local Wireless Pairing** | — | **Unlocked** |
| **Multi-Device Smart Bonding** (`auto` / `spread` uplink aggregation) | — | **Unlocked** |
| **Automatic Failover** (backup internet when no phone responds) | — | **Unlocked** |
| **Standalone Wi-Fi Direct Hotspot** (`DIRECT-TX-...`, no PC software) | — | **Unlocked** |
| **Reverse Tether** (share PC Ethernet / VPN with Android) | — | **Unlocked** |
| **Virtual LAN Peer Mesh** (`10.214.0.0/24`) | — | **Unlocked** |
| **Per-App Split Tunneling** (`All` / `Exclude` / `Include`) | — | **Unlocked** |
| **Crash-Safe Desktop Auto-Proxy** (WinINET, macOS `networksetup`, GNOME/KDE) | — | **Unlocked** |
| **Linux L3 `tetherx0` TUN & Laptop Wi-Fi Gateway** (`tetherx gateway`) | — | **Unlocked** |
| **Smooth Mode QoS** (anti-bufferbloat for calls & gaming) | — | **Unlocked** |
| **Data Budget Caps, Per-Client Tracking & Alerts** (`tetherx data`) | — | **Unlocked** |
| **Privacy Shield & Survival Mode DNS Filtering** (`tetherx shield`) | — | **Unlocked** |
| **Carrier Throttle Test & Bufferbloat Latency Profiler** | — | **Unlocked** |
| **AI Copilot & Local MCP Server** (`tetherx ask`, `tetherx mcp`) | — | **Unlocked** |

### Unlock Pro in 3 Steps (Cash App `$tommybomar`)

| Tier | Price (One-Time) | What You Get |
| :--- | :--- | :--- |
| **Pro Lifetime** | [**$9.99**](https://cash.app/$tommybomar/9.99) | 1 offline `TXPRO-1` key (unlocks your PC + phone forever) |
| **Supporter** | [**$19.99**](https://cash.app/$tommybomar/19.99) | Everything in Pro + directly funds Play & Apple Developer store releases |
| **Team / Founder 5-Pack** | [**$39.99**](https://cash.app/$tommybomar/39.99) | 5 independent offline `TXPRO-1` keys for your team or household |

Use the **offline QR checkout** at [**tommytbomar-dot.github.io/tetherx/upgrade.html**](https://tommytbomar-dot.github.io/tetherx/upgrade.html), include your Reference ID + delivery email in the Cash App note, and activate offline:

```bash
tetherx activate "TXPRO-1.<payload>.<signature>"
```

*(Or paste your key into the Web Dashboard at `http://127.0.0.1:17420` or the Android app settings.)*

---

## Downloads (v1.5.0)

**1-Line Linux / macOS Installer (SHA-256 verified automatically):**

```sh
curl -fsSL https://tommytbomar-dot.github.io/tetherx/install.sh | sh
```

| Platform | Asset | Download |
| :--- | :--- | :--- |
| **Windows 10/11 (x64)** | Installer (recommended, per-user) | [TetherX-Setup-1.5.0-x64.exe](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/TetherX-Setup-1.5.0-x64.exe) |
| **Windows 10/11 (x64)** | Portable standalone CLI | [tetherx-windows-amd64.exe](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/tetherx-windows-amd64.exe) |
| **macOS 12+ (Universal)** | App bundle (Apple Silicon + Intel) | [TetherX-1.5.0-universal.dmg](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/TetherX-1.5.0-universal.dmg) |
| **macOS 12+ (Apple Silicon)** | Standalone `arm64` CLI | [tetherx-macos-arm64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/tetherx-macos-arm64) |
| **macOS 12+ (Intel)** | Standalone `amd64` CLI | [tetherx-macos-amd64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/tetherx-macos-amd64) |
| **Linux (Debian/Ubuntu)** | `.deb` package (desktop entry + rules) | [tetherx_1.5.0_amd64.deb](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/tetherx_1.5.0_amd64.deb) |
| **Linux (`amd64` + AOA)** | Standalone binary | [tetherx-linux-amd64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/tetherx-linux-amd64) |
| **Linux (`arm64`)** | Standalone binary | [tetherx-linux-arm64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/tetherx-linux-arm64) |
| **Android 8.0+ / TV** | Direct companion APK | [TetherX-1.5.0-android.apk](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/TetherX-1.5.0-android.apk) |
| **iPhone & iPad (iOS 16+)** | AltStore / SideStore IPA (FREE) | [TetherX-1.5.0-iOS-unsigned.ipa](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/TetherX-1.5.0-iOS-unsigned.ipa) |
| **Checksums & Metadata** | Integrity manifest | [SHA256SUMS.txt](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/SHA256SUMS.txt) &bull; [latest.json](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.5.0/latest.json) |

> **iOS $0 Instant Setup:** On iPhone or iPad joined to a TetherX host's Wi-Fi Direct network, open `http://192.168.49.1:8282/tetherx.mobileconfig` in Safari — no computer or Apple Developer account needed. See the [iOS Setup Guide](https://tommytbomar-dot.github.io/tetherx/ios.html).

---

## Screenshots

<p align="center">
  <img src="assets/screenshots/1.png" alt="TetherX Android Dashboard" width="23%" />
  <img src="assets/screenshots/2.png" alt="TetherX Connection & Speed" width="23%" />
  <img src="assets/screenshots/3.png" alt="TetherX Wireless & Hotspot" width="23%" />
  <img src="assets/screenshots/4.png" alt="TetherX Diagnostics & Settings" width="23%" />
</p>

---

## Quickstart

### 1. Free USB Tethering (All Platforms)
1. Install **TetherX** on your Android phone (`TetherX-1.5.0-android.apk`) and enable **USB Debugging** in Developer Options.
2. Connect your phone via USB and run `tetherx open` (or launch **TetherX** from Applications / Start Menu).
3. Point browsers or apps at `127.0.0.1:8080` (HTTP) / `127.0.0.1:1080` (SOCKS5) — or unlock Pro for 1-click system Auto-Proxy and full Linux `tetherx0` TUN routing.

### 2. Verify Any Download with SHA-256
```sh
sha256sum -c SHA256SUMS.txt --ignore-missing
```

### 3. macOS Gatekeeper Tip
Community macOS builds are unsigned until Apple Developer notarization is funded. After dragging `TetherX.app` to Applications, clear the quarantine attribute once:
```sh
xattr -dr com.apple.quarantine /Applications/TetherX.app
brew install android-platform-tools
```

---

## Support, Security & Legal

- **Bug Reports & Feature Requests:** [GitHub Issues](https://github.com/tommytbomar-dot/tetherx/issues)
- **Security Policy:** See [SECURITY.md](SECURITY.md) (report vulnerabilities privately via GitHub Security Advisories)
- **Code of Conduct:** See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)
- **Privacy Policy:** Zero telemetry, zero accounts, zero remote VPN servers — [tommytbomar-dot.github.io/tetherx/privacy.html](https://tommytbomar-dot.github.io/tetherx/privacy.html)
- **License:** Proprietary Freeware + Pro EULA — see [LICENSE](LICENSE) and [Terms of Service](https://tommytbomar-dot.github.io/tetherx/terms.html)
