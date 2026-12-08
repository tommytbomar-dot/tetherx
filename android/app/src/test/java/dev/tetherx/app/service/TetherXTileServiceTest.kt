package dev.tetherx.app.service

import android.service.quicksettings.Tile
import org.junit.Assert.assertEquals
import org.junit.Test

class TetherXTileServiceTest {

    @Test
    fun computeTileSummary_reflectsServiceStates() {
        assertEquals(
            Tile.STATE_INACTIVE to "Off",
            TetherXTileService.computeTileSummary(
                running = false,
                connected = false,
                transport = "none",
            ),
        )

        assertEquals(
            Tile.STATE_ACTIVE to "Waiting for PC",
            TetherXTileService.computeTileSummary(
                running = true,
                connected = false,
                transport = "none",
            ),
        )

        assertEquals(
            Tile.STATE_ACTIVE to "ADB • Connected",
            TetherXTileService.computeTileSummary(
                running = true,
                connected = true,
                transport = "adb",
            ),
        )

        assertEquals(
            Tile.STATE_ACTIVE to "WI-FI • Connected",
            TetherXTileService.computeTileSummary(
                running = true,
                connected = true,
                transport = "wifi",
            ),
        )
    }
}
