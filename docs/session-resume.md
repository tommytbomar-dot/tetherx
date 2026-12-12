# Session resume (TX v1 extension "resume")

Status: wire format, negotiation helper, replay and accounting core, and vault are
implemented and tested in Go (`internal/proto/resume.go`, `internal/session/resume.go`).
The replay and codec core is also in Kotlin (`android/.../proto/ResumeCore.kt`). Neither
side advertises the capability yet, so the wire is unchanged. See "Remaining work".

## Problem

Today any transport break (Wi-Fi drop, AP restart, suspend/resume, USB re-enumeration,
USB to Wi-Fi switch) closes the `Session`. Every forwarded TCP stream then fails: the
daemon's `failWaitersAndStreams`, and the phone's `ForwardProxyEngine.closeAll`. Goal:
streams survive an outage of up to N s (default 60) and can move to another transport
of the same phone.

## Prior art

- **QUIC connection migration** (RFC 9000 §9): connection IDs decouple the connection
  from the 4-tuple, and lost data is resent from per-stream offsets. We use per-stream
  byte offsets and a token that is not tied to the transport.
- **MPTCP** (RFC 8684): subflows join one connection by token (MP_JOIN), and data uses
  a connection-level sequence with DATA_ACK. Our token plus cumulative stream offsets
  give the same effect for one subflow at a time.
- **mosh / SSP**: state lives above a roaming datagram channel, so a client can
  disappear and come back. Here the parked state stays on both ends for the window.
- **Eternal TCP / resumable streams** (Zandy and Miller, "Reliable Network Connections",
  MobiCom 2002, "rocks"): each end keeps an in-flight buffer and exchanges
  bytes-received on reconnect, then resends the gap. Our RESUME frame does this.
- **WireGuard roaming**: the peer endpoint updates on the first authenticated packet,
  with no separate handshake. Here only an authenticated TX link (adb, or pinned TLS
  with client secret) can present a token.

## Negotiation (backward compatible)

- Capability string `"resume"` in the HELLO/HELLO_ACK `capabilities` list. Resume is
  active only if config enables it (`ResumeConfig.Enabled`, default on once shipped)
  AND both hellos list it (`session.NegotiateResume`). Old apps (Pixel's installed app,
  Galaxy 1.2.1) send `["forward","reverse","lan","ipv6"]`, so resume never activates
  with them.
- Verified tolerance: the Go `dispatchFrame` and `performHandshake` switches and the
  Kotlin `SessionEngine.dispatchFrame` `when` ignore unknown frame types. Go
  `json.Unmarshal` and Kotlin `Json{ignoreUnknownKeys=true}` ignore unknown hello keys.
  Even so, new frames are sent only after negotiation.

### New hello JSON fields (`proto.ResumeHello`, marshalled next to `HelloPayload`)

| field | type | meaning |
|---|---|---|
| `resume_token` | string (32 lowercase hex = 128-bit random) | HELLO: parked session the sender wants back. Daemon's HELLO_ACK: this session's token (the resumed one, or a fresh one) |
| `resumed` | bool | daemon HELLO_ACK: session resumes `resume_token` |
| `resume_window_ms` | int | how long the sender keeps parked state |

