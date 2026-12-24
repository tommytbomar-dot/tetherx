# Changelog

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
