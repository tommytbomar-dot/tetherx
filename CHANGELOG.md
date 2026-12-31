# Changelog

## [1.8.0] (2026-12-31)

### Added
- **Zero-Dependency Pure-Go Terminal UI (`tetherx tui` / `top` / `dashboard`):** double-buffered cell-diffed engine with DEC 2026 synchronized output, 2x4 Unicode Braille sparklines, SGR 1006 mouse support, 3 switchable themes (`cyber`, `amber`, `matrix`), 5 interactive tabs (`Overview`, `Flows & Hosts`, `DNS & Shield`, `Region Radar`, `Tools & Drop`), panic/signal-safe alt-screen restore, `--demo` / `--once` modes, and graceful `/ws` fallback for older daemons.
- **Unified Live Traffic Inspector, DNS Live Tap & Runtime Domain/Flow Killer (`internal/flowmon`):** live mid-stream TCP byte counting on TUN (`netstack`) and full HTTP/HTTPS `CONNECT` + SOCKS5 proxy telemetry, DNS `Answers` + 4096-entry IP->domain reverse cache + SSE `/api/dns/stream` (Origin-guarded, 5s write deadline, 16-client cap), runtime persisted custom Shield block/allow rules (`shield_rules.json`), `POST /api/flows/kill`, `tetherx shield block|allow|unblock|rules`, and Web UI **Live Traffic & DNS Tap** card.
- **Multi-Path Gaming, Cloud & AI Region Ping Radar (`internal/radar`):** zero-auth `:443` TCP sweeps across 9 global gaming regions plus `cloud` and `ai` profiles, segment latency breakdown (`[Phone Link | Carrier+Edge]`), S/A/B/C/F tiers, Pro per-phone `OpenTCP` comparison, 1-click primary pinning, `--local` daemonless mode, and Web UI **Region Radar** card.
- **Unicode Half-Block Terminal QR (`tetherx qr` & TUI `Q` modal):** pure-Go ISO/IEC 18004 QR generator rendered in `▀▄█ ` half-blocks for headless Linux, SSH, OpenWrt, and Steam Deck pairing.
- **Expanded MCP Server (`13` -> `16` tools):** added `tetherx_inspector`, `tetherx_shield_rule` (Pro), and `tetherx_radar`.

### Security & Hardening
- **Linux `amd64` PIE + Full RELRO (`BIND_NOW`):** enabled `-buildmode=pie -linkmode=external -extldflags=-Wl,-z,relro,-z,now` in release CI, verified via static ELF hardening audit (`pie: enabled`, `relro: enabled`, `nx: enabled`, `fortify: enabled`, `stripped: enabled`, `0` exposed build paths).
- **Version Bump:** bumped to `1.8.0` (`versionCode` `11` on Android, `CURRENT_PROJECT_VERSION` `11` on iOS).

## [1.7.0] (2026-12-30)

### Added
- **Zero-Install Interactive WebGL2 Spatial 3D Command Deck Simulator (`docs/deck-demo.js`):** standalone zero-dependency WebGL2 3D viewport (with seamless Canvas2D fallback) featuring orbit/wheel/pinch camera controls, clickable 4-node telemetry inspector (`5G UE`, `TX CORE`, `HOST PC`, `LAN PEER`), `Pulse Shockwave` effect, 6 shader modes (`Lit`, `Lumen GI`, `Nanite`, `Thermal`, `RF Field`, `Blueprint`), 5 instant own-link scenarios (`5G SA Turbo`, `Dual-Phone Bonding`, `RF Floorplan Survey`, `TetherDrop Comet Burst`, `Steam Deck Low-Jitter`), and `1200x630` Sample Proof Card PNG export.
- **Own-Link RF Floorplan & Path-Loss Mapper:** visualizes *only* the user's own TetherX link telemetry (own 5G NR RSRP/SINR/band and own Wi-Fi Direct 5 GHz/2.4 GHz link dBm & excess path-loss attenuation dB, RTT/jitter, and thermal headroom) to guide optimal room/window placement — strictly own-link telemetry only, never scanning third-party networks or surrounding environments.
- **TetherDrop P2P Local Transfers:** direct LAN / Wi-Fi Direct peer-to-peer file delivery across user-owned TetherX devices with zero cloud relay and zero telemetry.
- **Gaming Presets:** low-jitter profiles for handhelds (Steam Deck / Switch) and consoles combining Smooth Mode anti-bufferbloat QoS, thermal headroom failover, and Happy Eyeballs v2 dual-stack fast-fail.
- **Proof Studio:** local on-device `1200x630` PNG proof card generator summarizing own-link throughput, RTT, jitter, RSRP/SINR, excess path-loss, and thermal headroom.