The daemon is the authority. The phone always sends HELLO first, so the daemon sees the
phone's HELLO (and any token) before it writes its HELLO_ACK, and decides there:
`vault.claim(token, bind)` hit means `resumed:true` with that token, else a freshly
minted token. The phone learns the outcome from the daemon's HELLO_ACK, which always
arrives before the daemon's RESUME frame (same FIFO ctrl queue). The token is bound to
the device identity (`bind`: the phone's stable id). A wrong binding or malformed token
claims nothing. A fresh (non-resumed) session from a device drops that device's parked
state (`vault.dropBound`).

### New frames

| type | name | stream id | payload |
|---|---|---|---|
| `0x25` | TCP_ACK | stream | `u64` cumulative bytes received on the stream |
| `0x52` | RESUME | 0 | `u8 version=1, u8 flags (bit0 FINAL), u16 count`, then count × `{u16 stream_id, u64 rx_bytes, u64 credit_issued, u8 flags (bit0 FIN_RECEIVED, bit1 FIN_SENT)}` |

RESUME is split into several frames above 13 796 entries. Only the last carries FINAL.
Golden bytes are pinned in Go `TestResumeGolden` and Kotlin `resumePayloadMatchesGoGolden`.
`TCP_DATA`, `TCP_WINDOW` and `TCP_CLOSE` are unchanged. Data frames carry no offsets:
continuity comes from the resume exchange (below).

## Per-stream state (`resumeStream` / `ResumeStream`)

- **Replay buffer**: sent bytes `[base, next)` not yet acknowledged.
- **Acknowledgement**: `base` advances on TCP_ACK (receiver sends it on receipt, every
  ≥64 KiB and on the keepalive tick) and on cumulative TCP_WINDOW credit. Credit is
  granted only for consumed bytes on both Go (`Read`) and Kotlin (`runTcpWriter`), so
  consumed ≤ received. In steady state the replay buffer holds about in-flight bytes
  plus 64 KiB. Without ACKs it holds at most the peer's window: 512 KiB daemon, 2 MiB phone.
- `rxTotal`, `creditIssued`, `creditGot`, `finSent`, `finReceived`.

## Lifecycle

1. **Link loss** (read/write error or dead-link timeout, but not explicit `Close`,
   `tetherx down` or ctx cancel): if resume was negotiated, the session parks its
   established streams in the vault under its token, instead of `forceClose`. Pending
   `OpenTCP` waiters still fail. The `Session` object closes exactly as today, so
   manager unregistration, failover and the redial logic in `commands.go` are untouched.
   While parked: stream `Read` blocks, and `Write` blocks before taking credit. So the
   host TCP and the phone's cellular sockets just see a zero window, and nothing new is
   buffered during the outage. The phone keeps its real sockets open.
2. **Reconnect** on any transport (adb, AOA or Wi-Fi; the serial may differ): the phone
   presents its token in HELLO, and the daemon claims it. The new `Session` adopts the
   parked streams under the same stream IDs before `readyCh` closes, so the allocator
   skips them. The stream's session pointer is swapped under the stream's send lock.
3. **Exchange**: each side sends RESUME with `state()` of every adopted stream. On the
   peer's entry, `resume()` returns the bytes to resend from the peer's `rx_bytes`
   (queued before any new data, under the send lock), the missing credit
   (`credit_issued - creditGot`, so lost TCP_WINDOW frames are restored and none is
   counted twice), and whether to resend FIN. A stream listed by only one side is reset
   (RST).
4. **Expiry** (window elapsed), **budget eviction**, or a **refused or unknown token**:
   parked streams are reset exactly as today (`onDrop`). Unknown or expired token means
   a normal new session.

## Bounds and failure modes

- **Replay gap** (peer needs bytes below `base` or beyond `next`): `ErrReplayGap`, and
  the stream is reset. Data is never guessed or patched, so corruption is impossible by
  construction (fuzzed cut points in Go and Kotlin tests).
- **Vault budget** (default 16 MiB daemon, 4 MiB suggested on the phone): parking evicts
  the oldest parked sessions first, and those streams reset. One session over budget is
  refused and reset.
- **Per-stream cap** (optional `replayCap`): append reports overflow, and the stream
  becomes non-resumable (reset on next park).
- **Phone app restarted, or daemon restarted**: no token match, so a fresh session.
  The other side's parked state is dropped by `dropBound` or by expiry. Host flows can
  stall up to N s in this case before resetting.
- **UDP flows, ICMP, IP packets**: not resumed (lossy by design; QUIC and RTP recover).

## Deploy order

Ship the daemon first (it accepts `"resume"` but nothing happens until a phone
advertises it), then the app. Either order is safe: each side activates only when both
advertise. Kill switch: `ResumeConfig.Enabled=false` (config key to add:
`network.session_resume`).

## Remaining work

1. **Go `Session` wiring** (`session.go`, small hooks; touches A09's hot paths):
   - advertise `CapResume` when `Options.Resume.Enabled`;
   - add `ResumeHello` in `performHandshake`/`buildHelloAck` with a manager-level vault;
   - give `tcpStream` a `*resumeStream` (`onSend` in `Write`, `onReceive` in `pushRX`,
     credit hooks in `queueWindowAck`/`addSendCredits`);
   - park in `failWaitersAndStreams`;
   - adopt and exchange RESUME after the handshake;
   - send TCP_ACK from the writer;
   - add an end-to-end two-`Session` `net.Pipe` cut test.
2. **Daemon config**: add a `network.session_resume` key (default true) and pass
   `bind = phone stable id`. The adb serial and Wi-Fi device id differ for one phone, so
   the app must also send its stable id in HELLO.
3. **Android**: keep `ForwardProxyEngine` alive across `SessionEngine` instances when
   resume is negotiated (`attachTransport` currently calls `closeAll`). Use a swappable
   `FrameSink`, `ResumeStream` per `TcpStream`, park in `onClosed`, block the reader
   while parked, add the RESUME/TCP_ACK dispatch, and advertise `"resume"`.
