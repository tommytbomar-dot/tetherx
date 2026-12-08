package dev.tetherx.app.net

import android.content.Context
import android.content.SharedPreferences

enum class SplitTunnelMode {
    ALL,
    EXCLUDE_SELECTED,
    INCLUDE_SELECTED,
}

data class SplitTunnelPolicy(
    val mode: SplitTunnelMode = SplitTunnelMode.ALL,
    val packages: Set<String> = emptySet(),
)

/**
 * Persists per-app split-tunneling policy in [SharedPreferences].
 */
class SplitTunnelStore(
    private val prefs: SharedPreferences,
) {
    constructor(context: Context) : this(
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
    )

    companion object {
        const val PREFS_NAME = "tetherx_split_tunnel"
        const val KEY_MODE = "mode"
        const val KEY_PACKAGES = "packages"
    }

    fun loadPolicy(): SplitTunnelPolicy {
        val rawMode = prefs.getString(KEY_MODE, SplitTunnelMode.ALL.name)
        val mode = runCatching {
            SplitTunnelMode.valueOf(rawMode ?: SplitTunnelMode.ALL.name)
        }.getOrDefault(SplitTunnelMode.ALL)
        val rawPackages = prefs.getStringSet(KEY_PACKAGES, emptySet()).orEmpty()
        val normalized = rawPackages.asSequence()
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .toSet()
        return SplitTunnelPolicy(mode = mode, packages = normalized)
    }

    fun savePolicy(policy: SplitTunnelPolicy) {
        val normalized = policy.packages.asSequence()
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .toSet()
        prefs.edit()
            .putString(KEY_MODE, policy.mode.name)
            .putStringSet(KEY_PACKAGES, normalized)
            .apply()
    }

    fun registerChangeListener(listener: SharedPreferences.OnSharedPreferenceChangeListener) {
        prefs.registerOnSharedPreferenceChangeListener(listener)
    }

    fun unregisterChangeListener(listener: SharedPreferences.OnSharedPreferenceChangeListener) {
        prefs.unregisterOnSharedPreferenceChangeListener(listener)
    }
}
