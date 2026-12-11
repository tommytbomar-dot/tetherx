package dev.tetherx.app.diag

/** Traffic-light state of one Doctor row. PENDING/RUNNING are "not decided yet". */
enum class CheckStatus {
    PENDING,
    RUNNING,
    OK,
    WARN,
    FAIL,
    SKIPPED,
    ;

    val done: Boolean get() = this != PENDING && this != RUNNING
}

/**
 * Doctor rows in dependency order: each hop depends on the ones above it, so the first red
 * row (once everything above it has finished) is the root cause.
 */
enum class CheckId(val title: String) {
    PHONE_DATA("Phone data"),
    SERVICE("TetherX service"),
    LINK("Link to your devices"),
    PROXY("Internet through TetherX"),
    DNS("Name lookup (DNS)"),
    IP_FAMILIES("IPv4 and IPv6"),
    CLIENTS("Connected devices"),
}

/** One-tap fixes. Every one of them is user-initiated; nothing here runs automatically. */
enum class FixAction(val label: String) {
    OPEN_INTERNET_SETTINGS("Mobile data settings"),
    ALLOW_BACKGROUND_DATA("Allow data"),
    OPEN_SIGN_IN("Open sign-in page"),
    START_SHARING("Start sharing"),
    BATTERY_EXEMPTION("Exempt"),
    TURN_ON_HOTSPOT("Turn on hotspot"),
    RESUME_HOTSPOT("Resume"),
    RECREATE_GROUP("Restart Wi-Fi Direct"),
    RESTART_PROXY("Restart proxy"),
    OPEN_DEVELOPER_OPTIONS("Developer options"),
    OPEN_NETWORK_SETTINGS("Network settings"),
    SHARE_REPORT("Share report"),
}

/** One hotspot guest in the per-client table. [address] is shown on the phone only; reports hash it. */
data class ClientRow(
    val address: String,
    val name: String,
    val activeConnections: Int,
    val rxBytes: Long,
    val txBytes: Long,
    val lastSeenAgoMs: Long,
    val blockedRequests: Long,
    val status: CheckStatus,
    val note: String,
)

/**
 * One Doctor row: [cause] is a one-line plain-English verdict, [nextStep] what the user should
 * do, [fix] an optional one-tap action, [code] a stable machine-readable reason (reports/tests).
 */
data class DoctorRow(
    val id: CheckId,
    val status: CheckStatus,
    val cause: String,
    val nextStep: String = "",
    val fix: FixAction? = null,
    val detail: String = "",
    val code: String = "",
    val clients: List<ClientRow> = emptyList(),
) {
    companion object {
        fun pending(id: CheckId) = DoctorRow(id, CheckStatus.PENDING, "Waiting…")
        fun running(id: CheckId) = DoctorRow(id, CheckStatus.RUNNING, "Checking…")
    }
}

/** Context captured with a run (shown under the rows and in shared reports). */
data class DoctorContext(
    val selfHeal: SelfHealStatus? = null,
    val threads: ThreadBudgetStatus = ThreadBudgetStatus(),
    val lastStall: StallEvent? = null,
)

data class DoctorReport(
    val rows: List<DoctorRow>,
    val startedAtMs: Long,
    val finishedAtMs: Long = 0L,
    val context: DoctorContext = DoctorContext(),
) {
    val running: Boolean get() = finishedAtMs == 0L

    /**
     * The first red row, but only once every row above it has finished; a later red row
     * isn't the root cause while an earlier hop is still being checked.
     */
    val rootCause: DoctorRow?
        get() {
            for (r in rows) {
                if (!r.status.done) return null
                if (r.status == CheckStatus.FAIL) return r
            }
            return null
        }

    val warnings: List<DoctorRow> get() = rows.filter { it.status == CheckStatus.WARN }

    fun row(id: CheckId): DoctorRow? = rows.firstOrNull { it.id == id }

    /** Replaces the row with the same id, keeping dependency order. */
    fun with(row: DoctorRow): DoctorReport = copy(rows = rows.map { if (it.id == row.id) row else it })

    /** Overall verdict for the summary card. */
    fun headline(): Pair<CheckStatus, String> {
        rootCause?.let { return CheckStatus.FAIL to "Problem found: ${it.id.title.lowercase()}" }
        if (running) return CheckStatus.RUNNING to "Checking each step…"
        val warn = warnings
        if (warn.isNotEmpty()) {
            return CheckStatus.WARN to if (warn.size == 1) "Working, with 1 warning" else "Working, with ${warn.size} warnings"
        }
        return CheckStatus.OK to "Everything looks good"
    }

    companion object {
        fun initial(nowMs: Long, context: DoctorContext = DoctorContext()) =
            DoctorReport(CheckId.entries.map { DoctorRow.pending(it) }, nowMs, 0L, context)
    }
}
