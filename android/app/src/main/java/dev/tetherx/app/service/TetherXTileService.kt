package dev.tetherx.app.service

import android.content.Intent
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import androidx.core.content.ContextCompat
import dev.tetherx.app.ui.transportBadgeLabel
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch

/**
 * Android Quick Settings tile for one-tap start/stop of TetherX sharing from the system shade.
 */
class TetherXTileService : TileService() {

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
            TetherXService.stateFlow.collect { state ->
                updateTile(state)
            }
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
        val running = TetherXService.stateFlow.value.running
        if (running) {
            val stopIntent = Intent(this, TetherXService::class.java)
                .setAction(TetherXService.ACTION_STOP)
            startService(stopIntent)
        } else {
            val startIntent = Intent(this, TetherXService::class.java)
                .setAction(TetherXService.ACTION_START)
            ContextCompat.startForegroundService(this, startIntent)
        }
    }

    private fun updateTile(state: ServiceState) {
        val tile = qsTile ?: return
        val (tileState, subtitleText) = computeTileSummary(
            running = state.running,
            connected = state.connected,
            transport = state.transport,
        )
        tile.state = tileState
        tile.label = "TetherX"
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            tile.subtitle = subtitleText
        }
        tile.updateTile()
    }

    companion object {
        internal fun computeTileSummary(
            running: Boolean,
            connected: Boolean,
            transport: String,
        ): Pair<Int, String> {
            return when {
                !running -> Tile.STATE_INACTIVE to "Off"
                connected -> {
                    val label = transportBadgeLabel(transport)
                    val prefix = if (label == "NONE") "Active" else label
                    Tile.STATE_ACTIVE to "$prefix • Connected"
                }
                else -> Tile.STATE_ACTIVE to "Waiting for PC"
            }
        }
    }
}