### Changed
- Bumped application version to `1.7.0` (`versionCode` `10` on Android, `CURRENT_PROJECT_VERSION` `10` on iOS, updated AltStore source, installers, packaging scripts, and docs).
- Updated privacy policy, terms, OpenWrt, iOS, and upgrade documentation for v1.7.0 features and strict own-link RF telemetry disclosures.

## 1.6.0 (2026-12-28)

### Added
- **Phone-Only Built-In WireGuard Server (`192.168.49.1:51820`, `/wg.conf`) & 5 GHz Fast Wi-Fi Direct:** full L3/UDP/iCloud/FaceTime/gaming tunnel for guest devices without any PC, served over automatic 5 GHz Wi-Fi Direct preferred-band negotiation (with automatic 2.4 GHz fallback).
- **Universal Mixed-Port Proxy (`:8282` phone / `:8080` desktop):** single listener with automatic HTTP, HTTPS `CONNECT`, and SOCKS5 protocol detection — on Android, port `:8282` also serves the Smart Guest Portal.
- **Happy Eyeballs v2 Dual-Stack Fast-Fail Dialer:** 250ms IPv6/IPv4 connection race that fails over rapidly from degraded or unreachable IPv6 paths to IPv4.
- **Network Readiness Scorecard (`tetherx netcheck` / `GET /api/netcheck`):** gaming, voice, 4K streaming, and captive-portal readiness scorecard exposed across CLI, HTTP API, MCP server, and Web UI.
- **Smart Guest Portal 2.0:** zero-JS, zero-CDN offline inline-SVG QR deck served on `:8282` with Step 1 (Wi-Fi QR + active band badge), Step 2A (WireGuard full-tunnel QR + `no-store` `/wg.conf` download), Step 2B (zero-app `.mobileconfig` + Universal Mixed-Port address), and a live flow summary.
- **Free 24-Hour One-Time Local Pro Trial (Go + Android + Web UI):** try every Pro superpower locally for 24 hours (`tetherx trial`, `POST /api/license/trial`, or 1 tap in the Android Pro dialog) with SHA-256 integrity + clock-rollback protection. Paid `TXPRO-1` keys always take precedence.
- **Ed25519-Signed Releases & Verified Self-Updater:** `v1.6.0` ships detached `latest.json.sig` and `SHA256SUMS.txt.sig` signatures, `tetherx-keygen --sign-file/--verify-file`, and `tetherx update --apply` (fails closed on any missing/bad Ed25519 signature or SHA-256 mismatch).
- **Bundled ADB on Windows & macOS:** `adb.FindBinary()` auto-discovers bundled `adb` beside the executable (`platform-tools/` fallback); the Windows Inno Setup installer and macOS Universal `.dmg` now bundle Google Platform Tools so free USB mode works out of the box.
- **OpenWrt & GL.iNet Travel Router Builds:** added static `arm64`, `armv7`, and `mipsle` builds plus an installable `tetherx_1.6.0_aarch64_generic.ipk` with `procd` boot service and setup guide (`docs/openwrt.html`) for whole-home Wi-Fi & console online gaming (PS5/Xbox/Switch), supporting USB `tetherx0` TUN and Phone WireGuard (`/wg.conf`).
- **Leak-Hardened Guest DNS & Tunnel Self-Test (`tetherx audit` / `GET /api/audit`):** port-53 DNS capture into encrypted DoH/DoT + Privacy Shield, paired with an instant scorecard verifying active uplink, RTT, MTU, DNS encryption, User-Agent masking, and routing/license status.
- **1-Tap AltStore / SideStore Source (`docs/altstore-source.json`), Arch AUR `PKGBUILD`, Live Homebrew Tap (`tommytbomar-dot/homebrew-tap`), & Scoop Bucket (`tommytbomar-dot/scoop-bucket`).**
- **1-Click Desktop Activation (`?activate=TXPRO-1...`):** strips the key from browser history via `history.replaceState` after prefilling the activation dialog.

## 1.5.1 (2026-12-25)

### Fixed
- **Mutual `HELLO`/`HELLO_ACK` Handshake Race (Go & Android):** fixed a race condition where a peer `HELLO` arriving right after `HELLO_ACK` was dropped on desktop and failed to mark the Android session connected, causing the phone UI to stay on `"No link"` and desktop `peer_stats` telemetry to remain empty while USB traffic flowed. Both sides now complete the handshake deterministically, restoring live throughput, latency, battery, and 5G/LTE signal telemetry.
- **Quieted Expected TLS Rejection Logs (Android):** downgraded expected `SSLHandshakeException` rejections during local hotspot neighbor probes from full stack-trace `Log.w` entries to concise single-line `Log.d` logs.

