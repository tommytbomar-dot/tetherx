<div align="center">

<img src="docs/og-card.png" alt="TetherX v1.8.0 — Private USB & Wireless Tethering" width="100%" />

# TetherX

**Unlimited USB tethering free forever. One-time $9.99 Pro unlocking wireless, bonding, routing, own-link RF placement, TetherDrop P2P, gaming, and privacy superpowers — zero bloat, zero subscriptions, zero telemetry.**

[![Release v1.8.0](https://img.shields.io/badge/Release-v1.8.0-38bdf8?style=flat-square)](https://github.com/tommytbomar-dot/tetherx/releases/tag/v1.8.0)
[![Platforms](https://img.shields.io/badge/Platforms-Windows%20%7C%20macOS%20%7C%20Linux%20%7C%20Android%20%7C%20iOS-818cf8?style=flat-square)](#downloads-v180)
[![Zero Telemetry](https://img.shields.io/badge/Telemetry-0%20Bytes-34d399?style=flat-square)](https://tommytbomar-dot.github.io/tetherx/privacy.html)
[![SHA-256 Verified](https://img.shields.io/badge/Checksums-SHA--256%20Verified-fbbf24?style=flat-square)](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/SHA256SUMS.txt)

[Website & Download Center](https://tommytbomar-dot.github.io/tetherx/) &bull; [Upgrade to Pro ($9.99 One-Time)](https://tommytbomar-dot.github.io/tetherx/upgrade.html) &bull; [iOS Setup Guide](https://tommytbomar-dot.github.io/tetherx/ios.html) &bull; [OpenWrt Guide](https://tommytbomar-dot.github.io/tetherx/openwrt.html) &bull; [Privacy Policy](https://tommytbomar-dot.github.io/tetherx/privacy.html) &bull; [Report an Issue](https://github.com/tommytbomar-dot/tetherx/issues)

</div>

---

## What's New in v1.8.0 — Terminal UI, Live Flow/DNS Tap & Region Radar

- **Pure-Go Terminal UI (`tetherx tui` / `top` / `dashboard`):** zero-flicker DEC 2026 synchronized output, 2×4 Braille sparklines, SGR 1006 mouse support, 3 themes (`cyber`, `amber`, `matrix`), 5 tabs, and built-in `--demo` mode.
- **Live Traffic Inspector, DNS Tap & Domain/Flow Killer:** unified live TUN + HTTP/SOCKS5 proxy flow rates, real-time SSE DNS stream (`/api/dns/stream`) with IP→domain correlation, runtime persisted Shield block/allow rules (`tetherx shield block|allow|unblock|rules`), and `POST /api/flows/kill`.
- **Multi-Path Gaming, Cloud & AI Region Radar (`tetherx radar`):** zero-auth `:443` TCP sweeps across 9 gaming regions + cloud/AI POPs, `[Phone Link | Carrier+Edge]` segment split, Pro multi-phone comparison, 1-click winner pinning, and free `--local` mode.
- **Terminal QR (`tetherx qr`) & PIE + Full RELRO Hardening:** pure-Go ISO/IEC 18004 half-block QR codes for headless/SSH/OpenWrt/Steam Deck, 16 MCP tools, and Linux `amd64` binaries hardened with `-buildmode=pie` + `BIND_NOW`.

### Carried Forward from v1.7.0 — Spatial Deck, Own-Link RF Mapper & TetherDrop

Try the **zero-install WebGL2 Spatial 3D Command Deck Simulator** live right on [**tommytbomar-dot.github.io/tetherx/#deck**](https://tommytbomar-dot.github.io/tetherx/#deck) — 6 shader modes, 5 instant own-link scenarios, interactive node inspection, shockwave pulses, and instant `1200x630` Proof Card PNG export in your browser with zero external CDNs.

USB-to-Computer tethering remains **100% free forever** with zero disconnects and encrypted DNS. Test every Pro superpower free for 24 hours via `tetherx trial`.

1. **Own-Link RF Floorplan & Path-Loss Mapper:** Maps *only* your own TetherX link telemetry — your own cellular 5G NR RSRP/SINR/band and Wi-Fi Direct 5 GHz/2.4 GHz link dBm & excess path-loss attenuation dB — to locate your best room/window sweet-spot placement. Strictly own-link telemetry only; never scans third-party networks or surrounding environments.
2. **TetherDrop P2P:** High-speed direct local file transfers across your own TetherX LAN / Wi-Fi Direct link with SHA-256 verification and zero cloud uploads.
3. **Gaming Presets:** One-tap low-jitter profiles tuned for Steam Deck, Switch, PS5, Xbox, and competitive play — pairing Smooth QoS anti-bufferbloat, thermal headroom failover, and Happy Eyeballs v2 dual-stack fast-fail.
4. **Proof Studio:** Export crisp `1200x630` PNG proof cards showing your own-link throughput, RTT, jitter, RSRP/SINR, excess path-loss, and thermal headroom locally on-device (or live in the browser simulator).
5. **Interactive Spatial 3D Command Deck Simulator:** Pure vanilla WebGL2 (with seamless Canvas2D fallback) featuring `Lit`, `Lumen GI`, `Nanite`, `Thermal`, `RF Field`, and `Blueprint` shader modes.

### Highlights Carried Forward from v1.6.0

- **Phone-Only Built-In WireGuard Server (`192.168.49.1:51820` + `/wg.conf` + QR) & 5 GHz Fast Wi-Fi Direct:** Full L3/UDP/iCloud/FaceTime/gaming tunnel for guests and travel routers with zero PC required, paired with automatic 5 GHz preferred-band Wi-Fi Direct negotiation (with automatic 2.4 GHz fallback).
- **Universal Mixed-Port Proxy (`:8282` phone / `:8080` desktop):** One port automatically detects and speaks HTTP, HTTPS `CONNECT`, and SOCKS5 — and on Android, port `:8282` also serves the Smart Guest Portal.
- **Happy Eyeballs v2 Dual-Stack Fast-Fail Dialer:** A 250ms IPv6/IPv4 connection race that instantly falls back to IPv4 whenever carrier or guest IPv6 routes stall.
- **`tetherx netcheck` Gaming, Voice, 4K & Captive-Portal Scorecard:** Live readiness diagnostics available across CLI (`tetherx netcheck`), HTTP API (`GET /api/netcheck`), MCP server (`tetherx mcp`), and the local Web UI.
- **Smart Guest Portal 2.0:** Zero-JS, zero-CDN offline inline-SVG QR deck served on `http://192.168.49.1:8282/` — Step 1 Wi-Fi QR + band badge, Step 2A WireGuard Full-Tunnel QR + `no-store` `/wg.conf` download, Step 2B zero-app `.mobileconfig` + Universal Mixed-Port address, and a live flow summary.

> **Leak-Hardened Guest DNS & Audit:** All upgrades pair with port-53 DNS capture into encrypted DoH/DoT resolvers, Privacy Shield filtering, and the `tetherx audit` (`GET /api/audit`) security & tunnel scorecard.

---

## Why Switch to TetherX?

TetherX replaces clunky tethering apps, recurring subscriptions, and bloated Electron wrappers with a compact **~13 MB native engine** across Windows, macOS, Linux, Android, and iOS — **no root required, no accounts, no cloud relay servers**.

### Head-to-Head Comparison

| Capability | **TetherX** | PdaNet+ | EasyTether | Tetrd | NetShare | PairVPN |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **Free USB Mode** | **Unlimited, zero disconnects** | Periodic disconnects | Blocks HTTPS/SSL | Limited | No USB mode | Tunnel relay |
| **Full HTTPS / SSL / Gaming (Free)** | **Yes** | Limited free | **No (Pro only)** | Yes | Proxy only | Yes |
| **Pricing Model** | **$9.99 one-time** (1 key = PC + phone) | ~$7.95 (legacy app) | $9.99 (dated UI) | Subscription / fee | Ad-supported / paid | Free w/ limits |
| **Phone-Only WireGuard L3 (`/wg.conf`)** | **Yes (Pro)** | No | No | No | No | No |
| **5 GHz Wi-Fi Direct + QR Portal** | **Yes (Pro)** | Legacy Wi-Fi Direct | No | No | Manual Wi-Fi Direct | No |
| **Universal Mixed-Port (HTTP+SOCKS5)** | **Yes (`:8282` / `:8080`)** | No | No | No | HTTP proxy only | No |
| **OpenWrt / GL.iNet `.ipk`** | **Yes (USB + WG)** | No | No | No | No | No |
| **No-USB TLS 1.3 Wireless + QR Pairing** | **Yes (Pro)** | Legacy Wi-Fi Direct | No | No | Wi-Fi Direct only | Paired VPN |
| **Multi-Phone Bonding & Auto-Failover** | **Yes (Pro)** | No | No | No | No | No |
| **Reverse Tether (PC → Phone)** | **Yes (Pro)** | No | No | Partial | No | Yes |
| **Encrypted DoH / DoT DNS (Free)** | **Yes** | No | No | No | No | No |
| **Standalone Hotspot (No PC Needed)** | **Yes (Pro)** | Yes | No | No | Yes | No |
| **Linux TUN (`tetherx0`) + Auto-Proxy** | **Yes (Win/Mac/Linux)** | Windows only | Older drivers | Partial | Manual proxy | No TUN router |
| **Privacy Shield / Smooth QoS / Data Caps** | **Yes (Pro)** | No | No | No | No | No |
| **Netcheck / Audit / Throttle Profiler** | **Yes (Pro)** | No | No | No | No | No |
| **Local AI Copilot & MCP Server** | **Yes (Pro)** | No | No | No | No | No |
| **Zero Telemetry & Offline Ed25519 Key** | **Yes** | Legacy licensing | Legacy licensing | Account / telemetry | Ads / trackers | External relay |
| **iOS Companion & Android TV Receiver** | **FREE (No double-charge)** | No | No | No | Limited | Limited |

---

### 22-Architecture Industry Synthesis

TetherX v1.8.0 synthesizes proven engineering lessons from **22 industry tethering, proxy, VPN, and mesh architecture classes** into one cohesive native stack — described neutrally by protocol/pattern with zero cloud relays or bloat:

| # | Industry Architecture Class | Core Lesson Synthesized | TetherX v1.8.0 Implementation |
| :---: | :--- | :--- | :--- |
| 1 | **USB Debugging Forwarders (ADB-class)** | Rootless, reliable TCP stream forwarding | Unlimited Free USB ADB mode (zero disconnects) |
| 2 | **USB Accessory Bridges (AOA-class)** | Driverless host bulk USB transport | Free USB AOA mode on Linux & Android |
| 3 | **Hostless Wi-Fi Direct Proxies** | Phone-only hotspot without PC software | 5 GHz Wi-Fi Direct (auto 2.4 GHz fallback) |
| 4 | **Apple Auto-Config Profiles (`.mobileconfig` / PAC)** | Zero-app iOS onboarding via Safari | `/tetherx.mobileconfig` & `/proxy-apple.pac` |
| 5 | **Userspace WireGuard Tunnels** | Rootless full L3/UDP tunneling | Phone-Only WireGuard Server (`192.168.49.1:51820`, `/wg.conf`) |
| 6 | **Kernel/Router L3 TUN Gateways** | OS-wide IP routing for consoles & LANs | `tetherx0` TUN & OpenWrt/GL.iNet `.ipk` |
| 7 | **Relay-Free Paired VPN Bridges** | Direct encrypted host-to-phone transport | SPKI-pinned TLS 1.3 Wireless Mode |
| 8 | **Universal Mixed-Port Proxies** | Single listener auto-detecting protocols | `:8282` (phone) & `:8080` (desktop) HTTP + HTTPS + SOCKS5 |
| 9 | **Dual-Stack Fast-Fail Dialers (RFC 8305)** | Fast recovery from broken IPv6 paths | Happy Eyeballs v2 (250ms IPv6/IPv4 race) |
| 10 | **Multi-Uplink Bonding Engines** | Aggregating parallel cellular/USB links | Smart Bonding (`auto` / `spread`) |
| 11 | **Health-Probed Failover Controllers** | Seamless switchover on uplink stalls | Automatic failover & gateway hold-down |
| 12 | **Reverse Tethering Bridges (PC → Phone)** | Sharing wired/VPN links back to mobile | Reverse Tether with split tunneling |
| 13 | **Zero-Config Virtual LAN / Mesh** | Direct peer addressing without brokers | Virtual LAN (`10.214.0.0/24`) |
| 14 | **Per-App Split-Tunnel Routers** | Granular per-application routing | `All` / `Exclude` / `Include` policies |
| 15 | **Crash-Safe OS Auto-Proxy Managers** | Atomic system proxy setup & rollback | WinINET, `networksetup`, GNOME & KDE manager |
| 16 | **Encrypted DNS Stub Resolvers (DoH / DoT)** | Eliminating plaintext carrier DNS | Free DoH/DoT + RFC 8767 serve-stale cache |
| 17 | **Local Port-53 Captive DNS Traps** | Stopping stray plaintext DNS leaks | Port-53 capture + Privacy Shield filtering |
| 18 | **Active Queue Management / QoS Shapers** | Keeping calls & games low-jitter | Smooth Mode anti-bufferbloat QoS |
| 19 | **Metered Data-Budget Watchdogs** | Preventing cellular overages | `tetherx data` caps, tracking & alerts |
| 20 | **Network & Captive-Portal Profilers** | Pre-flight gaming, voice & 4K checks | `tetherx netcheck` (CLI, API, MCP, Web UI) |
| 21 | **Continuous Leak & Posture Auditors** | Verifying RTT, MTU, DNS & privacy hygiene | `tetherx audit` (`GET /api/audit`) |
| 22 | **Offline Cryptographic Key & Update Verifiers** | Zero-account, zero-telemetry trust | Ed25519 `TXPRO-1` keys & signed self-updater |

---

## Free vs. TetherX Pro ($9.99 One-Time)

**1 `TXPRO-1` key unlocks both your PC and your phone for life** — no subscriptions, no accounts, no license server phone-home. iOS Companion (`dev.tetherx.ios` & `.mobileconfig`) and Android TV Client Mode receiver remain **100% free** with zero double-charging.

| Feature | TetherX Free (**$0 Forever**) | TetherX Pro (**$9.99 One-Time**) |
| :--- | :---: | :---: |
| **Unlimited USB-to-PC Forward Tether** (ADB & USB AOA, zero disconnects) | Included | Included |
| **Full HTTPS / SSL / SSH / Gaming Traffic** | Included | Included |
| **Encrypted Phone-Routed DNS** (DoH / DoT + port-53 capture) | Included | Included |
| **Local Universal Mixed-Port Proxy (`8080` HTTP/HTTPS/SOCKS5), SOCKS5 (`1080`) & Web UI (`17420`)** | Included | Included |
| **iOS Companion App & 1-Tap `.mobileconfig` Profile** | **Included Free** | **Included Free** |
| **Android TV Receiver (Client Mode)** | **Included Free** | **Included Free** |
| **SHA-256 Verified Downloads & Ed25519-Signed Updates** | Included | Included |
| **Phone-Only WireGuard Server (`192.168.49.1:51820`, `/wg.conf` + QR)** | — | **Unlocked** |
| **Own-Link RF Floorplan & Path-Loss Mapper (Sweet-Spot Placement)** | — | **Unlocked** |
| **TetherDrop P2P Local Transfers (Zero Cloud Hop)** | — | **Unlocked** |
| **Gaming Presets & Proof Studio (`1200x630` PNG Cards)** | — | **Unlocked** |
| **5 GHz Fast Wi-Fi Direct (auto 2.4 GHz fallback) & Smart Guest Portal 2.0** | — | **Unlocked** |
| **Universal Mixed-Port Phone Proxy (`:8282` HTTP + HTTPS + SOCKS5 + Portal)** | — | **Unlocked** |
| **Happy Eyeballs v2 Dual-Stack Fast-Fail Dialer (250ms race)** | — | **Unlocked** |
| **`tetherx netcheck` Gaming, Voice, 4K & Captive-Portal Scorecard** | — | **Unlocked** |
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
| **Privacy Shield, Survival Mode DNS & `tetherx audit` Scorecard** | — | **Unlocked** |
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

## Downloads (v1.8.0)

**Package Managers & 1-Line Installers:**

```sh
# macOS / Linux (Homebrew)
brew install tommytbomar-dot/tap/tetherx

# Windows (Scoop)
scoop bucket add tetherx https://github.com/tommytbomar-dot/scoop-bucket
scoop install tetherx

# Linux / macOS (SHA-256 verified script)
curl -fsSL https://tommytbomar-dot.github.io/tetherx/install.sh | sh
```

| Platform | Asset | Download |
| :--- | :--- | :--- |
| **Windows 10/11 (x64)** | Installer (recommended, per-user) | [TetherX-Setup-1.8.0-x64.exe](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/TetherX-Setup-1.8.0-x64.exe) |
| **Windows 10/11 (x64)** | Portable standalone CLI | [tetherx-windows-amd64.exe](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx-windows-amd64.exe) |
| **macOS 12+ (Universal)** | App bundle (Apple Silicon + Intel) | [TetherX-1.8.0-universal.dmg](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/TetherX-1.8.0-universal.dmg) |
| **macOS 12+ (Apple Silicon)** | Standalone `arm64` CLI | [tetherx-macos-arm64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx-macos-arm64) |
| **macOS 12+ (Intel)** | Standalone `amd64` CLI | [tetherx-macos-amd64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx-macos-amd64) |
| **Linux (Debian/Ubuntu)** | `.deb` package (desktop entry + rules) | [tetherx_1.8.0_amd64.deb](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx_1.8.0_amd64.deb) |
| **Linux (`amd64` + AOA)** | Standalone binary | [tetherx-linux-amd64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx-linux-amd64) |
| **Linux (`arm64`)** | Standalone binary | [tetherx-linux-arm64](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx-linux-arm64) |
| **Android 8.0+ / TV** | Direct companion APK | [TetherX-1.8.0-android.apk](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/TetherX-1.8.0-android.apk) |
| **OpenWrt / GL.iNet Routers** | ARM64 `.ipk` (Beryl AX / Slate AX / Flint 2) | [tetherx_1.8.0_aarch64_generic.ipk](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/tetherx_1.8.0_aarch64_generic.ipk) ([Guide](https://tommytbomar-dot.github.io/tetherx/openwrt.html)) |
| **iPhone & iPad (iOS 16+)** | AltStore / SideStore IPA (FREE) | [TetherX-1.8.0-iOS-unsigned.ipa](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/TetherX-1.8.0-iOS-unsigned.ipa) ([1-Tap Source](https://tommytbomar-dot.github.io/tetherx/altstore-source.json)) |
| **Checksums & Signatures** | Integrity + Ed25519 manifests | [SHA256SUMS.txt](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/SHA256SUMS.txt) &bull; [SHA256SUMS.txt.sig](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/SHA256SUMS.txt.sig) &bull; [latest.json](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/latest.json) &bull; [latest.json.sig](https://github.com/tommytbomar-dot/tetherx/releases/download/v1.8.0/latest.json.sig) |

### Measured Footprint & Live Performance

| Metric | Measured TetherX Value | Why It Matters |
| :--- | :---: | :--- |
| **Standalone CLI/Daemon Binary** | **~15 MB** (zero deps) | No 200+ MB Electron runtime or browser bloat |
| **Idle / Active Daemon RAM (RSS)** | **~56 MB** | Safe for laptops, Raspberry Pis, and travel routers |
| **USB Link RTT (Pixel 10 Pro XL)** | **1.6–4.9 ms** | Snappy calls, SSH, and online gaming |
| **Telemetry Sent to Any Server** | **0 bytes** | 100% offline Ed25519 license & update verification |
| **Free Pro Trial** | **24 hours (`tetherx trial`)** | Verify on your exact phone & carrier before paying |

> **iOS Zero-Laptop Instant Setup:** On iPhone or iPad joined to a TetherX host's Wi-Fi Direct network, open `http://192.168.49.1:8282/` for the Smart Guest Portal 2.0 — scan the **WireGuard QR** (`/wg.conf`) for full-device UDP/iCloud/FaceTime tunneling, or tap `/tetherx.mobileconfig` for zero-app proxy setup. See the [iOS Setup Guide](https://tommytbomar-dot.github.io/tetherx/ios.html).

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
1. Install **TetherX** on your Android phone (`TetherX-1.8.0-android.apk`) and enable **USB Debugging** in Developer Options.
2. Connect your phone via USB and run `tetherx open` (or launch **TetherX** from Applications / Start Menu).
3. Point browsers or apps at `127.0.0.1:8080` (Universal Mixed-Port — HTTP, HTTPS `CONNECT` & SOCKS5 auto-detect) or `127.0.0.1:1080` (SOCKS5) — or unlock Pro for 1-click system Auto-Proxy, full Linux `tetherx0` TUN routing, `tetherx netcheck`, and Phone-Only WireGuard.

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
