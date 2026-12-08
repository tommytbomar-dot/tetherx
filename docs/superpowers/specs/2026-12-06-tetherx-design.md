# TetherX — Clean-Room Open-Source USB Tethering & Reverse Tethering Design Specification

**Date:** 2026-12-06  
**Repository:** `<repo-root>`  
**Status:** Approved  
**License:** MIT  

---

## 1. Intent & Why

**TetherX** is a 100% clean-room, open-source, zero-paywall universal USB tethering and reverse-tethering system for Linux and Android. It replaces proprietary tools such as Tetrd, PdaNet+, and EasyTether—and modernizes abandoned open-source tools like Gnirehtet—without requiring root on Android, without carrier hotspot flags, without Electron bloat, and without `setuid root` desktop binaries.

### Why Build TetherX?
1. **Eliminate Paywalls & Telemetry:** Proprietary USB tethering apps impose 3-day trials, NTP/billing checks, device caps, or HTTPS blocks. TetherX is completely free, offline-first, and supports unlimited concurrent Android devices.
2. **Fix Desktop Bloat & Over-Privileged Binaries:** Our REA inspection of Tetrd v1.3.2 revealed a ~422 MB installed footprint (210 MB Electron binary + 3,452 files in `app.asar`), an `unconfined` AppArmor `userns` profile workaround, and a `setuid root` core binary. TetherX ships a single ~15–25 MB native Go binary (`tetherx`) using scoped `CAP_NET_ADMIN` + `plugdev` udev rules (and works with zero privileges for Reverse Tether and local SOCKS5/HTTP Forward Tether).
3. **Solve MTP Conflicts & Single-Transport Fragility:** Raw USB Accessory (AOA) mode disables MTP file transfers and can drop on USB re-enumeration. TetherX implements a **dual-transport engine** supporting **ADB** (zero MTP conflict, works over USB-C and Wireless ADB) and **USB AOA** (no USB Debugging required, lowest jitter/highest throughput), with automatic health checks and reconnection.
4. **Add Modern Capabilities Missing in Tetrd:** Per-app split tunneling on Android, built-in DoH/DoT + latency-ranked DNS pools + optional domain blocklists, concurrent bidirectional mode, zero-privilege SOCKS5/HTTP proxy mode, real ICMP ping, crash-safe host route/DNS recovery, headless `systemd` operation, and a live local Web UI + CLI observability suite.

---

## 2. REA Research Context (Baseline Summary)

Static inspection via REA against the installed Tetrd v1.3.2 package (`/opt/Tetrd`, `tetrd.linux_amd64.deb`) and the connected Android device (`com.robskie.tether` v1.3.2) established the following baseline architecture and pain points:

- **Desktop Stack:** Electron UI (`app.asar`, 3,452 files) spawning a `setuid root` Go 1.26.3 core daemon (`/opt/Tetrd/bin/tetrd`) plus `helper` and `setup` binaries.
- **Networking & DNS:** Uses `gvisor.dev/gvisor` userspace TCP/IP netstack, `github.com/miekg/dns` (UDP/DoT/DoH with auto-ranking client pools), and a Linux TUN adapter with `NetworkManager` / `systemd-resolved` / `resolvconf` integration.
- **USB & OS Hooks:** Uses `libusb-1.0` async bulk transfers for USB AOA, plus D-Bus/gsettings hooks to suppress desktop MTP automounting.
- **Android Companion:** Uses `android.net.VpnService` (no root), `USB_ACCESSORY_ATTACHED`, `FOREGROUND_SERVICE_CONNECTED_DEVICE`, and `ACCESS_LOCAL_NETWORK` (Android 17).
- **Clean-Room Boundary:** These observations serve solely as architectural motivation and feature-parity baseline. **TetherX is 100% clean-room** with its own binary wire protocol (`TX` v1), its own Go and Kotlin source code, and zero copied code or wire interoperability with proprietary Tetrd binaries.

---

## 3. Goals, Non-Goals, and Anti-Goals

