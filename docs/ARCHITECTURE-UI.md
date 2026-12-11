# TetherX Android: UI architecture and extension points

Source root: `android/app/src/main/java/dev/tetherx/app/`. Step 0 refactor: pure moves and additions, with no behavior change.

## Extension points

| Point | File | Contract |
|---|---|---|
| Theme | `ui/theme/Theme.kt` | `@Composable fun TetherXTheme(content)`; MainActivity wraps everything in it. |
| UI actions | `ui/TetherXActions.kt` | Every UI-to-app action. Implemented by `MainActivity`. Append new methods here; don't add lambdas. |
| Root / tabs | `ui/AppRoot.kt` | `AppRoot(state, readiness, actions, selectedMode, splitTunnelStore, currentPolicy)` and `enum MainTab`. |
| Status + Settings screens | `ui/status/StatusScreen.kt` | `DashboardScreen`, `SettingsInfoScreen` (internal) and their private cards. |
| Readiness | `ui/ReadinessState.kt` | Permission snapshot from `MainActivity.refreshReadiness()`. |
| Service state | `service/ServiceState.kt` | `ServiceState`, `DeviceProfile` (@Serializable), `SpeedSample`. |
| Service intents | `service/TetherXService.kt` companion + `onStartCommand` | See below. |
| Proxy policy | `net/ClientPolicy.kt` | `ClientPolicy` / `PolicyDecision`; `StandaloneProxyServer(policyProvider = ...)`, not consulted yet. |
| Persistence | `data/DeviceProfileStore.kt`, `data/UsageHistoryStore.kt` | Interfaces only; no implementation yet. |

## Contracts

### TetherXActions
```kotlin
interface TetherXActions {
    fun toggleService()
    fun toggleWireless(enabled: Boolean)
    fun toggleWifiDirectHotspot(enabled: Boolean)
    fun copyValue(label: String, value: String)
    fun selectMode(mode: String)
    fun requestVpnConsent()
    fun requestNotificationPermission()
    fun requestBatteryExemption()
    fun requestLocalNetworkPermission()
    fun requestWifiDirectPermission()
    fun openDeveloperOptions()
    fun policySaved(policy: SplitTunnelPolicy)
    fun setDeviceProfile(p: DeviceProfile)
    fun forgetDevice(address: String)
    fun setAdBlock(enabled: Boolean)
    fun pauseHotspot(paused: Boolean)
}
```
The last four send an intent only when the service is already running (`notifyServiceAction`).

### ServiceState: new fields (defaults are inert)
- `deviceProfiles: Map<String, DeviceProfile>` (key = device IPv4)
- `adBlockEnabled: Boolean`
- `adBlockedCount: Long`
- `speedHistory: List<SpeedSample>` (last `ServiceState.SPEED_HISTORY_SIZE` = 60 samples)
- `autoPauseReason: String?`
- `hotspotPaused: Boolean`

`DeviceProfile(address, name, kind, blocked, speedLimitKbps, dailyCapMb)`: 0 means unlimited.

`SpeedSample(atMs, rxMbps, txMbps)`.

State is written only inside `TetherXService` via `updateState {}` (CAS loop).

### Service intents
| Action | Extra | Stub handler | Current effect |
|---|---|---|---|
| `ACTION_SET_DEVICE_PROFILE` | `EXTRA_DEVICE_PROFILE_JSON` (use `TetherXService.encodeDeviceProfile`) | `onSetDeviceProfile(p)` | upsert `deviceProfiles[p.address]` |
| `ACTION_FORGET_DEVICE` | `EXTRA_ADDRESS` | `onForgetDevice(a)` | remove from `deviceProfiles` |
| `ACTION_SET_AD_BLOCK` | `EXTRA_ENABLED` | `onSetAdBlock(b)` | `adBlockEnabled = b` |
| `ACTION_PAUSE_HOTSPOT` | `EXTRA_ENABLED` | `onPauseHotspot(b)` | `hotspotPaused = b` |

All four return `START_STICKY` and never call `ensureRunningForeground` (same as `ACTION_STOP_WIFI_DIRECT`). Malformed JSON is ignored.

### ClientPolicy
`decide(clientIp, host)` returns `ALLOW` / `BLOCK_DEVICE` / `BLOCK_HOST` / `CAP_REACHED`.

`bytesPerSecondLimit(clientIp)` returns a value where 0 means unlimited.

Both have defaults, and `ClientPolicy.AllowAll` is the no-op. Calls come from proxy worker threads, so implementations must be thread-safe and cheap.

### Data stores
`DeviceProfileStore`:
- `load(): Map<String, DeviceProfile>`
- `save(p)`
- `remove(address)`

`UsageHistoryStore`:
- `record(address, rxDelta, txDelta, atMs)` takes deltas and is called from the 1 s ticker.
- `days(n): List<DailyUsage>` returns newest first.
- `flow: StateFlow<List<DailyUsage>>`

`DailyUsage(day "yyyy-MM-dd", address, rxBytes, txBytes)`.

## File ownership after Step 0
| Owner | Files |
|---|---|
| Design system | `ui/theme/*`, future `ui/components/*`, `res/values/*`, launcher icon |
| Status / home UI | `ui/status/*`, `ui/AppRoot.kt` (adding a tab is a one-line enum + `when` branch) |
| Devices / hotspot UX | `ui/HotspotCards.kt`, `ui/AddDeviceCard.kt`, new `ui/devices/*`, `data/DeviceProfileStore` impl |
| Proxy engine | `net/StandaloneProxyServer.kt`, `net/ClientPolicy.kt` impls, `data/UsageHistoryStore` impl |
| Service | `service/TetherXService.kt`, `service/ServiceState.kt` (others request fields via small PRs, adding them with defaults) |

Rules:
- Shared lists are append-only: `TetherXActions`, intent constants, `ServiceState` fields.
- `MainActivity.kt` changes only to implement new `TetherXActions` methods.
- New `ServiceState` fields always have defaults, because tests construct it with named args.
