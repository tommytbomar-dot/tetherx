# TetherX Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build **TetherX**, a clean-room, open-source (MIT), zero-paywall USB tethering and reverse-tethering suite for Linux and Android with dual transport (ADB + USB AOA), gVisor dual-stack netstack, DoH/DoT DNS, unprivileged SOCKS5/HTTP proxy, crash-safe Linux TUN/DNS management, split tunneling, and an embedded localhost Web UI.

**Architecture:** A single multicall Go binary (`tetherx`) hosts the `TX` v1 multiplexed framing protocol, pure-Go ADB smart-socket transport and optional `libusb-1.0` AOA transport (`-tags aoa`), `gvisor.dev/gvisor` userspace TCP/IP netstack, `miekg/dns` forwarder, unprivileged SOCKS5/HTTP CONNECT proxy, Linux `tetherx0` TUN + crash-safe `netmgr`, and Unix/HTTP/WebSocket control plane. The native Kotlin + Jetpack Compose Android companion (`dev.tetherx.app`) runs `VpnService` (Reverse Tether + per-app split tunneling) and `ForwardProxyEngine` (`ConnectivityManager.requestNetwork` + `network.bindSocket` to avoid VPN routing loops) over both `LocalServerSocket("tetherx")` and `UsbManager.openAccessory`.

**Tech Stack:** Go 1.26 (`gvisor.dev/gvisor`, `github.com/miekg/dns`, `github.com/vishvananda/netlink`, `github.com/BurntSushi/toml`, `github.com/coder/websocket`), C/libusb-1.0 (build tag `aoa`), Kotlin 2.0 + Jetpack Compose + Material 3 + Coroutines + Gradle 8.x (Android `minSdk 26`, `targetSdk 35`, tested on Android 17 / SDK 37).

**Spec:** [2026-12-06-tetherx-design.md](../specs/2026-12-06-tetherx-design.md)

---

## Global Constraints

- 100% clean-room Go + Kotlin codebase under the MIT license; zero paywall, auth, billing, NTP license checks, telemetry, or interoperability with proprietary Tetrd binaries.
- Single multicall Go binary `tetherx` compiling without cgo in default pure-Go mode (`adb` transport) and optionally with `-tags aoa` (`libusb-1.0-0-dev`).
- Android companion `dev.tetherx.app` (`minSdk 26`, `targetSdk 35`, `compileSdk 35`, verified on Pixel 10 Pro XL Android 17 / SDK 37 `arm64-v8a`), zero root required.
- Clean-room `TX` v1 wire protocol: 12-byte big-endian header (`Magic 0x5458`, `Version 1`, `Type`, `Flags`, `StreamID`, `Length <= 262144`), credit-based per-stream TCP flow control (`256 KiB` initial window), 2s `PING`/`PONG` keepalive, 6s dead-link timeout.
- Virtual LAN subnet `10.214.0.0/24` (PC `10.214.0.1`, devices `10.214.0.10+` persisted deterministically in `leases.json`) + IPv6 ULA `fd7e:7e40::/64` (PC `fd7e:7e40::1`); default proxy listeners `127.0.0.1:1080` (SOCKS5) & `127.0.0.1:8080` (HTTP CONNECT); Web UI `127.0.0.1:17420`.
- Least-privilege Linux security: zero `setuid root`, zero AppArmor `unconfined` profiles; user-session `tetherx daemon` works completely unprivileged for Reverse Tether, SOCKS5/HTTP Forward Tether, and proxied Virtual LAN; system-wide `tetherx0` TUN + DNS runs via `systemd` system service (`AmbientCapabilities=CAP_NET_ADMIN` + `plugdev` + PolicyKit).
- MTP-safe `auto` transport (`aoa_auto_switch = false` by default) and primary-active Forward Tether uplink with automatic failover + optional per-device local proxy port bindings (`device_proxy_port`).

## Review Focus

1. **Crash / `SIGKILL` during System-Wide Forward Tether leaving host DNS or default route broken** — `netmgr.RecoverIfStale()` must restore the pre-session gateway route and `/etc/resolv.conf` / `systemd-resolved` / `NetworkManager` state from `/run/tetherx/netstate.json` on startup and via `tetherx doctor --recover` -> pinned in Task 9 (`TestNetMgrRecoverFromStaleSnapshot`).
2. **Single stalled TCP stream blocking all other multiplexed streams (head-of-line blocking)** — Per-stream `256 KiB` credit accounting must block only the saturated stream while healthy streams continue sending -> pinned in Task 1 (`TestCreditWindowPreventsHeadOfLineBlock`) and Task 4 (`TestSessionStreamBackpressure`).
3. **Simultaneous Forward + Reverse Tether causing an Android VPN routing loop** — `ForwardProxyEngine` must bind outbound sockets to the `NET_CAPABILITY_NOT_VPN` `Network`, and `TetherXService` must call `addDisallowedApplication(packageName)` -> pinned in Task 7 (`ForwardProxyEngineTest.bindsOutboundSocketToNonVpnNetwork` and `TetherXServiceTest.excludesSelfPackageFromVpn`).
4. **ADB daemon restart or USB cable replug mid-session leaking goroutines or hanging sockets** — Transport drop must cancel session context cleanly, close active streams, trigger primary-uplink failover, and reconnect without goroutine leaks -> pinned in Task 2 (`TestADBClientReconnectsOnServerDrop`) and Task 4 (`TestSessionDeadLinkTimeoutClosesAndNotifies`).
5. **Unauthorized or USB-debugging-off phone plugged in under `auto` mode accidentally issuing `AOA START` and killing MTP** — Policy selector must refuse to send `AOA START` unless `aoa_auto_switch = true` or explicit `aoa` transport is selected -> pinned in Task 10 (`TestTransportPolicyNeverTriggersAOAWithoutOptIn`).

---

## File Structure