### Goals
1. **Zero Paywall / Zero Cloud Dependency:** No licensing, auth, billing, NTP checks, telemetry, or device limits.
2. **Bidirectional No-Root USB Networking:**
   - **Forward Tethering (Phone -> PC):**
     - *System-Wide Mode:* Linux TUN interface (`tetherx0`) managed via netlink + `NetworkManager` / `systemd-resolved` / `resolvconf` / `/etc/resolv.conf` with crash-safe original state restoration.
     - *Zero-Privilege Proxy Mode:* Local **SOCKS5** (`127.0.0.1:1080`) and **HTTP CONNECT** (`127.0.0.1:8080`) proxies requiring zero Linux privileges.
   - **Reverse Tethering (PC -> Phone):** Android `VpnService` captures L3 IPv4/IPv6 packets -> USB -> PC gVisor netstack terminates connections and dials out via standard host sockets. Works completely unprivileged on Linux and inherits any host VPN/corporate route automatically.
   - **Local Virtual LAN (`10.214.0.0/24` + ULA `fd7e:7e40::/64`):** Direct bidirectional reachability between PC (`10.214.0.1` / `fd7e:7e40::1`) and each connected Android device (`10.214.0.10+` / `fd7e:7e40::10+`), with deterministic IP leases persisted per device ID so SSH/dev-server/ADB-over-IP addresses stay stable across reconnects. When running unprivileged without `tetherx0` TUN, PC -> Phone LAN traffic is still reachable via the built-in SOCKS5/HTTP proxy and `tetherx forward <device> <localPort>:<remotePort>` local port forwards.
   - **Multi-Device Forward Tether Uplink Policy:** When multiple Forward-capable phones are connected simultaneously, outbound PC traffic via `tetherx0` TUN and the default `:1080`/`:8080` proxies routes through **one active primary phone with automatic failover** to the next ready Forward-capable device on disconnect/dead-link timeout, with optional per-device local proxy port bindings (`device_proxy_port`) for explicit multi-phone routing.
   - **Concurrent Mode:** A single multiplexed USB session supports Forward Tether, Reverse Tether (e.g., for split-tunneled apps or LAN access), and Local LAN concurrently, or switches modes dynamically via `CONTROL` frames without dropping USB.
3. **Dual Transport with Auto-Failover & MTP Coexistence:**
   - **ADB Transport (Pure Go, Default when ADB Authorized):** Connects directly to the local ADB server (`127.0.0.1:5037`) using the ADB wire protocol (`host:track-devices`, `host:transport:<serial>`, `localabstract:tetherx`)—avoiding subprocess spawning overhead, keeping MTP intact, and supporting both USB-C and Wireless ADB.
   - **USB AOA Transport (`libusb-1.0`, build-tagged `aoa`):** Implements Android Open Accessory v1/v2 control transfers (`51`, `52`, `53`) and async 64 KiB bulk IN/OUT transfers—requiring zero USB Debugging on the phone and yielding lowest latency/highest throughput.
   - **MTP-Safe `auto` Policy & Reconnect:** Per-device transport preference (`auto`, `adb`, `aoa`) with `aoa_auto_switch = false` by default. Under `auto`, TetherX prefers ADB and **never** sends `AOA START` automatically unless `aoa_auto_switch = true` is explicitly opted in (per device or globally), protecting MTP file transfer by default. Both transports run 2-second `PING`/`PONG` keepalives, 6-second dead-link detection, and exponential-backoff auto-reconnect.
