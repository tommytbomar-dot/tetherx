# Changelog

## 1.3.0 (unreleased)

### Added
- **Keep the laptop awake** while a phone shares internet: `[power] keep_awake` (default on) holds a
  logind `sleep:idle` block inhibitor during a session and releases it ~2 min after the last one ends,
  or at once when the battery drops to `battery_floor_pct` (default 15) while discharging. Lid close and
  critical battery still suspend. The system service needs the PolicyKit rule
  `/etc/polkit-1/rules.d/49-tetherx.rules` (installed by `tetherx setup-linux` and `scripts/enable-boot.sh`).
- **Gateway hold-down**: routes and DNS stay up `hold_down_seconds` (default 90) after the last phone
  drops; new connections wait up to `hold_wait_seconds` (default 15) for a phone to come back.
- **Smarter bonding**: `bonding_mode = "auto"` (primary until saturated/unhealthy, then spill over),
  `"spread"` or `"off"`, with `bonding_sticky_minutes` (default 10) keeping a site on one phone.
  New `tetherx bond auto|spread|off|on|status`.
- **DNS cache tuning**: `[dns] cache_size`, `stale_max_age_seconds` (serve-stale, RFC 8767),
  `stale_client_timeout_ms`, `disable_prefetch`.
- `[control] socket_group` hands the control socket to another group.
- `tetherx doctor` checks the environment (Tetrd/gnirehtet conflicts, UFW, idle/lid suspend, battery,
  hotspot security/signal, MTU) and prints a fix for each; `--json` for scripts.
- `tetherx status` prints a readable summary (primary, each phone, bonding, routing, warnings).
- `scripts/build-release.sh`: daemon binary with version/build-time ldflags plus the Android APK.
- `packaging/linux/config.example.toml`: every config key with its default.

### Changed
- The CLI finds the daemon automatically: user socket, then system socket, then the Web API.
- `tetherx version` reads `internal/version` and shows git revision and build time (`-ldflags -X ...BuildTime=`).
- Wi-Fi phones reconnect as soon as the network changes or the laptop resumes, instead of on a timer.
- `scripts/enable-boot.sh` also installs the PolicyKit rule, warns about NetworkManager hotspots with
  `connection.autoconnect=no` (`--hotspot-autoconnect` fixes them) and can add you to the `tetherx`
  group (`--socket-group`). Safe to re-run.

### Fixed
- A NetworkManager hotspot with `connection.autoconnect=no` did not come back after suspend; setup now
  flags it (fix: `nmcli connection modify <hotspot> connection.autoconnect yes`).