### Desktop Go (`cmd/`, `internal/`, `packaging/`)
- `go.mod`, `go.sum`, `LICENSE` — Go module definition & MIT license.
- `internal/config/config.go` — TOML config (`~/.config/tetherx/config.toml` or `/etc/tetherx/config.toml`) and runtime path resolution (user vs. `--system`).
- `internal/config/leases.go` — Thread-safe deterministic IPv4/IPv6 lease allocator persisted in `leases.json`.
- `internal/proto/frame.go` — `TX` v1 12-byte header encode/decode, frame types, `IP_PACKET` batching/unbatching, and `TCP_OPEN`/`UDP_DATAGRAM`/`ICMP_ECHO` payload codecs.
- `internal/proto/credits.go` — Per-stream credit window tracker (`InitialWindow = 262144`) with non-blocking try-consume and async wait/release.
- `internal/transport/transport.go` — `Transport`, `Link`, `DeviceEvent`, and `Policy` (`auto`/`adb`/`aoa`, `aoa_auto_switch`) definitions.
- `internal/transport/adb/client.go` — Pure-Go ADB smart-socket client (`127.0.0.1:5037`: `host:track-devices`, `host:transport:<serial>`, `localabstract:tetherx`, `shell:am start`), plus `adb start-server` fallback.
- `internal/transport/aoa/aoa_linux.go` (`//go:build aoa`) & `internal/transport/aoa/aoa_stub.go` (`//go:build !aoa`) — `libusb-1.0` AOA v1/v2 control handshake (`51`/`52`/`53`) and async 64 KiB bulk IN/OUT link, plus stub when built without `-tags aoa`.
- `internal/dns/server.go` — `miekg/dns` UDP/TCP listener, TTL LRU cache, and AdGuard/hosts domain blocklist matcher.
- `internal/dns/upstream.go` — UDP, DoT (TLS 1.3), and DoH (`application/dns-message`) upstream clients + latency-ranked pool.
- `internal/session/session.go` — Per-device multiplexed `Session` (`HELLO`/`HELLO_ACK`, 2s `PING`/`PONG`, 6s timeout, `TCP_*`/`UDP_DATAGRAM`/`ICMP_ECHO`/`IP_PACKET`/`CONTROL`/`STATS`).
- `internal/session/manager.go` — Multi-device registry, primary Forward Tether uplink selector with automatic failover, and Virtual LAN peer packet router.
- `internal/netstack/stack.go` — `gvisor.dev/gvisor` dual-stack (`IPv4` + `IPv6`) `stack.Stack` wrapping reverse-tether `IP_PACKET` dialing, forward-tether TUN injection, DNS interception (`:53`), and unprivileged `SOCK_DGRAM` `IPPROTO_ICMP` echo relay.
- `internal/proxy/socks5.go` & `internal/proxy/httpconnect.go` — Unprivileged SOCKS5 (RFC 1928 TCP + UDP ASSOCIATE) and HTTP `CONNECT` listeners supporting default primary uplink, optional per-device ports, and `10.214.0.0/24` LAN routing.
- `internal/proxy/forward.go` — `tetherx forward <device> <localPort>:<remotePort>` local TCP port forwarder.
- `internal/tun/tun_linux.go` — `/dev/net/tun` (`IFF_TUN | IFF_NO_PI`) wrapper + netlink address/route/MTU assignment for `tetherx0`.
- `internal/netmgr/netmgr_linux.go` — Crash-safe Linux route & DNS snapshot/apply/restore (`netstate.json`, `systemd-resolved`, `NetworkManager`, `resolvconf`, `/etc/resolv.conf`).
- `internal/control/server.go`, `internal/control/ui/index.html` — Unix socket RPC + HTTP/WebSocket API (`127.0.0.1:17420`) + embedded single-page Web UI (`go:embed`).
- `cmd/tetherx/main.go`, `cmd/tetherx/commands.go` — Multicall CLI (`daemon`, `up`, `down`, `status`, `devices`, `forward`, `logs`, `doctor`, `setup-linux`).
- `packaging/linux/99-tetherx.rules`, `packaging/linux/tetherx.service`, `packaging/linux/49-tetherx.rules` — Udev rules, `systemd` system unit (`AmbientCapabilities=CAP_NET_ADMIN`), PolicyKit rules.

### Android Kotlin (`android/`)
- `android/settings.gradle.kts`, `android/build.gradle.kts`, `android/gradle.properties`, `android/app/build.gradle.kts` — Gradle 8.x Kotlin/Compose project (`minSdk 26`, `targetSdk 35`, `compileSdk 35`).
- `android/app/src/main/AndroidManifest.xml`, `android/app/src/main/res/xml/accessory_filter.xml` — Permissions (`FOREGROUND_SERVICE_CONNECTED_DEVICE`, `ACCESS_LOCAL_NETWORK`, `QUERY_ALL_PACKAGES`), `VpnService`, and `USB_ACCESSORY_ATTACHED` filter.
- `android/app/src/main/java/dev/tetherx/app/proto/TxProto.kt` — Kotlin `TX` v1 frame codec matching Go byte-for-byte.
- `android/app/src/main/java/dev/tetherx/app/net/SplitTunnelStore.kt` — DataStore persistence for `ALL` / `EXCLUDE_SELECTED` / `INCLUDE_SELECTED` + package list.
- `android/app/src/main/java/dev/tetherx/app/net/ForwardProxyEngine.kt` — Non-blocking TCP/UDP/ICMP outbound forwarder bound explicitly to `NET_CAPABILITY_NOT_VPN` `Network` with `TCP_WINDOW` credits.
- `android/app/src/main/java/dev/tetherx/app/transport/AdbTransportListener.kt` — `LocalServerSocket("tetherx")` listener accepting desktop ADB connections.
- `android/app/src/main/java/dev/tetherx/app/transport/AoaTransportHandler.kt` — `UsbManager.openAccessory` reader/writer loop.
- `android/app/src/main/java/dev/tetherx/app/service/SessionEngine.kt` — Multiplexed `TX` v1 session state machine, heartbeat, packet batching, and live throughput stats.
- `android/app/src/main/java/dev/tetherx/app/service/TetherXService.kt` — `VpnService` + `FOREGROUND_SERVICE_CONNECTED_DEVICE` + `WAKE_LOCK` + self-exclusion.
- `android/app/src/main/java/dev/tetherx/app/ui/MainActivity.kt` — Material 3 Jetpack Compose UI (connection/transport badge, mode selector, live Rx/Tx + RTT, split-tunneling picker, DNS/MTU settings, battery/VPN consent banner).

### Scripts & Docs
- `scripts/bench.sh` — Live throughput (`curl`/HTTP stream) and latency (`ping`) comparison script over ADB vs. AOA.
- `README.md` — Install, quickstart, unprivileged vs. system-wide setup, CLI/Web UI reference.

---

### Task 1: Toolchain Setup, Go Module, Config/Leases & `TX` v1 Wire Protocol

**Files:**
- Create: `LICENSE`
- Create: `go.mod`
- Create: `internal/config/config.go`
- Create: `internal/config/leases.go`
- Create: `internal/proto/frame.go`
- Create: `internal/proto/credits.go`
- Test: `internal/config/config_test.go`
- Test: `internal/proto/frame_test.go`