4. **Modern Networking Stack:**
   - Dual-stack **IPv4 + IPv6** (with configurable modes: `auto`, `v4-only`, `off`; IPv4-over-IPv6-only cellular carriers rely on Android's native 464XLAT/CLAT via `ForwardProxyEngine` bound sockets rather than custom RFC 6146 NAT64 translation in gVisor).
   - Embedded DNS forwarder (`miekg/dns`): UDP/TCP, **DoH** (DNS-over-HTTPS), **DoT** (DNS-over-TLS), latency-ranked resolver pools (Cloudflare, Quad9, Google, AdGuard, custom upstreams), TTL-aware LRU cache, and optional domain blocklists (hosts/AdGuard format).
   - Real **ICMP echo (`ping`)**: Linux unprivileged `SOCK_DGRAM` `IPPROTO_ICMP` on the host side for Reverse Tether, and Android `ICMP_ECHO`/`ICMP_REPLY` (via `InetAddress.isReachable` / unprivileged ICMP socket when permitted by kernel `ping_group_range`, falling back gracefully with ICMP unreachable/echo emulation) for Forward Tether.
   - Tunable MTU (default `1500`; configurable `1280`–`4096`) and coalesced batch framing over USB.
5. **Android 14–17 Ready Companion (`dev.tetherx.app`):**
   - Native Kotlin + Jetpack Compose app (`minSdk 26`, `targetSdk 35+`, verified on Android 17 / SDK 37).
   - **Per-app split tunneling** (`addDisallowedApplication` / `addAllowedApplication`) persisted per profile.
   - `FOREGROUND_SERVICE_CONNECTED_DEVICE` notification displaying active mode, transport (`ADB` / `AOA`), live Rx/Tx throughput, and a one-tap Disconnect action.
   - Guided battery-optimization exemption prompt + `WAKE_LOCK` while a tunnel session is active to prevent Doze/phantom-process kills.
6. **Lean Desktop UX & Least-Privilege Security:**
   - Single multicall Go binary `tetherx` (~15–25 MB): `tetherx daemon`, `tetherx up`, `tetherx down`, `tetherx status`, `tetherx devices`, `tetherx logs`, `tetherx doctor [--recover]`.
   - Embedded localhost Web UI (`http://127.0.0.1:17420`) with WebSocket live telemetry (Rx/Tx Mbps, USB RTT, active TCP/UDP flow table, DNS query/block log, per-device transport/DNS/MTU controls).
   - **Mode Authority, Consent & Unattended Startup:** Desktop (`config.toml` / CLI / Web UI) acts as the session orchestrator for mode/MTU/DNS preferences, while each side enforces local OS capability limits. If desktop requests Reverse/LAN mode before Android `VpnService.prepare()` consent is granted, Android enters `pending_vpn_consent` (notifying via `HELLO_ACK`/`CONTROL`) and posts a tap-to-approve notification rather than silently failing; if Android requests Forward mode while the Linux daemon lacks `CAP_NET_ADMIN`, the daemon falls back to local SOCKS5/HTTP proxy mode and reports TUN unavailable. When `tetherx up` targets an authorized ADB device whose `localabstract:tetherx` listener is not yet running, the ADB transport uses `shell:am start -n dev.tetherx.app/.MainActivity` to wake the app before connecting.
   - **Privileged Systemd vs. Unprivileged User Mode:** Running `tetherx daemon` manually as a desktop user requires zero root/capabilities for Reverse Tether, SOCKS5/HTTP Forward Tether, and proxied Virtual LAN (using `~/.config/tetherx/config.toml` and `/run/user/$UID/tetherx.sock`). For headless/system-wide `tetherx0` TUN + DNS management, `tetherx setup-linux` installs a **`systemd` system service** (`tetherx.service` running as dedicated user `tetherx` in group `plugdev` with `AmbientCapabilities=CAP_NET_ADMIN`, `/etc/tetherx/config.toml`, `/run/tetherx/tetherx.sock`, `/var/lib/tetherx/leases.json`) plus `udev` rules and a PolicyKit rule authorizing `org.freedesktop.resolve1.*` and `org.freedesktop.NetworkManager.*` without `setuid root`. (Note: `systemd --user` cannot hold `CAP_NET_ADMIN` or modify `/etc/resolv.conf` safely without a privileged system service.)

### Non-Goals (v1)
- Windows and macOS binaries (keep Linux net/TUN adapters behind clean Go interfaces so future Windows/macOS ports drop in cleanly, without building them in v1).
- iOS companion app.
- Root-only Android RNDIS / `iptables` modes.
- Protocol compatibility with proprietary Tetrd apps or servers.

### Anti-Goals
- Bundling Electron, Chromium, or heavy GUI runtimes.
- `setuid root` binaries or `unconfined` AppArmor workarounds.
- Leaving broken default routes, DNS overrides, or `/etc/resolv.conf` mutations behind if the daemon crashes or receives `SIGKILL`.
- Silently disabling MTP file transfer without explicit user choice of AOA transport.
- Any network license/auth/cloud dependency.

---

## 4. Constraints & Host Environment

- **Host OS:** Ubuntu 26.04.1 LTS (Linux kernel `7.0.0-44-generic`, `x86_64`).
- **Installed Runtime Services:** `NetworkManager` (`nmcli 1.54.3`), `systemd 259` (`systemd-resolved`), `adb 1.0.41` (`/usr/bin/adb`), `/dev/net/tun` present (`crw-rw-rw-`), user belongs to `sudo` and `plugdev`.
- **Installed Compilers/Tools:** `gcc 15.2.0`, `openjdk 21.0.13.1`, `node 24.22.1`, `pkg-config 2.5.1`.
- **Test Device:** Google Pixel 10 Pro XL (`ANDROID_SERIAL_EXAMPLE`), Android 17 (SDK 37), `arm64-v8a`, already connected and authorized over ADB.
- **Tooling Prerequisites to Install During Implementation Setup:**
  - Go toolchain (`1.24+`)
  - `libusb-1.0-dev` (for the `aoa` cgo build tag; pure Go `adb` transport compiles without cgo)
  - Android SDK command-line tools (`platforms`, `build-tools`) + Gradle wrapper (`8.x`)

---

## 5. Approaches Considered

| Approach | Summary | Trade-offs | Decision |
| :--- | :--- | :--- | :--- |
| **1. Go + gVisor Netstack + Dual Transport (ADB + USB AOA) + Native Kotlin Android** | Single Go daemon (`gvisor.dev/gvisor`, `miekg/dns`, pure-Go ADB client, `libusb-1.0` AOA behind build tag, embedded Web UI + CLI) + native Kotlin Jetpack Compose Android app. | Fastest path to rock-solid TCP/UDP/ICMP/IPv6/DoH parity; ~15–25 MB footprint; dual transport eliminates MTP conflicts while keeping AOA max throughput. Requires installing Go, `libusb-1.0-dev`, and Android SDK CLI tools. | **Selected by User** |
| **2. Pure Rust Core (`smoltcp` + `rusb` + `tokio`) Shared Across Desktop & Android NDK** | Zero-GC Rust daemon + `cargo-ndk` compiled into Android `.so` with thin Kotlin shell. | Smallest memory footprint (~10 MB) and shared framing code, but `smoltcp` requires extensive manual NAT/TCP-proxy/DNS/IPv6 plumbing and NDK cross-compilation slows iteration. | Rejected |
| **3. ADB-Only Pure Go Core + Kotlin Android** | Same Go + gVisor + Kotlin stack without `libusb`/AOA. | Simplest build (zero cgo/udev), zero MTP conflicts, ~100–300 Mbps. However, requires USB Debugging enabled on every phone and has ~1–3 ms ADB multiplexing jitter. | Rejected (subsumed cleanly by Approach 1's dual transport) |

---

## 6. Architecture & Clean-Room Specification

### 6.1 Desktop Architecture (`tetherx` Multicall Binary)

```text
+-------------------------------------------------------------------------+
|                        Desktop: tetherx (Go)                            |
|                                                                         |
|  CLI / systemd / Tray ---> [ control: Unix Sock + HTTP/WS :17420 ]      |
|                                      |                                  |
|  Linux Apps ---> [ tetherx0 TUN ]----+----> [ gVisor netstack (tcpip) ] |
|  Proxy Apps ---> [ SOCKS5 / HTTP ]---+           |      |               |
|                                                  |      v               |
|                                            [ miekg/dns (DoH/DoT/Cache) ]|
|                                                  |                      |
|                         +------------------------+                      |
|                         v                                               |
|               [ Session Multiplexer (TX v1) ]                           |
|                 |                         |                             |
|       [ ADB Transport ]         [ AOA Transport (libusb) ]              |
|       (127.0.0.1:5037)          (USB Bulk IN/OUT 64 KiB)                |
+-----------------|-------------------------|-----------------------------+
                  |        USB Cable        |
+-----------------|-------------------------|-----------------------------+
|                 v                         v                             |
|       [ AdbSocketServer ]       [ UsbAccessoryManager ]                 |
|       (localabstract:tetherx)   (UsbManager.openAccessory)              |
|                 |                         |                             |
|                 +------------+------------+                             |
|                              v                                          |
|               [ SessionEngine (TX v1 Framing) ]                         |
|                 |                         |                             |
|     (Reverse Tether / LAN)         (Forward Tether)                     |
|     [ TetherXService (VpnService)] [ ForwardProxyEngine ]               |
|     (Split Tunnel + TUN fd)        (ConnectivityManager.bindSocket)     |
|                 |                         |                             |
|                 v                         v                             |
|          Android Apps            Cell / Wi-Fi Physical Network          |
|                                                                         |
|                     Android: dev.tetherx.app (Kotlin)                   |
+-------------------------------------------------------------------------+
```

#### Go Package Responsibilities
- `cmd/tetherx`: Multicall entrypoint (`daemon`, `up`, `down`, `status`, `devices`, `logs`, `doctor`, `setup-linux`).
- `internal/proto`: Binary framing codec, frame validation, stream ID allocation, credit window accounting, and batching helpers.
- `internal/transport`:
  - `Transport` interface (`Open`, `Accept`, `ReadFrame`, `WriteFrame`, `Close`, `Kind`, `Stats`).
  - `internal/transport/adb`: Pure Go ADB smart-socket client speaking directly to `127.0.0.1:5037` (`host:track-devices`, `host:transport:<serial>`, `localabstract:tetherx`) with device hotplug events. Starts `adb start-server` only if port `5037` is unreachable.
  - `internal/transport/aoa`: Build-tagged (`//go:build aoa`) `libusb-1.0` wrapper implementing device hotplug/polling, AOA protocol probing (`GET_PROTOCOL` 51, `SEND_STRING` 52 for Manufacturer=`TetherX`, Model=`TetherX Bridge`, Description=`Open USB Tethering`, Version=`1.0`, URI, Serial, `START` 53), interface claiming, and pipelined async 64 KiB bulk IN/OUT transfers. Compiles with a clean stub when built without `-tags aoa`.
- `internal/netstack`: `gvisor.dev/gvisor` `stack.Stack` instance configured with IPv4 + IPv6 protocols, TCP forwarder (with backpressure tied to `TX` stream credits), UDP forwarder, ICMP echo handler, and virtual subnet (`10.214.0.0/24` + `fd7e:7e40::/64`) router.
- `internal/dns`: `miekg/dns` server bound inside the netstack (`10.214.0.1:53` / `[fd7e:7e40::1]:53`) and optionally localhost (`127.0.0.1:5353`), supporting plain UDP/TCP, **DoH** (`application/dns-message`), **DoT** (TLS 1.3), latency-ranked upstream pools (Cloudflare, Quad9, Google, AdGuard, custom), TTL LRU cache, and domain blocklist matcher.
- `internal/tun` & `internal/netmgr`: Linux `/dev/net/tun` creator (`IFF_TUN | IFF_NO_PI`), netlink address/route configuration, and DNS/default-gateway manager supporting `systemd-resolved` (via `resolvectl` / D-Bus), `NetworkManager` (`nmcli`), `resolvconf`, and direct `/etc/resolv.conf` backup.
- `internal/proxy`: Local unprivileged SOCKS5 (RFC 1928, TCP + UDP ASSOCIATE) and HTTP/1.1 `CONNECT` server routing client requests directly through the active device session's `TCP_OPEN` / `UDP_DATAGRAM` streams.
- `internal/control`: Local control plane exposing a Unix domain socket (`/run/user/$UID/tetherx.sock` or `/run/tetherx/tetherx.sock`) for CLI commands and an embedded HTTP + WebSocket server on `127.0.0.1:17420` serving the static single-page Web UI (`go:embed`).
- `internal/config`: TOML config loader/writer at `~/.config/tetherx/config.toml` (auto-created with safe defaults).

### 6.2 Clean-Room Wire Protocol (`TX` v1)

Every message over either transport (`ADB` stream socket or `AOA` bulk pipe) uses a **12-byte big-endian header** followed by `Length` payload bytes:

```text
 0                   1                   2                   3
 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|      Magic = 0x5458 ("TX")    |  Version = 1  |     Type      |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|             Flags             |           StreamID            |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|                         Payload Length                        |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
```

- **Max Payload Length:** `262144` bytes (256 KiB). Frames exceeding this close the session with a protocol error.
- **Flags:**
  - `bit 0 (0x0001)` = `FLAG_BATCH`: Payload contains packed `[uint16_be len][bytes]...` sub-packets (used for `IP_PACKET` coalescing to slash syscall/USB overhead).
  - `bit 1 (0x0002)` = `FLAG_IPV6`: Identifies IPv6 address encoding in `TCP_OPEN`/`UDP_DATAGRAM`/`ICMP_ECHO`.
- **Frame Types:**
  - `0x01 HELLO` / `0x02 HELLO_ACK`: Protocol version, device ID/name, requested capabilities (`forward`, `reverse`, `lan`, `ipv6`), assigned virtual IPv4/IPv6, MTU, DNS IPs.
  - `0x03 PING` / `0x04 PONG`: 8-byte monotonic timestamp for RTT measurement and keepalive (2s interval, 6s timeout).
  - `0x10 IP_PACKET`: Raw (or batched) L3 IPv4/IPv6 packets from Android `VpnService` -> PC gVisor netstack (Reverse Tether & Phone->PC LAN), and return packets PC gVisor -> Android `VpnService`.
  - `0x20 TCP_OPEN`: `(StreamID, AddrFamily, DstIP[4|16], DstPort, InitialWindow)` — PC asks Android to open an outbound TCP socket bound to the phone's physical network (Forward Tether).
  - `0x21 TCP_OPEN_ACK`: `(StreamID, StatusCode, InitialWindow)` — Success (`0`) or POSIX/errno mapped failure code.
  - `0x22 TCP_DATA`: `(StreamID, Payload)` — Bidirectional TCP stream payload.
  - `0x23 TCP_WINDOW`: `(StreamID, CreditDelta uint32)` — Credit-based per-stream flow control (initial window `256 KiB`, replenished as consumer drains) to prevent a stalled stream from blocking other multiplexed streams (eliminates TCP-over-TCP head-of-line meltdown).
  - `0x24 TCP_CLOSE`: `(StreamID, Flags: FIN|RST)` — Half-close or reset a single stream.
  - `0x30 UDP_DATAGRAM`: `(FlowID/StreamID, AddrFamily, SrcPort, DstIP, DstPort, Payload)` — Multiplexed UDP datagrams for Forward Tether (NAT table on PC + Android `DatagramSocket` bound to physical network).
  - `0x40 ICMP_ECHO` / `0x41 ICMP_REPLY`: `(SeqID, AddrFamily, DstIP, Identifier, Sequence, Payload)` — ICMP echo relay for `ping`.
  - `0x50 CONTROL`: JSON control payload for live mode changes (`enable_forward`, `enable_reverse`, `mtu`, `dns_servers`).
  - `0x51 STATS`: Periodic telemetry snapshot (device battery/thermal/network type, Android Rx/Tx bytes).

### 6.3 Bidirectional Data Paths & Loop Prevention

1. **Reverse Tether (PC -> Phone):**
   - Android `TetherXService` creates `VpnService.Builder` with assigned virtual IP (`10.214.0.10/24`, `fd7e:7e40::10/64`), DNS (`10.214.0.1`, `fd7e:7e40::1`), default routes (`0.0.0.0/0`, `::/0`), `setMtu(mtu)`, and `addDisallowedApplication` (or `addAllowedApplication`) from `SplitTunnelStore`, **always excluding `dev.tetherx.app` itself** via `addDisallowedApplication(packageName)`.
   - Android reads L3 packets from the TUN `ParcelFileDescriptor`, coalesces up to 64 KiB or 500 µs into a batched `IP_PACKET` frame, and writes to the active transport (`ADB` or `AOA`).
   - PC receives `IP_PACKET`, injects packets into gVisor `netstack`.
     - Packets destined to `10.214.0.1` / `fd7e:7e40::1` or another connected phone in `10.214.0.0/24` are routed locally (Virtual LAN).
     - DNS queries (`:53`) are handled by `internal/dns` (DoH/DoT/cache/blocklist).
     - Internet TCP/UDP/ICMP flows are terminated by gVisor and dialed out via standard unprivileged Linux sockets (automatically honoring any PC VPN, Ethernet, or Wi-Fi connection).

2. **Forward Tether (Phone -> PC):**
   - *Path A (System-Wide TUN):* Linux `tetherx0` TUN receives host IP packets -> gVisor `netstack` terminates TCP/UDP/ICMP/DNS locally on PC -> dispatches `TCP_OPEN` / `UDP_DATAGRAM` / `ICMP_ECHO` frames over USB.
   - *Path B (Zero-Privilege Proxy):* Local apps connect to `127.0.0.1:1080` (SOCKS5) or `127.0.0.1:8080` (HTTP CONNECT) -> `internal/proxy` dispatches `TCP_OPEN` / `UDP_DATAGRAM` frames directly over USB without needing `tetherx0` or `CAP_NET_ADMIN`.
   - *Android Outbound Execution (Zero Routing Loop):* On Android, `ForwardProxyEngine` requests the underlying physical network (`NET_CAPABILITY_INTERNET` + `NET_CAPABILITY_NOT_VPN` via `ConnectivityManager.requestNetwork`) and calls `network.bindSocket(socket)` / `network.socketFactory` for every `TCP_OPEN` and `UDP_DATAGRAM`. Even if `VpnService` is simultaneously active for Reverse Tether or split tunneling, bound sockets bypass the VPN interface completely.

3. **Crash-Safe Linux Route & DNS Recovery (`internal/netmgr`):**
   - Before modifying any Linux route or DNS state, `netmgr` snapshots the pre-existing state (default gateway interface/metric, `resolvectl` link DNS, NetworkManager unmanaged overrides, or `/etc/resolv.conf` symlink/content) atomically to `/run/tetherx/netstate.json` (or `/tmp/tetherx-netstate-$UID.json` fallback).
   - Graceful shutdown (`SIGINT`, `SIGTERM`, `tetherx down`) restores the snapshot synchronously.
   - On `tetherx daemon` startup—and explicitly via `tetherx doctor --recover`—if a stale state file exists from an unclean exit (`SIGKILL`/power loss), `tetherx` tears down any leftover `tetherx0` routes/DNS overrides and restores host connectivity automatically before continuing.

### 6.4 Android Companion Architecture (`android/`)

- **Application ID:** `dev.tetherx.app` (`minSdk 26`, `targetSdk 35`, tested on Pixel 10 Pro XL Android 17 / SDK 37).
- **Manifest Permissions:** `INTERNET`, `ACCESS_NETWORK_STATE`, `CHANGE_NETWORK_STATE`, `FOREGROUND_SERVICE`, `FOREGROUND_SERVICE_CONNECTED_DEVICE`, `POST_NOTIFICATIONS`, `WAKE_LOCK`, `QUERY_ALL_PACKAGES` (for per-app split-tunneling picker), `ACCESS_LOCAL_NETWORK` (Android 17 local network permission), plus `android.hardware.usb.action.USB_ACCESSORY_ATTACHED` intent filter with `res/xml/accessory_filter.xml` (`manufacturer="TetherX"`, `model="TetherX Bridge"`).
- **Key Components:**
  - `TetherXService` (`VpnService`): Owns the `SessionEngine`, foreground notification (`connectedDevice` type, live speed & mode, Disconnect action), partial `WAKE_LOCK`, and physical `NetworkCallback`.
  - `AdbTransportListener`: Listens on `LocalServerSocket("tetherx")` (`localabstract:tetherx`) when ADB mode is enabled.
  - `AoaTransportHandler`: Handles `UsbManager.openAccessory(accessory)` stream I/O with dedicated reader/writer coroutine dispatchers and zero-copy buffer pooling.
  - `ForwardProxyEngine`: Non-blocking socket pool (Java NIO `Selector` / bounded coroutines) binding sockets to `physicalNetwork` (`NET_CAPABILITY_INTERNET` + `NET_CAPABILITY_NOT_VPN`), enforcing credit-based `TCP_WINDOW` backpressure, and maintaining a UDP NAT table with idle eviction.
  - `SplitTunnelStore`: DataStore/SharedPreferences persistence for `mode` (`ALL`, `EXCLUDE_SELECTED`, `INCLUDE_SELECTED`) and selected package names.
  - `MainActivity` (Jetpack Compose + Material 3): Clean single-screen/tabbed UI showing Connection Status & Transport badge (`ADB` / `AOA`), Mode toggle (`Forward`, `Reverse`, `Both`, `LAN Only`), Live Rx/Tx + RTT sparkline, Split Tunneling app picker, DNS/MTU settings, and Battery Optimization / Permission readiness banner.

---

## 7. Phased Implementation & Verification Plan

1. **Phase 1 — Go Core Engine, ADB Transport, Proxy & Web UI:**
   - Implement `proto`, `adb` transport, `netstack` (gVisor), `dns` (DoH/DoT/cache/blocklist), `proxy` (SOCKS5 + HTTP CONNECT), `control` (HTTP/WS + embedded Web UI), and `cmd/tetherx` CLI.
   - Verify with Go unit tests (wire framing, credit flow control, DNS cache/blocklist, SOCKS5/HTTP CONNECT loopback) and simulated transport integration tests.
2. **Phase 2 — Android Companion & Live ADB End-to-End Verification:**
   - Scaffold Gradle/Kotlin/Compose project in `android/`, implement `TetherXService`, `AdbTransportListener`, `SessionEngine`, `ForwardProxyEngine`, `SplitTunnelStore`, and UI.
   - Build APK, install on the connected Pixel 10 Pro XL (`ANDROID_SERIAL_EXAMPLE`), and verify live **Reverse Tether**, **Forward Tether via SOCKS5/HTTP proxy**, **Split Tunneling**, and **DoH/blocklist** end-to-end.
3. **Phase 3 — Linux TUN System-Wide Forward Tether, Local LAN, ICMP & Setup:**
   - Implement `internal/tun`, `internal/netmgr` (with crash-safe state persistence & `tetherx doctor --recover`), Local LAN routing, ICMP echo relay, `systemd` unit, `udev` rules, and `tetherx setup-linux`.
   - Verify system-wide `curl`/DNS/ICMP over `tetherx0` and forced-crash recovery.
4. **Phase 4 — USB AOA Transport (`libusb-1.0`) & Benchmarks:**
   - Implement `internal/transport/aoa` (`libusb-1.0`) and Android `AoaTransportHandler` + `auto` failover between ADB and AOA.
   - Benchmark throughput (`iperf3` / HTTP transfer) and ping RTT across ADB vs. AOA on the Pixel 10 Pro XL.

---

## 8. Our Calls (Defaults Chosen for User Review)

The following design choices were made by us and can be adjusted before or during implementation:

1. **Name & Location:** Project named **TetherX** (`dev.tetherx.app`), initialized at `<repo-root>` under the **MIT** license.
2. **Default Transport Precedence (MTP-Safe `auto`):** Prefer **ADB** when an authorized ADB device is attached (keeps MTP file transfer working and supports Wireless ADB), and never issue `AOA START` automatically in `auto` mode unless `aoa_auto_switch = true` is explicitly enabled (per-device or globally, default `false`) or the user selects `aoa` explicitly.
3. **Multi-Device Forward Tether Uplink Policy:** Single active primary phone uplink with automatic failover to the next ready Forward-capable device on disconnect/timeout, plus optional per-device local proxy port bindings (`device_proxy_port`) for explicit multi-phone routing.
4. **Desktop UI Architecture:** Single multicall Go binary `tetherx` serving an embedded local Web UI on `127.0.0.1:17420` + CLI + optional `systemd` service, instead of a separate heavy GUI toolkit.
5. **Virtual Subnet:** `10.214.0.0/24` (PC = `10.214.0.1`, devices = `10.214.0.10+`) and IPv6 ULA `fd7e:7e40::/64` (PC = `fd7e:7e40::1`).
6. **Local Proxy Ports (Zero-Privilege Forward Tether):** SOCKS5 on `127.0.0.1:1080` and HTTP CONNECT on `127.0.0.1:8080` (configurable in `config.toml`).
7. **v1 Platform Scope:** Linux (`x86_64` / `arm64`) desktop + Android (`minSdk 26`, `targetSdk 35+`, tested on Android 17), keeping OS-specific adapters behind interfaces for future Windows/macOS support.
8. **Tooling Setup During Build:** We will install Go (`1.24+`), `libusb-1.0-dev`, and Android SDK CLI build-tools locally so both desktop and Android binaries compile and run on this host.
9. **Deterministic LAN IP Leases:** Virtual LAN device IPs (`10.214.0.10+` / `fd7e:7e40::10+`) are deterministically assigned and persisted per device serial/ID in `leases.json`.
10. **Privileged System Service for Headless TUN + DNS:** System-wide TUN/DNS/headless operation runs as a `systemd` system service (`AmbientCapabilities=CAP_NET_ADMIN` + `plugdev` + PolicyKit for `systemd-resolved`/`NetworkManager`), keeping user-session Reverse/Proxy mode 100% unprivileged.
11. **Unprivileged LAN Access & Unattended ADB Wake:** Without `tetherx0` TUN, PC -> Phone Virtual LAN connections route through the built-in SOCKS5/HTTP proxy and `tetherx forward` local port forwards; `tetherx up` can wake `dev.tetherx.app` via ADB `shell:am start`. Desktop config is session orchestrator while Android enforces `VpnService` consent (`pending_vpn_consent`).
12. **IPv6 Compatibility Scope:** IPv6 modes are `auto`, `v4-only`, and `off` (delegating IPv6-only carrier 464XLAT to Android's native CLAT via bound sockets rather than re-implementing RFC 6146 NAT64 in gVisor).

---

## 9. What's Left to the Builder

- Exact Go module dependency versions (`gvisor.dev/gvisor`, `github.com/miekg/dns`, `github.com/vishvananda/netlink`, `github.com/BurntSushi/toml`, `nhooyr.io/websocket` or `gorilla/websocket`) and internal file decomposition.
- Exact Jetpack Compose screen layout, component hierarchy, and theme styling.
- Exact default DoH/DoT resolver URLs and blocklist parser implementation details.
- Exact `tetherx setup-linux` shell/Go privilege helper script, udev rules list, and `systemd` unit template.
- Exact unit, integration, and live ADB/AOA benchmark harness scripts.
