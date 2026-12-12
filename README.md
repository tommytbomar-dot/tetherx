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

The CLI finds the daemon by trying, in order: `--socket`/`--api` (or `TETHERX_SOCKET`/`TETHERX_API`), your user socket `/run/user/$UID/tetherx.sock`, the system socket `/run/tetherx/tetherx.sock`, then the Web API at `webui_addr` from `/etc/tetherx/config.toml` (default `127.0.0.1:17420`). The system socket is `tetherx:tetherx` mode `0660`; to use it directly (needed for `tetherx forward`) run `sudo usermod -aG tetherx "$USER"` and log in again. Membership gives full control of the daemon. `[control] socket_group = "NAME"` hands the socket to another group instead (the daemon must be a member).

---

## Wireless Mode (No USB — TetherX Pro)

1. Activate your Pro key: `tetherx activate "TXPRO-1..."` (or use the Web UI).
2. Enable **Wireless Mode (No USB)** in the TetherX Android app and connect your computer's Wi-Fi to your phone or shared LAN.
3. Enter the **6-digit Pairing Code** shown on your phone in the Web Dashboard or CLI:
   ```bash
   tetherx pair 482910
   ```

---

## Wi-Fi Direct Hotspot + Phone Proxy (No Computer Software)

Share the phone's cellular data with **any** device (tablet, laptop, TV, console) without installing TetherX on it and without Android's Mobile Hotspot toggle.

1. In the TetherX Android app, turn on **Wi-Fi Direct Hotspot (Phone Only)**. The phone broadcasts a persistent `DIRECT-TX-...` WPA2 network on `192.168.49.1`.
2. Join that network from the other device using the Wi-Fi name and password the app shows.
3. Set that device's Wi-Fi proxy to one of:
   - HTTP/HTTPS proxy `192.168.49.1:8282`
   - Auto-proxy (PAC) `http://192.168.49.1:8282/proxy.pac`
   - SOCKS5 `192.168.49.1:1081`

The network runs on 2.4 GHz so older TVs and consoles can see it. For step-by-step setup on a given device (iPhone/iPad, Android, Windows, Mac, Linux, PlayStation, Switch, Fire TV/Android TV via ADB), open `http://192.168.49.1:8282` on that device. Roku, Xbox and most Samsung/LG smart TVs have no proxy setting and can't use this mode.

The proxy opens every outbound connection on the phone's cellular `Network` and resolves DNS there too. It only accepts clients from the Wi-Fi Direct subnet (`192.168.49.0/24`) and loopback, so other people on a shared Wi-Fi network or on the carrier network can't use it as an open proxy. Traffic that doesn't go through the proxy (e.g. apps that ignore system proxy settings) will not be shared.

---

### Add a device, UDP, and the laptop gateway

- **Add a device (phone app):** while the Wi-Fi Direct hotspot is on, pick TV, console, laptop, phone, travel router or other to see steps filled in with the live Wi-Fi name, password and proxy address.
- **SOCKS5 UDP:** the phone's SOCKS5 server (`192.168.49.1:1081`) supports UDP ASSOCIATE as well as CONNECT, so a travel router running `hev-socks5-tunnel` can carry games, voice chat and QUIC for Roku, Xbox and smart TVs.
- **`tetherx gateway on|off|status`:** shares this computer's TetherX link over its own Wi-Fi hotspot (NetworkManager shared mode, 2.4 GHz). `on` creates the hotspot if needed (`--password`), enables forwarding, adds the UFW route rule and starts it, skipping anything already in place and never restarting a running hotspot. `off` stops only the hotspot. Neither touches the TetherX daemon. Use `--dry-run` to see the commands.

## Troubleshooting (Linux)

Run `tetherx doctor` first (`--json` for scripts): it checks for the problems below and prints the fix for each. Every config key with its default is in [`packaging/linux/config.example.toml`](packaging/linux/config.example.toml).

- **Laptop suspends on battery and the tether drops.** `[power] keep_awake = true` (default) blocks idle sleep while a phone is connected, until the battery reaches `battery_floor_pct` (default 15%). The system service needs the PolicyKit rule `/etc/polkit-1/rules.d/49-tetherx.rules` (installed by `sudo tetherx setup-linux` or `sudo sh scripts/enable-boot.sh`). GNOME's own idle suspend on battery can still win; turn it off with `gsettings set org.gnome.settings-daemon.plugins.power sleep-inactive-battery-type 'nothing'`.
- **Closing the lid suspends.** By design keep-awake never blocks the lid. To keep running with the lid shut: `sudo mkdir -p /etc/systemd/logind.conf.d && printf '[Login]\nHandleLidSwitch=ignore\nHandleLidSwitchExternalPower=ignore\n' | sudo tee /etc/systemd/logind.conf.d/tetherx-lid.conf` (applies at next boot).
- **Tetrd is installed.** Tetrd's daemon and its adb server fight TetherX for the phone. Quit it and stop its autostart: `/opt/Tetrd/tetrd --quit; rm ~/.config/autostart/tetrd.desktop` (or `sudo apt remove tetrd`).
- **UFW is on and nothing loads.** Allow traffic arriving on the TUN: `sudo ufw allow in on tetherx0`. If you share the link over a hotspot, also `sudo ufw route allow in on <wifi-iface> out on tetherx0`.
- **The laptop hotspot doesn't come back after suspend.** NetworkManager won't restart a hotspot whose `connection.autoconnect` is `no`: `nmcli connection modify <hotspot> connection.autoconnect yes` (or `sudo sh scripts/enable-boot.sh --hotspot-autoconnect`).
- **Galaxy (or another Android phone) won't rejoin the laptop hotspot on its own.** The hotspot's internet comes from the phone, so Android marks it "no internet" and Samsung's auto-reconnect / *Switch to mobile data* skips it. On the phone, open the network in Wi-Fi settings and turn on **Auto reconnect**, and when Android asks "This network has no internet access. Stay connected?" tick *Don't ask again* and tap **Yes**.
- **CLI says it can't reach the daemon.** Add yourself to the socket group: `sudo usermod -aG tetherx "$USER"` (or `sudo sh scripts/enable-boot.sh --socket-group`), then log out and back in.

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

# Release build (daemon with version/build-time ldflags + Android APK into dist/):
sh scripts/build-release.sh            # --no-apk for the daemon only; TAGS=aoa for USB AOA

# Release builds by hand: stamp version + build time (the git revision/dirty flag are automatic).
# The version itself lives in internal/version/version.go; `tetherx version` shows all of it.
go build -trimpath -ldflags="-s -w -X github.com/tetherx/tetherx/internal/version.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -tags aoa -o tetherx ./cmd/tetherx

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
| `tetherx status [--json]` | Show primary, each phone (link/RTT/rate/health), bonding, routing, and health warnings |
| `tetherx devices [--json]` | List observed ADB / AOA devices |
| `tetherx logs [--limit N] [--follow]` | Show recent daemon events and DNS query logs |
| `tetherx bond [auto\|spread\|off\|on\|status]` | [Pro] Bond all connected phones (`auto` spills over when the primary is saturated) |
| `tetherx doctor [--recover] [--json]` | Check the environment (Tetrd, UFW, suspend, battery, hotspot, MTU) & recover stale routing or proxy snapshots |
| `tetherx version [--json]` | Print version, git revision, dirty flag, and build time |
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