**Interfaces:**
- Consumes: none (foundational task)
- Produces:
  - `config.Default() config.Config`, `config.Load(path string) (config.Config, error)`, `config.Save(path string, cfg config.Config) error`, `config.RuntimePaths(system bool) config.Paths`
  - `config.NewLeaseStore(path string) (*config.LeaseStore, error)`, `(*LeaseStore).Allocate(deviceID string) (v4 netip.Addr, v6 netip.Addr, err error)`
  - `proto.EncodeFrame(w io.Writer, f proto.Frame) error`, `proto.DecodeFrame(r io.Reader) (proto.Frame, error)`, `proto.PackBatch(pkts [][]byte) ([]byte, error)`, `proto.UnpackBatch(payload []byte) ([][]byte, error)`
  - `proto.NewCreditWindow(initial uint32) *proto.CreditWindow`, `(*CreditWindow).Acquire(ctx context.Context, n uint32) error`, `(*CreditWindow).Add(delta uint32)`, `(*CreditWindow).Available() uint32`

- [ ] **Step 1: Install Go & libusb dev headers and initialize Go module**

Run:
```bash
sudo apt-get update && sudo apt-get install -y golang-go libusb-1.0-0-dev
go version
pkg-config --modversion libusb-1.0
```
Expected: `go version go1.26... linux/amd64` and `libusb-1.0` version `1.0.29` (or similar).

Create MIT `LICENSE` and `go.mod` (`module github.com/tetherx/tetherx`, `go 1.26`).

- [ ] **Step 2: Write the failing config & lease tests (`internal/config/config_test.go`)**

```go
func TestDefaultConfigAndRoundTrip(t *testing.T) {
    dir := t.TempDir()
    p := filepath.Join(dir, "config.toml")
    cfg := Default()
    if cfg.Transport.AOAAutoSwitch { t.Fatal("aoa_auto_switch must default to false to protect MTP") }
    if cfg.Network.SubnetV4 != "10.214.0.0/24" { t.Fatalf("unexpected subnet: %s", cfg.Network.SubnetV4) }
    if cfg.Proxy.Socks5Addr != "127.0.0.1:1080" || cfg.Proxy.HTTPAddr != "127.0.0.1:8080" { t.Fatal("unexpected proxy defaults") }
    if cfg.Control.WebUIAddr != "127.0.0.1:17420" { t.Fatal("unexpected webui default") }
    if err := Save(p, cfg); err != nil { t.Fatal(err) }
    got, err := Load(p)
    if err != nil || got.Network.MTU != 1500 { t.Fatalf("round-trip failed: %+v %v", got, err) }
}

func TestLeaseStoreDeterministicPersistence(t *testing.T) {
    p := filepath.Join(t.TempDir(), "leases.json")
    s1, _ := NewLeaseStore(p)
    v4a, v6a, err := s1.Allocate("ANDROID_SERIAL_EXAMPLE")
    if err != nil || v4a.String() != "10.214.0.10" || v6a.String() != "fd7e:7e40::10" { t.Fatalf("bad first lease: %v %v %v", v4a, v6a, err) }
    v4b, _, _ := s1.Allocate("DEVICE_2")
    if v4b.String() != "10.214.0.11" { t.Fatalf("bad second lease: %s", v4b) }
    s2, _ := NewLeaseStore(p)
    v4a2, v6a2, _ := s2.Allocate("ANDROID_SERIAL_EXAMPLE")
    if v4a2 != v4a || v6a2 != v6a { t.Fatalf("lease not persisted: %v vs %v", v4a2, v4a) }
}
```

- [ ] **Step 3: Write the failing `TX` v1 protocol & credit window tests (`internal/proto/frame_test.go`)**

```go
func TestFrameCodecAndMaxPayloadGuard(t *testing.T) {
    var buf bytes.Buffer
    want := Frame{Type: TypeIPPacket, Flags: FlagBatch | FlagIPv6, StreamID: 7, Payload: []byte{1, 2, 3, 4}}
    if err := EncodeFrame(&buf, want); err != nil { t.Fatal(err) }
    raw := buf.Bytes()
    if len(raw) != 16 || raw[0] != 0x54 || raw[1] != 0x58 || raw[2] != 1 { t.Fatalf("bad 12B header: %x", raw[:12]) }
    got, err := DecodeFrame(&buf)
    if err != nil || got.Type != want.Type || got.Flags != want.Flags || got.StreamID != want.StreamID || !bytes.Equal(got.Payload, want.Payload) {
        t.Fatalf("mismatch: %+v err=%v", got, err)
    }
    oversized := []byte{0x54, 0x58, 1, TypeTCPData, 0, 0, 0, 1, 0x00, 0x04, 0x00, 0x01} // 262145 bytes
    if _, err := DecodeFrame(bytes.NewReader(oversized)); !errors.Is(err, ErrPayloadTooLarge) {
        t.Fatalf("expected ErrPayloadTooLarge, got %v", err)
    }
}

func TestBatchRoundTrip(t *testing.T) {
    pkts := [][]byte{{0x45, 0x00, 0x00, 0x14}, {0x60, 0x00, 0x00, 0x00}}
    packed, err := PackBatch(pkts)
    if err != nil { t.Fatal(err) }
    unpacked, err := UnpackBatch(packed)
    if err != nil || len(unpacked) != 2 || !bytes.Equal(unpacked[0], pkts[0]) || !bytes.Equal(unpacked[1], pkts[1]) {
        t.Fatalf("batch mismatch: %v %v", unpacked, err)
    }
}

func TestCreditWindowPreventsHeadOfLineBlock(t *testing.T) {
    w1 := NewCreditWindow(8)
    w2 := NewCreditWindow(8)
    if err := w1.Acquire(context.Background(), 8); err != nil { t.Fatal(err) }
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
    defer cancel()
    if err := w1.Acquire(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
        t.Fatalf("saturated stream must block, got %v", err)
    }
    if err := w2.Acquire(context.Background(), 4); err != nil {
        t.Fatalf("healthy stream must not block: %v", err)
    }
}
```

- [ ] **Step 4: Run tests to verify failure**

Run: `go test ./internal/config ./internal/proto -v`
Expected: FAIL (packages/functions undefined).

