package dev.tetherx.app.service

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.os.BatteryManager
import android.os.Build
import android.os.PowerManager
import android.os.SystemClock
import android.telephony.CellIdentityLte
import android.telephony.CellIdentityNr
import android.telephony.CellInfo
import android.telephony.CellInfoLte
import android.telephony.CellInfoNr
import android.telephony.CellSignalStrengthLte
import android.telephony.CellSignalStrengthNr
import android.telephony.TelephonyManager
import dev.tetherx.app.proto.TxProto

/**
 * Signal coach collector: samples the phone's cellular radio quality and battery heat for
 * peer_stats. It is polled from the stats tick (only while a session is connected) and
 * refreshes at most every [REFRESH_MS], so the cost is one SignalStrength read, one cached
 * CellInfo read and one sticky battery intent per refresh. No listeners are registered.
 *
 * Permissions: signal levels (RSRP/RSRQ/SINR) come from TelephonyManager.getSignalStrength()
 * and need none; serving-cell identity (PCI, band, ARFCN, cell id) comes from getAllCellInfo()
 * and needs ACCESS_FINE_LOCATION. Without it the cell entry carries note
 * "no_location_permission" and the daemon still scores signal quality.
 */
class RadioStatsCollector(
    private val context: Context,
    private val clockMs: () -> Long = { SystemClock.elapsedRealtime() },
) {
    data class Snapshot(
        val cell: TxProto.CellStats? = null,
        val batteryTempC: Double? = null,
        val charging: Boolean? = null,
        val thermalStatus: Int? = null,
    )

    @Volatile private var cached: Snapshot? = null
    @Volatile private var cachedAtMs = 0L

    /** Latest snapshot, refreshed when older than [REFRESH_MS]. Never throws. */
    fun snapshot(): Snapshot {
        val now = clockMs()
        val c = cached
        if (c != null && now - cachedAtMs < REFRESH_MS) return c
        val fresh = runCatching { collect() }.getOrDefault(Snapshot())
        cached = fresh
        cachedAtMs = now
        return fresh
    }

    private fun collect(): Snapshot {
        val battery = runCatching {
            context.registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
        }.getOrNull()
        val temp = battery?.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, Int.MIN_VALUE)
        val plugged = battery?.getIntExtra(BatteryManager.EXTRA_PLUGGED, -1)
        val thermal = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            runCatching { context.getSystemService(PowerManager::class.java)?.currentThermalStatus }.getOrNull()
        } else {
            null
        }
        return Snapshot(
            cell = runCatching { readCell() }.getOrNull(),
            batteryTempC = temp?.let { RadioMapping.tenthsToCelsius(it) },
            charging = plugged?.takeIf { it >= 0 }?.let { it != 0 },
            thermalStatus = thermal?.takeIf { it in 0..6 },
        )
    }

    private fun readCell(): TxProto.CellStats? {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return null
        val tm = context.getSystemService(TelephonyManager::class.java) ?: return null
        val legs = tm.signalStrength?.cellSignalStrengths.orEmpty().mapNotNull { css ->
            when (css) {
                is CellSignalStrengthLte -> RadioMapping.Leg(
                    rat = "lte",
                    rsrp = css.rsrp,
                    rsrq = css.rsrq,
                    sinr = css.rssnr,
                    rssi = css.rssi,
                    level = css.level,
                )
                is CellSignalStrengthNr -> RadioMapping.Leg(
                    rat = "nr",
                    rsrp = css.ssRsrp,
                    rsrq = css.ssRsrq,
                    sinr = css.ssSinr,
                    level = css.level,
                )
                else -> null
            }
        }
        val hasLocation = context.checkSelfPermission(Manifest.permission.ACCESS_FINE_LOCATION) ==
            PackageManager.PERMISSION_GRANTED
        val serving = if (hasLocation) {
            runCatching { tm.allCellInfo.orEmpty().mapNotNull(::servingOf) }.getOrDefault(emptyList())
        } else {
            emptyList()
        }
        val carrier = runCatching { tm.networkOperatorName }.getOrNull()
        return RadioMapping.buildCellStats(legs, serving, carrier, hasLocation)
    }

    private fun servingOf(info: CellInfo): RadioMapping.Serving? {
        if (!info.isRegistered) return null
        return when (info) {
            is CellInfoLte -> {
                val id: CellIdentityLte = info.cellIdentity
                val bands = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) id.bands.toList() else emptyList()
                RadioMapping.Serving("lte", id.pci, id.earfcn, bands, id.ci.toLong())
            }
            is CellInfoNr -> {
                val id = info.cellIdentity as? CellIdentityNr ?: return null
                val bands = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) id.bands.toList() else emptyList()
                RadioMapping.Serving("nr", id.pci, id.nrarfcn, bands, id.nci)
            }
            else -> null
        }
    }

    companion object {
        const val REFRESH_MS = 15_000L
    }
}

