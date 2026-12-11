package dev.tetherx.app.service

import android.annotation.SuppressLint
import android.app.PendingIntent
import android.content.Intent
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import android.util.Log
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch

/**
 * Quick Settings tile that turns the Wi-Fi Direct hotspot on/off.
 * Starting needs a foreground-service start; if the platform refuses it from the tile
 * (background-start restrictions), the tile opens MainActivity instead, which can start it.
 */
class HotspotTileService : TileService() {

    private var listenerScope: CoroutineScope? = null
    private var collectorJob: Job? = null

    override fun onStartListening() {
        super.onStartListening()
        collectorJob?.cancel()
        listenerScope?.cancel()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        listenerScope = scope
        updateTile(TetherXService.stateFlow.value)
        collectorJob = scope.launch {
            TetherXService.stateFlow
                .map { tileSummary(it) }
                .distinctUntilChanged()
                .collect { applyTile(it) }
        }
    }

    override fun onStopListening() {
        collectorJob?.cancel()
        collectorJob = null
        listenerScope?.cancel()
        listenerScope = null
        super.onStopListening()
    }

    override fun onClick() {
        super.onClick()
        val state = TetherXService.stateFlow.value
        val turningOn = !(state.running && state.wifiDirectHotspotEnabled)
        runCatching {
            if (turningOn) startHotspot() else stopHotspot()
        }.onFailure { runCatching { Log.w(TAG, "tile click failed", it) } }
    }

    private fun stopHotspot() {
        val intent = Intent(this, TetherXService::class.java).setAction(TetherXService.ACTION_STOP_WIFI_DIRECT)
        startService(intent)
    }

    private fun startHotspot() {
        val intent = Intent(this, TetherXService::class.java).setAction(TetherXService.ACTION_START_WIFI_DIRECT)
        try {
            ContextCompat.startForegroundService(this, intent)
        } catch (t: Throwable) {
            // ForegroundServiceStartNotAllowedException (API 31+) or IllegalStateException.
            runCatching { Log.w(TAG, "FGS start from tile refused; opening app", t) }
            openApp()
        }
    }

    @SuppressLint("StartActivityAndCollapseDeprecated")
    private fun openApp() {
        val launch = Intent().setClassName(this, MAIN_ACTIVITY_CLASS)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        if (Build.VERSION.SDK_INT >= 34) {
            val pi = PendingIntent.getActivity(this, 0, launch, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
            startActivityAndCollapse(pi)
        } else {
            @Suppress("DEPRECATION")
            startActivityAndCollapse(launch)
        }
    }

    private fun updateTile(state: ServiceState) = applyTile(tileSummary(state))

    private fun applyTile(summary: Pair<Int, String>) {
        val tile = qsTile ?: return
        runCatching {
            tile.state = summary.first
            tile.label = "Hotspot"
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) tile.subtitle = summary.second
            tile.updateTile()
        }
    }

    companion object {
        private const val TAG = "TetherX.HotspotTile"
        private const val MAIN_ACTIVITY_CLASS = "dev.tetherx.app.ui.MainActivity"

        internal fun tileSummary(state: ServiceState): Pair<Int, String> = when {
            !state.running || !state.wifiDirectHotspotEnabled -> Tile.STATE_INACTIVE to "Off"
            state.hotspotPaused -> Tile.STATE_ACTIVE to "Paused"
            !state.wifiDirectActive -> Tile.STATE_ACTIVE to "Starting…"
            else -> Tile.STATE_ACTIVE to NotificationBuilder.devicesLabel(state.wifiDirectClientCount)
        }
    }
}