- [ ] **Step 5: Implement `internal/config` and `internal/proto`**
  - `internal/config/config.go`: `Config` struct (`Transport.Preferred`, `Transport.AOAAutoSwitch`, `Network.Mode`, `Network.IPv6Mode`, `Network.MTU`, `Network.SubnetV4`, `Network.SubnetV6`, `DNS.Mode`, `DNS.Upstreams`, `DNS.BlocklistPaths`, `Proxy.Socks5Addr`, `Proxy.HTTPAddr`, `Control.WebUIAddr`, `Devices map[string]DeviceConfig` with `DeviceProxyPort`, `Transport`, `AOAAutoSwitch`) using `github.com/BurntSushi/toml`.
  - `internal/config/leases.go`: Persistent atomic JSON store assigning `10.214.0.10..250` and `fd7e:7e40::10..fa` deterministically per device ID.
  - `internal/proto/frame.go`: Exact 12-byte big-endian header (`Magic = 0x5458`, `Version = 1`), constants `TypeHello` (`0x01`) through `TypeStats` (`0x51`), `MaxPayloadBytes = 262144`, `PackBatch`/`UnpackBatch` (`uint16_be` lengths).
  - `internal/proto/credits.go`: `CreditWindow` using `sync.Mutex` + notification channel so `Acquire(ctx, n)` waits until `avail >= n` or `ctx.Done()`.

- [ ] **Step 6: Run tests to verify pass and commit**

Run: `go test -race ./internal/config ./internal/proto -v`
Expected: PASS (all tests green).

```bash
git add LICENSE go.mod go.sum internal/config internal/proto
git commit -m "feat(core): add config, persistent LAN leases, and TX v1 wire protocol"
```

---

### Task 2: Pure-Go ADB Smart-Socket Client & Transport

**Files:**
- Create: `internal/transport/transport.go`
- Create: `internal/transport/adb/client.go`
- Test: `internal/transport/adb/client_test.go`

**Interfaces:**
- Consumes: `proto.Frame`, `proto.EncodeFrame`, `proto.DecodeFrame`
- Produces:
  - `transport.DeviceEvent{Serial string, State string, Kind transport.Kind}`
  - `transport.Link` (`io.ReadWriteCloser` + `Kind() transport.Kind`, `Serial() string`)
  - `adb.NewClient(addr string) *adb.Client` (defaults to `"127.0.0.1:5037"`)
  - `(*adb.Client).TrackDevices(ctx context.Context) (<-chan []transport.DeviceEvent, error)`
  - `(*adb.Client).OpenAbstractSocket(ctx context.Context, serial, name string) (transport.Link, error)`
  - `(*adb.Client).WakeActivity(ctx context.Context, serial, component string) error`

- [ ] **Step 1: Write failing ADB smart-socket tests against an in-process mock ADB server (`internal/transport/adb/client_test.go`)**

```go
func TestADBClientTrackOpenAndWake(t *testing.T) {
    // Mock TCP listener speaking ADB smart-socket length-prefixed hex (4-hex-digit len + payload):
    // 1. "host:track-devices" -> OKAY + "001eANDROID_SERIAL_EXAMPLE\tdevice\n"
    // 2. "host:transport:ANDROID_SERIAL_EXAMPLE" -> OKAY, then "localabstract:tetherx" -> OKAY -> echoes TX frame
    // 3. "host:transport:ANDROID_SERIAL_EXAMPLE" -> OKAY, then "shell:am start -n dev.tetherx.app/.MainActivity" -> OKAY + "Starting: Intent"
}

func TestADBClientReconnectsOnServerDrop(t *testing.T) {
    // Drops first TrackDevices TCP connection mid-stream, starts second response on same listener port;
    // asserts TrackDevices emits updated slice after backoff without leaking goroutines or exiting on transient EOF.
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `go test ./internal/transport/... -v`
Expected: FAIL (packages undefined).

- [ ] **Step 3: Implement `internal/transport/transport.go` and `internal/transport/adb/client.go`**
  - Use standard 4-byte ASCII hex framing (`fmt.Sprintf("%04x%s", len(cmd), cmd)`) over TCP to `127.0.0.1:5037`, checking `OKAY` / `FAIL` replies.
  - Only invoke `exec.Command("adb", "start-server")` if initial `net.DialTimeout` fails with connection refused.
  - `TrackDevices` reconnects on transient EOF with 250ms -> 2s exponential backoff until `ctx.Done()`.

- [ ] **Step 4: Run tests to verify pass and commit**

Run: `go test -race ./internal/transport/... -v`
Expected: PASS.

```bash
git add internal/transport
git commit -m "feat(transport): add transport interfaces and pure-Go ADB smart-socket client"
```

---

### Task 3: Embedded DNS Engine (UDP/TCP, DoH, DoT, Ranked Pool, Cache & Blocklist)

**Files:**
- Create: `internal/dns/upstream.go`
- Create: `internal/dns/server.go`
- Test: `internal/dns/server_test.go`

**Interfaces:**
- Consumes: `config.DNSConfig`
- Produces:
  - `dns.NewServer(cfg config.DNSConfig, dialer dns.DialFunc) (*dns.Server, error)`
  - `(*dns.Server).Exchange(ctx context.Context, req *mdns.Msg) (*mdns.Msg, dns.QueryStat, error)`
  - `(*dns.Server).ServePacketConn(pc net.PacketConn) error`
  - `(*dns.Server).ServeListener(ln net.Listener) error`
  - `(*dns.Server).RecentQueries(limit int) []dns.QueryStat`

- [ ] **Step 1: Write failing DNS tests (`internal/dns/server_test.go`)**

```go
func TestDNSBlocklistCacheAndLatencyRanking(t *testing.T) {
    // 1. Write temp hosts-format blocklist blocking "ads.example.com"
    // 2. Start two mock UDP upstream DNS servers on 127.0.0.1:0 (one adds 80ms delay, one 0ms)
    // 3. Assert "ads.example.com" returns NXDOMAIN/0.0.0.0 with QueryStat.Blocked == true without hitting upstream
    // 4. Assert "ok.example.com" hits upstream once, returns cached answer on second query (UpstreamHits == 1)
    // 5. Assert pool prefers fast upstream after rank pass
}