/** Pure mapping from raw Android radio readings to the peer_stats cell entry (unit tested). */
object RadioMapping {
    /** Android's "value not available" marker (CellInfo.UNAVAILABLE). */
    const val UNAVAILABLE = Int.MAX_VALUE

    /** One SignalStrength leg (CellSignalStrengthLte / CellSignalStrengthNr), raw values. */
    data class Leg(
        val rat: String,
        val rsrp: Int = UNAVAILABLE,
        val rsrq: Int = UNAVAILABLE,
        val sinr: Int = UNAVAILABLE,
        val rssi: Int = UNAVAILABLE,
        val level: Int = 0,
    )

    /** A registered (serving) cell from getAllCellInfo(), raw values. */
    data class Serving(
        val rat: String,
        val pci: Int = UNAVAILABLE,
        val arfcn: Int = UNAVAILABLE,
        val bands: List<Int> = emptyList(),
        val cellId: Long = Long.MAX_VALUE,
    )

    /** Returns v when inside the documented range [lo, hi], else null (UNAVAILABLE, junk). */
    fun clean(v: Int, lo: Int, hi: Int): Int? = v.takeIf { it != UNAVAILABLE && it in lo..hi }

    /** BatteryManager.EXTRA_TEMPERATURE is tenths of a degree C. */
    fun tenthsToCelsius(tenths: Int): Double? =
        tenths.takeIf { it in -400..1000 }?.let { it / 10.0 }

    fun buildCellStats(
        legs: List<Leg>,
        serving: List<Serving>,
        carrier: String?,
        hasLocation: Boolean,
    ): TxProto.CellStats? {
        // Ranges per CellSignalStrengthLte / CellSignalStrengthNr docs.
        val lte = legs.firstOrNull { it.rat == "lte" && clean(it.rsrp, -140, -43) != null }
        val nr = legs.firstOrNull { it.rat == "nr" && clean(it.rsrp, -156, -31) != null }
        if (lte == null && nr == null && serving.isEmpty()) return null
        val rat = when {
            nr != null && lte == null -> "nr"
            lte != null -> "lte"
            else -> serving.first().rat
        }
        val nrState = when {
            nr != null && lte != null -> "nsa"
            nr != null -> "sa"
            else -> "none"
        }
        // Prefer the NR serving cell under SA, else the LTE (anchor) cell.
        val cell = serving.firstOrNull { it.rat == rat } ?: serving.firstOrNull()
        val band = cell?.bands?.firstOrNull { it > 0 }?.let { if (cell.rat == "nr") "n$it" else "b$it" }
        val maxPci = if (cell?.rat == "nr") 1007 else 503
        return TxProto.CellStats(
            rat = rat,
            nrState = nrState,
            carrier = carrier?.takeIf { it.isNotBlank() },
            level = (nr ?: lte)?.level?.takeIf { it in 0..4 },
            rsrp = lte?.let { clean(it.rsrp, -140, -43) },
            rsrq = lte?.let { clean(it.rsrq, -34, 3) },
            sinr = lte?.let { clean(it.sinr, -20, 30) },
            rssi = lte?.let { clean(it.rssi, -113, -51) },
            nrRsrp = nr?.let { clean(it.rsrp, -156, -31) },
            nrRsrq = nr?.let { clean(it.rsrq, -43, 20) },
            nrSinr = nr?.let { clean(it.sinr, -23, 40) },
            band = band,
            arfcn = cell?.arfcn?.let { clean(it, 0, 3_279_165) },
            pci = cell?.pci?.let { clean(it, 0, maxPci) },
            cellId = cell?.cellId?.takeIf { it in 0 until Long.MAX_VALUE && it != UNAVAILABLE.toLong() },
            note = if (hasLocation) null else "no_location_permission",
        )
    }
}