### Added
- **Verified External License Auto-Import (Android):** `ProLicenseManager` now checks app-specific external storage (`getExternalFilesDir(null)/license.key`) as a fail-closed fallback, cryptographically verifying the Ed25519 signature before atomically importing valid `TXPRO-1` keys into private app storage. Added optional `order_id` claim parsing.
- **Repository & CI Hardening:** added `.github/ISSUE_TEMPLATE/config.yml`, published `CODE_OF_CONDUCT.md` (fixing the dead README link), removed duplicate tag-triggered iOS CI runs, made `build-android` a required release gate in `release.yml`, enabled GitHub Private Vulnerability Reporting, and scrubbed stale pre-paywall Actions artifacts and failed runs from the public portal.

## 1.5.0 (2026-12-24)

### Added
- **Commercial Freeware + Pro EULA (`LICENSE` & Terms):** establishes unlimited, unthrottled USB-to-PC Forward Tethering free forever alongside a single one-time **$9.99** offline `TXPRO-1` key unlocking both PC and phone across 13+ Pro superpowers. iOS Companion (`dev.tetherx.ios` & `.mobileconfig`) and Android TV Receiver remain **100% free** with zero double-charging.
- **Public Product & Releases Front Page:** refreshed `README.md` and `docs/index.html` with a head-to-head competitor comparison table (`TetherX` vs `PdaNet+`, `EasyTether`, `Tetrd`, `NetShare`, `PairVPN`), full Free vs Pro capability matrix, 1-click `v1.5.0` download table, and offline Cash App `$tommybomar` QR checkout.
- **Hardened Release Distribution:** official verified binaries and installers are now published directly to the public releases portal with updated SHA-256 checksums and package-manager manifests.

### Changed
- **iOS Companion `v1.5.0` (build `7`):** bumped `MARKETING_VERSION` to `1.5.0` and `CURRENT_PROJECT_VERSION` to `7`, and refined the TCP reachability failure hint in `TunnelManager.swift` to remind users to enable Wi-Fi Direct Hotspot on the host device.
- **Packaging & Manifests (`v1.5.0`):** bumped Windows Inno Setup (`tetherx.iss`), Linux `.deb` (`build_deb.sh`), macOS universal `.dmg` (`build_dmg.sh`), Homebrew (`tetherx.rb`), Scoop (`tetherx.json`), and Winget (`TetherX.TetherX.yaml`) to `1.5.0` with `Proprietary` license metadata.
- **Privacy Policy & Support Portal:** updated `docs/privacy.html`, `docs/terms.html`, `docs/ios.html`, `docs/upgrade.html`, `docs/install.sh`, and `docs/sitemap.xml` to `v1.5.0` with consistent commercial EULA terms and zero internal development clutter.

### Removed
- Scrubbed internal planning documents, architecture drafts, diagrams, personal device helper scripts, F-Droid recipe (closed-source binaries are not F-Droid eligible), and open-source contributor guide from the release tree.

## 1.4.0 (2026-12-23)

### Added
- **Unified multi-platform release CI:** builds Linux (`amd64` with AOA, `arm64`, `.deb`), Windows (`amd64` `.exe` + Inno Setup installer), macOS (universal `.dmg` + standalone `arm64`/`amd64` binaries), Android (direct APK + Play AAB on SDK 36), and iOS (`TetherX-1.4.0-iOS-unsigned.ipa`), plus `SHA256SUMS.txt` and `latest.json`.
- **iOS App Store readiness & UX:** flattened 1024x1024 `AppIcon`, `PrivacyInfo.xcprivacy` manifests, `ITSAppUsesNonExemptEncryption=false`, iPad orientations, dynamic version display, keyboard `Done` toolbar, and TCP reachability checker (`NWConnection`).
- **Package manager manifests:** Homebrew formula, Scoop manifest, and Winget singleton manifest.
- **Offline Cash App `$tommybomar` checkout:** QR-based upgrade flow with offline Ed25519 `TXPRO-1` license activation.
- **CLI updates:** added `tetherx mcp` and `tetherx update`.

### Security & Fixed
- **Fixed iOS packet-tunnel traffic blackhole:** replaced default IPv4 capture route with an HTTP/HTTPS proxy tunnel with RFC1918/loopback/link-local exclusions and strict IPv4 literal validation.
- **Fixed iOS Swift 6 concurrency & init race:** hardened `TunnelManager.swift` observer isolation, awaited `loadTask` before `toggleConnection()`, and added strict `isValidHost` validation.
- **Hardened Linux PolicyKit rules:** restricted DNS/NetworkManager grants strictly to the `tetherx` system service user with an explicit action allowlist.

## 1.3.0

### Added
- **Keep awake while tethering** (`[power] keep_awake`), **gateway hold-down** (`hold_down_seconds`), **smart bonding** (`auto` / `spread` / `off`), **RFC 8767 DNS serve-stale caching**, `tetherx doctor`, and `tetherx status`.