func TestDoHAndDoTUpstreams(t *testing.T) {
    // Local httptest.NewTLSServer handling POST application/dns-message + local TLS listener for DoT (2B len prefix)
    // Assert Exchange succeeds via both schemes with custom dialer
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `go test ./internal/dns/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/dns/upstream.go` and `internal/dns/server.go`**
  - Use `github.com/miekg/dns` (`mdns`). Support `udp://`, `tcp://`, `tls://` (DoT), and `https://` (DoH RFC 8484).
  - Rank upstreams by EWMA RTT, cache by `(qname, qtype)` respecting minimum TTL, match hosts/AdGuard `||domain^` rules via suffix map, and keep a 200-entry ring buffer for Web UI/CLI `logs`.

- [ ] **Step 4: Run tests to verify pass and commit**

Run: `go test -race ./internal/dns/... -v`
Expected: PASS.

```bash
git add internal/dns
git commit -m "feat(dns): add DoH/DoT/UDP DNS forwarder with ranked pools, cache, and blocklist"
```

---

### Task 4: Session Multiplexer, Multi-Device Manager & gVisor Dual-Stack Netstack

**Files:**
- Create: `internal/session/session.go`
- Create: `internal/session/manager.go`
- Create: `internal/netstack/stack.go`
- Test: `internal/session/session_test.go`
- Test: `internal/netstack/stack_test.go`

**Interfaces:**
- Consumes: `proto`, `transport`, `config.LeaseStore`, `dns.Server`
- Produces:
  - `session.New(link transport.Link, cfg session.Options) *session.Session`
  - `(*Session).Start(ctx context.Context) error`, `(*Session).OpenTCP(ctx context.Context, dst netip.AddrPort) (net.Conn, error)`, `(*Session).SendUDP(srcPort uint16, dst netip.AddrPort, payload []byte) error`, `(*Session).SendICMP(ctx context.Context, dst netip.Addr, id, seq uint16, payload []byte) ([]byte, error)`, `(*Session).SendIP(pkt []byte) error`, `(*Session).SetInboundIPHandler(fn func([]byte))`, `(*Session).SetControlHandler(fn func(session.ControlMsg))`, `(*Session).UpdateMode(mode string) error`, `(*Session).Stats() session.Snapshot`
  - `session.NewManager(leases *config.LeaseStore) *session.Manager`
  - `(*Manager).Register(s *session.Session) error`, `(*Manager).Unregister(serial string)`, `(*Manager).PrimaryForward() *session.Session`, `(*Manager).SetPrimary(serial string) error`, `(*Manager).BySerial(serial string) *session.Session`, `(*Manager).RouteLAN(srcSerial string, dstIP netip.Addr, pkt []byte) bool`, `(*Manager).All() []*session.Session`
  - `netstack.New(cfg netstack.Config, mgr *session.Manager, dnsSrv *dns.Server) (*netstack.Stack, error)`
  - `(*Stack).InjectReversePacket(serial string, pkt []byte)`, `(*Stack).InjectForwardPacket(pkt []byte)`, `(*Stack).AttachTUN(w io.Writer)`, `(*Stack).ActiveFlows() []netstack.FlowInfo`, `(*Stack).Close()`

- [ ] **Step 1: Write failing session & manager tests (`internal/session/session_test.go`)**

```go
func TestSessionHandshakeHeartbeatAndTimeout(t *testing.T) {
    // net.Pipe() pair: verifies HELLO/HELLO_ACK negotiation, 2s PING/PONG RTT tracking, and dead-link closure when peer stops replying
}

func TestSessionDeadLinkTimeoutClosesAndNotifies(t *testing.T) {
    // With configurable KeepaliveInterval=20ms, DeadTimeout=60ms, verifies Start returns ErrDeadLink, active streams unblock, and Manager fails over PrimaryForward to device 2
}

func TestSessionStreamBackpressure(t *testing.T) {
    // Opens two streams on net.Pipe(); blocks reading on stream 1 until its 256 KiB credit empties, verifies stream 2 continues full round-trip transfer
}
```

- [ ] **Step 2: Write failing gVisor netstack tests (`internal/netstack/stack_test.go`)**

```go
func TestNetstackReverseTetherTCPAndDNS(t *testing.T) {
    // Starts local loopback HTTP server + dns.Server; crafts raw IPv4 TCP SYN -> netstack.InjectReversePacket;
    // verifies TCP handshake, HTTP GET response packets arrive via SetInboundIPHandler, and UDP :53 DNS hits dns.Server
}

func TestNetstackLANPeerRouting(t *testing.T) {
    // Registers two mock sessions (10.214.0.10 and 10.214.0.11); injects IPv4 packet from .10 to .11 and asserts .11 receives it directly
}
```

- [ ] **Step 3: Run tests to verify failure**

Run: `go test ./internal/session ./internal/netstack -v`
Expected: FAIL.

- [ ] **Step 4: Implement `internal/session` and `internal/netstack`**
  - `session.go`: Single writer goroutine serializing `proto.EncodeFrame` on `Link`, reader loop dispatching `TCP_*`/`UDP_DATAGRAM`/`ICMP_REPLY`/`IP_PACKET`/`PONG`/`STATS`/`CONTROL`, credit window per `StreamID`.
  - `manager.go`: Primary-active selection (`PrimaryForward`) failing over automatically on `Unregister` or dead-link; `RouteLAN` matching `10.214.0.10+` / `fd7e:7e40::10+`.
  - `netstack/stack.go`: `gvisor.dev/gvisor/pkg/tcpip/stack` with `ipv4.NewProtocol`, `ipv6.NewProtocol`, `tcp.NewProtocol`, `udp.NewProtocol`, `icmp.NewProtocol4`, `icmp.NewProtocol6`. Reverse-tether channel endpoint intercepts outbound flows to dial host TCP/UDP/unprivileged `SOCK_DGRAM` ICMP sockets (or `dns.Server` for `:53`), while Forward-tether TUN endpoint forwards host flows via `mgr.PrimaryForward()`.

- [ ] **Step 5: Run tests to verify pass and commit**

Run: `go test -race ./internal/session ./internal/netstack -v`
Expected: PASS.

```bash
git add internal/session internal/netstack
git commit -m "feat(net): add multiplexed session manager and gVisor dual-stack netstack"
```

---

### Task 5: Unprivileged Proxy, Port Forwarder, Control API, Embedded Web UI & Multicall CLI

**Files:**
- Create: `internal/proxy/socks5.go`
- Create: `internal/proxy/httpconnect.go`
- Create: `internal/proxy/forward.go`
- Create: `internal/control/server.go`
- Create: `internal/control/ui/index.html`
- Create: `cmd/tetherx/main.go`
- Create: `cmd/tetherx/commands.go`
- Test: `internal/proxy/proxy_test.go`
- Test: `internal/control/server_test.go`

**Interfaces:**
- Consumes: `config.Config`, `session.Manager`, `dns.Server`, `netstack.Stack`, `transport/adb`
- Produces:
  - `proxy.NewSOCKS5(addr string, selector func() *session.Session, dnsSrv *dns.Server) *proxy.SOCKS5`
  - `proxy.NewHTTPConnect(addr string, selector func() *session.Session, dnsSrv *dns.Server) *proxy.HTTPConnect`
  - `proxy.StartPortForward(ctx context.Context, listenAddr string, dst netip.AddrPort, selector func() *session.Session) error`
  - `control.NewServer(opts control.Options) *control.Server` (Unix socket JSON-RPC + HTTP/WS on `127.0.0.1:17420`)

- [ ] **Step 1: Write failing proxy & control tests (`internal/proxy/proxy_test.go`, `internal/control/server_test.go`)**

```go
func TestSOCKS5AndHTTPConnectRouteOverSessionAndLAN(t *testing.T) {
    // Connects mock session whose OpenTCP returns an in-memory echo/HTTP server;
    // verifies SOCKS5 (no-auth, domain & IPv4) and HTTP CONNECT tunnel bytes end-to-end,
    // and verifies 10.214.0.10 target routes to the matching Virtual LAN session
}

func TestControlAPIStatusAndWebSocketTelemetry(t *testing.T) {
    // Starts control.Server on temp Unix socket + 127.0.0.1:0; checks GET /, GET /api/status, POST /api/primary, and WebSocket telemetry JSON frame
}
```

- [ ] **Step 2: Run tests to verify failure**

Run: `go test ./internal/proxy ./internal/control -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/proxy`, `internal/control`, `internal/control/ui/index.html`, and `cmd/tetherx`**
  - `socks5.go` & `httpconnect.go`: Resolve hostnames via `dnsSrv` (or send remote domain/IP), support optional per-device proxy listeners via `selector`, route `10.214.0.0/24` & `fd7e:7e40::/64` directly to the leased `Session`.
  - `control/server.go` + `ui/index.html`: Clean dark-mode single-file dashboard (no CDN external scripts!) displaying live Rx/Tx Mbps chart, RTT, connected devices, transport badges (`ADB`/`AOA`), primary uplink selector, mode toggle, active flow table, DNS query/block log, and config editor.
  - `cmd/tetherx`: Subcommands `daemon [--system]`, `up [serial] [--mode ...] [--transport ...]`, `down [serial]`, `status`, `devices`, `forward <serial> <localPort:remotePort>`, `logs`, `doctor [--recover]`, `setup-linux`.

- [ ] **Step 4: Run tests & build pure-Go binary to verify pass and commit**

Run:
```bash
go test -race ./internal/proxy ./internal/control ./cmd/tetherx -v
go build -o /tmp/tetherx-bin ./cmd/tetherx && /tmp/tetherx-bin --help
```
Expected: All tests PASS and `tetherx --help` prints subcommands cleanly.

```bash
git add internal/proxy internal/control cmd/tetherx
git commit -m "feat(app): add SOCKS5/HTTP proxy, port forwarder, Web UI control plane, and CLI"
```

---

### Task 6: Android SDK Setup, Kotlin/Gradle Scaffold & Cross-Language `TX` v1 Codec

**Files:**
- Create: `android/settings.gradle.kts`
- Create: `android/build.gradle.kts`
- Create: `android/gradle.properties`
- Create: `android/app/build.gradle.kts`
- Create: `android/app/src/main/AndroidManifest.xml`
- Create: `android/app/src/main/res/xml/accessory_filter.xml`
- Create: `android/app/src/main/java/dev/tetherx/app/proto/TxProto.kt`
- Create: `android/app/src/main/java/dev/tetherx/app/service/SessionEngine.kt`
- Test: `android/app/src/test/java/dev/tetherx/app/proto/TxProtoTest.kt`
- Test: `internal/proto/golden_test.go` (writes/verifies identical golden hex vector tested in Kotlin)

**Interfaces:**
- Consumes: `TX` v1 byte spec from Task 1
- Produces:
  - `TxFrame(val type: Byte, val flags: Int, val streamId: Int, val payload: ByteArray)`
  - `TxProto.encodeFrame(out: OutputStream, frame: TxFrame)`, `TxProto.decodeFrame(input: InputStream): TxFrame`, `TxProto.packBatch(packets: List<ByteArray>): ByteArray`, `TxProto.unpackBatch(payload: ByteArray): List<ByteArray>`
  - `SessionEngine(transportName: String, input: InputStream, output: OutputStream, listener: SessionListener)`

- [ ] **Step 1: Provision Android SDK Platform 35, Build-Tools 35.0.0 & Gradle 8.x**

Download Android `commandlinetools-linux` into `~/Android/Sdk/cmdline-tools/latest` (if absent), accept licenses, install `platforms;android-35` and `build-tools;35.0.0`, and bootstrap Gradle wrapper (`gradle wrapper --gradle-version 8.10.2` or download Gradle wrapper jar).
Verify: `~/Android/Sdk/platforms/android-35/android.jar` exists.

- [ ] **Step 2: Write failing golden-vector parity tests (`internal/proto/golden_test.go` and `TxProtoTest.kt`)**

```kotlin
@Test fun matchesGoGoldenVectorsAndRejectsOversizedPayload() {
    // Decodes hex vectors produced by Go TestGoldenVectors (HELLO, batched IP_PACKET, TCP_OPEN IPv4/IPv6, TCP_WINDOW),
    // re-encodes with TxProto.encodeFrame and asserts identical bytes; asserts 262145-byte frame throws IllegalArgumentException.
}
```

- [ ] **Step 3: Run Kotlin test to verify failure**

Run: `cd android && ./gradlew testDebugUnitTest`
Expected: FAIL (classes/project not yet defined).

- [ ] **Step 4: Scaffold Gradle project, Manifest (`FOREGROUND_SERVICE_CONNECTED_DEVICE`, `ACCESS_LOCAL_NETWORK`, `accessory_filter.xml`), `TxProto.kt`, and `SessionEngine.kt`**

- [ ] **Step 5: Run Go + Kotlin tests to verify pass and commit**

Run:
```bash
go test ./internal/proto -v
cd android && ./gradlew testDebugUnitTest
```
Expected: Both PASS.

```bash
git add internal/proto/golden_test.go android/
git commit -m "feat(android): scaffold Kotlin project and TX v1 SessionEngine with golden-vector tests"
```

---

### Task 7: Android `TetherXService`, `AdbTransportListener`, `ForwardProxyEngine` & `SplitTunnelStore`

**Files:**
- Create: `android/app/src/main/java/dev/tetherx/app/net/SplitTunnelStore.kt`
- Create: `android/app/src/main/java/dev/tetherx/app/net/ForwardProxyEngine.kt`
- Create: `android/app/src/main/java/dev/tetherx/app/transport/AdbTransportListener.kt`
- Create: `android/app/src/main/java/dev/tetherx/app/service/TetherXService.kt`
- Test: `android/app/src/test/java/dev/tetherx/app/net/ForwardProxyEngineTest.kt`
- Test: `android/app/src/test/java/dev/tetherx/app/service/TetherXServiceTest.kt`

**Interfaces:**
- Consumes: `TxProto`, `SessionEngine`
- Produces:
  - `SplitTunnelStore` (`loadPolicy(): SplitTunnelPolicy`, `savePolicy(policy: SplitTunnelPolicy)`)
  - `ForwardProxyEngine(networkProvider: () -> Network?, sendFrame: (TxFrame) -> Unit)` (`handleTcpOpen`, `handleTcpData`, `handleTcpWindow`, `handleTcpClose`, `handleUdpDatagram`, `handleIcmpEcho`, `closeAll`)
  - `AdbTransportListener(onClientConnected: (InputStream, OutputStream) -> Unit)` (`start()`, `stop()`)
  - `TetherXService : VpnService()` (`ACTION_START`, `ACTION_STOP`, `stateFlow: StateFlow<ServiceState>`)

- [ ] **Step 1: Write failing unit tests (`ForwardProxyEngineTest.kt`, `TetherXServiceTest.kt`)**

```kotlin
@Test fun bindsOutboundSocketToNonVpnNetwork() {
    // Injects mock Network + SocketFactory; verifies handleTcpOpen binds socket via network.bindSocket(socket) before connect(),
    // sends TCP_OPEN_ACK(status=0, window=262144), and returns error status if network is null
}

@Test fun excludesSelfPackageFromVpn() {
    // Verifies configureVpnBuilder(builder, config, policy) always invokes builder.addDisallowedApplication("dev.tetherx.app")
    // regardless of ALL / EXCLUDE_SELECTED / INCLUDE_SELECTED split-tunnel mode
}
```

- [ ] **Step 2: Run tests to verify failure**

Run: `cd android && ./gradlew testDebugUnitTest`
Expected: FAIL.

- [ ] **Step 3: Implement `SplitTunnelStore.kt`, `ForwardProxyEngine.kt`, `AdbTransportListener.kt`, and `TetherXService.kt`**
  - `TetherXService`: Requests physical network via `ConnectivityManager.requestNetwork` (`NET_CAPABILITY_INTERNET` + `NET_CAPABILITY_NOT_VPN`), runs `startForeground` with `ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE`, holds partial `PowerManager.WakeLock` while connected, handles `pending_vpn_consent` gracefully if `VpnService.prepare(this) != null`.
  - `AdbTransportListener`: Opens `LocalServerSocket("tetherx")` (`localabstract:tetherx`).
  - `ForwardProxyEngine`: Bound TCP sockets with credit window backpressure, UDP NAT map with 60s idle eviction, and ICMP echo via unprivileged ICMP/reachability check.

- [ ] **Step 4: Run tests to verify pass and commit**

Run: `cd android && ./gradlew testDebugUnitTest`
Expected: PASS.

```bash
git add android/app/src/main/java/dev/tetherx/app android/app/src/test
git commit -m "feat(android): implement VpnService, non-VPN bound ForwardProxyEngine, and ADB listener"
```

---

### Task 8: Android Compose UI & Live End-to-End ADB Verification on Pixel 10 Pro XL

**Files:**
- Create: `android/app/src/main/java/dev/tetherx/app/ui/MainActivity.kt`
- Create: `android/app/src/main/java/dev/tetherx/app/ui/SplitTunnelScreen.kt`

**Interfaces:**
- Consumes: `TetherXService`, `SplitTunnelStore`
- Produces: Installable `app-debug.apk` (`dev.tetherx.app`)

- [ ] **Step 1: Implement Material 3 Jetpack Compose UI (`MainActivity.kt`, `SplitTunnelScreen.kt`)**
  - Status card (`ADB` / `AOA` badge, live Rx/Tx Mbps, RTT ms), Mode selector (`Both`, `Reverse`, `Forward`, `LAN Only`), VPN & Notification & Battery-Optimization readiness banner (`Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS`), and searchable Split-Tunneling app picker.

- [ ] **Step 2: Build APK and install onto connected Pixel 10 Pro XL (`ANDROID_SERIAL_EXAMPLE`)**

Run:
```bash
cd android && ./gradlew assembleDebug
adb -s ANDROID_SERIAL_EXAMPLE install -r app/build/outputs/apk/debug/app-debug.apk
```
Expected: `Success`.

- [ ] **Step 3: Verify live ADB end-to-end Forward Proxy + Reverse Tether on device**

Run `tetherx daemon` + `tetherx up ANDROID_SERIAL_EXAMPLE` (unprivileged!), verify:
1. `tetherx status` shows `ANDROID_SERIAL_EXAMPLE` connected over `ADB` with RTT < 10 ms.
2. **Forward Tether (Zero-Privilege Proxy):** `curl --socks5-hostname 127.0.0.1:1080 https://ifconfig.me` succeeds using phone internet while MTP remains intact.
3. **Reverse Tether (after granting VPN prompt on Pixel):** Phone browser/app traffic flows through PC `netstack` + `internal/dns` and appears in `http://127.0.0.1:17420` live stats.

- [ ] **Step 4: Commit Android UI**

```bash
git add android/
git commit -m "feat(android): add Material 3 Compose UI and split-tunneling picker"
```

---

### Task 9: Linux TUN (`tetherx0`), Crash-Safe `netmgr`, Local LAN, ICMP & `setup-linux`

**Files:**
- Create: `internal/tun/tun_linux.go`
- Create: `internal/netmgr/netmgr_linux.go`
- Create: `packaging/linux/99-tetherx.rules`
- Create: `packaging/linux/tetherx.service`
- Create: `packaging/linux/49-tetherx.rules`
- Modify: `cmd/tetherx/commands.go` (wire `tetherx0` TUN lifecycle, `doctor --recover`, `setup-linux`)
- Test: `internal/netmgr/netmgr_linux_test.go`

**Interfaces:**
- Consumes: `netstack.Stack`, `config.Config`, `config.Paths`
- Produces:
  - `tun.Open(name string, mtu int) (*tun.Device, error)` (`*tun.Device` implements `io.ReadWriteCloser`), `(*Device).Configure(v4, v6 netip.Prefix) error`, `(*Device).Close() error`
  - `netmgr.New(statePath string, backend netmgr.Backend) *netmgr.Manager`
  - `(*Manager).EnableGateway(ifName string, dnsServers []netip.Addr) error`, `(*Manager).DisableGateway() error`, `(*Manager).RecoverIfStale() (bool, error)`

- [ ] **Step 1: Write failing crash-recovery & DNS-backend tests (`internal/netmgr/netmgr_linux_test.go`)**

```go
func TestNetMgrRecoverFromStaleSnapshot(t *testing.T) {
    // Uses a mock netmgr.Backend recording route/DNS commands and a temp netstate.json snapshot
    // written before an ungraceful exit (no DisableGateway called):
    // 1. EnableGateway writes snapshot atomically before applying tetherx0 default route + DNS
    // 2. New Manager calls RecoverIfStale(), verifies original default route & DNS are restored, and netstate.json is removed
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `go test ./internal/netmgr/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/tun/tun_linux.go`, `internal/netmgr/netmgr_linux.go`, and `packaging/linux/*`**
  - `tun_linux.go`: `/dev/net/tun` `TUNSETIFF` (`IFF_TUN | IFF_NO_PI`), netlink IPv4 `10.214.0.1/24` + IPv6 `fd7e:7e40::1/64` + MTU.
  - `netmgr_linux.go`: Auto-detect `systemd-resolved` (`resolvectl`), `NetworkManager` (`nmcli`), `resolvconf`, or `/etc/resolv.conf`; snapshot original state atomically to `netstate.json`; register `SIGINT`/`SIGTERM` cleanup; restore on `RecoverIfStale()` and `tetherx doctor --recover`.
  - `packaging/linux/`: `99-tetherx.rules` (`plugdev` USB permissions including `0x18D1`), `tetherx.service` (`AmbientCapabilities=CAP_NET_ADMIN`, `User=tetherx`, `SupplementaryGroups=plugdev`), `49-tetherx.rules` (PolicyKit for `org.freedesktop.resolve1.*` and `org.freedesktop.NetworkManager.*`).

- [ ] **Step 4: Run tests, verify system-wide `tetherx0` + crash recovery, and commit**

Run:
```bash
go test -race ./internal/netmgr ./internal/tun -v
```
Expected: PASS. (Also manually verify `tetherx setup-linux`, system-wide `curl` + `ping 10.214.0.10` + `kill -9` + `tetherx doctor --recover` restores host internet.)

```bash
git add internal/tun internal/netmgr packaging cmd/tetherx/commands.go
git commit -m "feat(linux): add tetherx0 TUN, crash-safe netmgr recovery, and systemd/udev setup"
```

---

### Task 10: USB AOA Direct Transport (`libusb-1.0` + Android) & MTP-Safe `auto` Policy

**Files:**
- Create: `internal/transport/aoa/aoa_linux.go` (`//go:build aoa`)
- Create: `internal/transport/aoa/aoa_stub.go` (`//go:build !aoa`)
- Create: `internal/transport/policy.go`
- Create: `android/app/src/main/java/dev/tetherx/app/transport/AoaTransportHandler.kt`
- Modify: `android/app/src/main/java/dev/tetherx/app/service/TetherXService.kt` (attach `AoaTransportHandler` on `USB_ACCESSORY_ATTACHED`)
- Test: `internal/transport/policy_test.go`

**Interfaces:**
- Consumes: `transport.Link`, `transport.DeviceEvent`, `config.Config`
- Produces:
  - `aoa.Supported() bool`, `aoa.NewWatcher() (transport.Watcher, error)`
  - `transport.SelectAction(cfg config.Config, dev transport.ProbedDevice) transport.Action` (`ActionUseADB`, `ActionWaitADBAuth`, `ActionStartAOA`, `ActionPromptAOAOptIn`)

- [ ] **Step 1: Write failing MTP-safe `auto` policy test (`internal/transport/policy_test.go`)**

```go
func TestTransportPolicyNeverTriggersAOAWithoutOptIn(t *testing.T) {
    cfg := config.Default() // Preferred="auto", AOAAutoSwitch=false
    dev := ProbedDevice{Serial: "ANDROID_SERIAL_EXAMPLE", ADBState: "unauthorized", USBVid: 0x18d1}
    if got := SelectAction(cfg, dev); got != ActionPromptAOAOptIn {
        t.Fatalf("must protect MTP and never start AOA without opt-in, got %v", got)
    }
    cfg.Transport.AOAAutoSwitch = true
    if got := SelectAction(cfg, dev); got != ActionStartAOA {
        t.Fatalf("expected ActionStartAOA when opted in, got %v", got)
    }
}
```

- [ ] **Step 2: Run test to verify failure**

Run: `go test ./internal/transport/... -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/transport/policy.go`, `aoa_linux.go`, `aoa_stub.go`, and `AoaTransportHandler.kt`**
  - `aoa_linux.go`: cgo binding to `<libusb-1.0/libusb.h>` implementing `GET_PROTOCOL` (`51`), `SEND_STRING` (`52`: `"TetherX"`, `"TetherX Bridge"`, `"Open USB Tethering"`, `"1.0"`, `"https://github.com/tetherx/tetherx"`, serial), `START` (`53`), matching `0x18D1:0x2D00`–`0x2D05`, claiming interface 0, and streaming async 64 KiB bulk transfers.
  - `AoaTransportHandler.kt`: Opens `ParcelFileDescriptor` via `UsbManager.openAccessory`, adapts `FileInputStream`/`FileOutputStream` into `SessionEngine`.

- [ ] **Step 4: Run Go & Android tests + `-tags aoa` build and commit**

Run:
```bash
go test -race ./internal/transport/... -v
go build -tags aoa -o /tmp/tetherx-aoa ./cmd/tetherx
cd android && ./gradlew testDebugUnitTest assembleDebug
```
Expected: Both builds & test suites PASS.

```bash
git add internal/transport android/
git commit -m "feat(aoa): add libusb USB AOA transport, Android accessory handler, and MTP-safe policy"
```

---

### Task 11: Whole-System Verification, Benchmarks & Documentation

**Files:**
- Create: `scripts/bench.sh`
- Create: `README.md`

- [ ] **Step 1: Create `scripts/bench.sh` and `README.md`**
  - `scripts/bench.sh`: Measures HTTP download throughput (`curl` 50 MB loopback/LAN transfer over `tetherx0`/SOCKS5) and ICMP/TCP RTT across ADB and AOA transports, printing a clean comparison table.
  - `README.md`: Clear installation, quickstart (zero-privilege vs. `setup-linux`), CLI & Web UI (`127.0.0.1:17420`), split tunneling, and clean-room architecture summary.

- [ ] **Step 2: Run complete verification suite after final edits**

Run:
```bash
go test -race ./...
go test -tags aoa ./...
go vet ./...
cd android && ./gradlew testDebugUnitTest assembleDebug
adb -s ANDROID_SERIAL_EXAMPLE install -r android/app/build/outputs/apk/debug/app-debug.apk
bash scripts/bench.sh
```
Expected: Every test suite passes cleanly with zero race warnings, both pure-Go and `-tags aoa` binaries compile, Android APK builds/installs on `ANDROID_SERIAL_EXAMPLE`, and live benchmarks complete with measured throughput/RTT output.

- [ ] **Step 3: Final commit**

```bash
git add scripts/bench.sh README.md
git commit -m "docs: add TetherX README and live throughput/latency benchmark script"
```
