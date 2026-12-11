package dev.tetherx.app.data

import dev.tetherx.app.service.DeviceProfile

/**
 * Persistent storage for per-device settings ([DeviceProfile]), keyed by device IPv4 address.
 *
 * Contract:
 * - Implementations must be safe to call from any thread.
 * - [save] replaces any existing profile with the same [DeviceProfile.address].
 * - [remove] of an unknown address is a no-op.
 * - The service mirrors the loaded map into `ServiceState.deviceProfiles`.
 */
interface DeviceProfileStore {
    /** All saved profiles, keyed by address. Never throws; returns empty on corrupt storage. */
    fun load(): Map<String, DeviceProfile>

    /** Insert or replace the profile for `p.address`. */
    fun save(p: DeviceProfile)

    /** Delete the profile for [address], if any. */
    fun remove(address: String)
}
