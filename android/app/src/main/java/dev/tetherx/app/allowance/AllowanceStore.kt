package dev.tetherx.app.allowance

import android.content.Context
import android.content.SharedPreferences
import dev.tetherx.app.data.AtomicJsonFile
import kotlinx.serialization.json.Json
import java.io.File

/**
 * Persistence for the allowance tracker, following the app's existing patterns:
 * - the plan (user settings) as JSON in SharedPreferences `tetherx_allowance` (like
 *   SplitTunnelStore / UiPrefs);
 * - the tracker state (ledger, fired alerts, resume, official count) in an atomically written
 *   JSON file `allowance_state.json` (like FileUsageHistoryStore).
 * Reads never throw: corrupt or missing data yields defaults. Disk access: call off the main thread.
 */
class AllowanceStore(private val prefs: SharedPreferences, stateFile: File) {

    constructor(context: Context) : this(
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
        File(context.applicationContext.filesDir, STATE_FILE),
    )

    private val file = AtomicJsonFile(stateFile)

    fun loadPlan(): AllowancePlan = decodePlan(runCatching { prefs.getString(KEY_PLAN, null) }.getOrNull())

    fun savePlan(plan: AllowancePlan) {
        runCatching { prefs.edit().putString(KEY_PLAN, encodePlan(plan)).apply() }
            .onFailure { AtomicJsonFile.logW("save allowance plan failed", it) }
    }

    fun loadSnapshot(): AllowanceSnapshot = decodeSnapshot(file.read())

    fun saveSnapshot(snapshot: AllowanceSnapshot): Boolean = file.write(encodeSnapshot(snapshot))

    companion object {
        const val PREFS_NAME = "tetherx_allowance"
        const val KEY_PLAN = "plan"
        const val STATE_FILE = "allowance_state.json"

        private val json = Json {
            ignoreUnknownKeys = true
            // An enum value from a newer version decodes to the field default instead of failing.
            coerceInputValues = true
        }

        fun encodePlan(plan: AllowancePlan): String = json.encodeToString(AllowancePlan.serializer(), plan)

        /** Defaults for null/blank/corrupt input. */
        fun decodePlan(text: String?): AllowancePlan {
            if (text.isNullOrBlank()) return AllowancePlan()
            return runCatching { json.decodeFromString(AllowancePlan.serializer(), text) }
                .getOrElse {
                    AtomicJsonFile.logW("corrupt allowance plan; using defaults", it)
                    AllowancePlan()
                }
        }

        fun encodeSnapshot(s: AllowanceSnapshot): String = json.encodeToString(AllowanceSnapshot.serializer(), s)

        fun decodeSnapshot(text: String?): AllowanceSnapshot {
            if (text.isNullOrBlank()) return AllowanceSnapshot()
            return runCatching { json.decodeFromString(AllowanceSnapshot.serializer(), text) }
                .getOrElse {
                    AtomicJsonFile.logW("corrupt allowance state; starting fresh", it)
                    AllowanceSnapshot()
                }
        }
    }
}
