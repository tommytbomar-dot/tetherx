package dev.tetherx.app.diag

/** Everything that goes into a shared report. Built off the main thread. */
data class ReportInput(
    val generatedAtMs: Long,
    val appVersion: String,
    val androidVersion: String,
    val device: String,
    val report: DoctorReport?,
    val exits: List<ExitRecord>,
    /** An exit record whose trace (already read from disk) should be included in full. */
    val focus: ExitRecord? = null,
    val focusTrace: String? = null,
    val logLines: List<String> = emptyList(),
    val persistedEvents: List<String> = emptyList(),
)

/**
 * Plain-text diagnostics report. Contains no Wi-Fi name or password, no device names and no
 * URLs; the whole text goes through [Redactor] last so any IP or MAC that slipped into a
 * detail line, log or trace is hashed.
 */
object ReportBuilder {

    fun build(input: ReportInput, redactor: Redactor): String {
        val sb = StringBuilder(16 * 1024)
        sb.append("TetherX diagnostics report\n")
        sb.append("Generated: ").append(DiagLog.formatTime(input.generatedAtMs)).append('\n')
        sb.append("App: ").append(input.appVersion).append(" · Android ").append(input.androidVersion)
            .append(" · ").append(input.device).append('\n')
        sb.append("Addresses are hashed (ip#…/mac#…); web addresses, Wi-Fi name/password and device names are left out.\n\n")

        sb.append(summary(input.report)).append('\n')

        val ctx = input.report?.context
        if (ctx != null) {
            sb.append("== Health ==\n")
            val t = ctx.threads
            sb.append("Threads: ").append(t.current).append(" (peak ").append(t.peak).append(", budget ").append(t.threshold)
            if (t.overCount > 0) sb.append(", over budget ").append(t.overCount).append("x, last ").append(DiagLog.formatTime(t.lastOverAtMs))
            sb.append(")\n")
            ctx.lastStall?.let { s ->
                sb.append("Last main-thread stall: ").append(s.durationMs).append(" ms at ").append(DiagLog.formatTime(s.atMs)).append('\n')
            }
            ctx.selfHeal?.let { h ->
                sb.append("Self-heal: ").append(DoctorChecks.selfHealLine(h))
                    .append(" (budget ").append(h.budgetUsed).append('/').append(h.budgetMax)
                    .append(", manual ").append(h.manualRepairs).append(")\n")
            }
            sb.append('\n')
        }

        sb.append("== Freezes and crashes (newest first) ==\n")
        if (input.exits.isEmpty()) sb.append("none recorded\n")
        input.exits.take(10).forEach { r ->
            sb.append(DiagLog.formatTime(r.timestampMs)).append("  ").append(r.reasonLabel)
                .append("  pss=").append(r.pssKb).append("KB rss=").append(r.rssKb).append("KB")
            if (r.stateSummary.isNotBlank()) sb.append("  state: ").append(r.stateSummary)
            sb.append('\n')
            if (r.description.isNotBlank()) sb.append("    ").append(r.description.take(300)).append('\n')
        }
        sb.append('\n')

        if (input.focus != null) {
            sb.append("== Trace for ").append(input.focus.reasonLabel).append(" at ")
                .append(DiagLog.formatTime(input.focus.timestampMs)).append(" ==\n")
            sb.append(input.focusTrace?.ifBlank { null } ?: "(no trace was saved for this event)").append("\n\n")
        }

        if (input.persistedEvents.isNotEmpty()) {
            sb.append("== Earlier warnings (kept across restarts) ==\n")
            input.persistedEvents.forEach { sb.append(it).append('\n') }
            sb.append('\n')
        }

        sb.append("== Recent log (this run, last ").append(input.logLines.size).append(" lines) ==\n")
        input.logLines.forEach { sb.append(it).append('\n') }
        return redactor.redact(sb.toString())
    }

    /** The Doctor rows as text; also the short body of the share intent. */
    fun summary(report: DoctorReport?): String {
        if (report == null) return "== Doctor ==\nnot run\n"
        val sb = StringBuilder()
        sb.append("== Doctor (").append(DiagLog.formatTime(report.startedAtMs)).append(") ==\n")
        report.rootCause?.let { sb.append("Root cause: ").append(it.id.title).append(" - ").append(it.cause).append('\n') }
        report.rows.forEach { r ->
            sb.append(symbol(r.status)).append(' ').append(r.id.ordinal + 1).append(". ").append(r.id.title)
                .append(": ").append(r.cause)
            if (r.code.isNotBlank()) sb.append(" [").append(r.code).append(']')
            sb.append('\n')
            if (r.nextStep.isNotBlank()) sb.append("     next: ").append(r.nextStep).append('\n')
            if (r.detail.isNotBlank()) sb.append("     ").append(r.detail).append('\n')
            r.clients.forEach { c ->
                // Address only; names are personal. The redactor hashes it.
                sb.append("     - ").append(c.address).append("  ").append(c.note)
                    .append("  conns=").append(c.activeConnections)
                    .append(" rx=").append(c.rxBytes).append(" tx=").append(c.txBytes)
                    .append(" seen=").append(DoctorChecks.fmtAgo(c.lastSeenAgoMs)).append(" ago")
                    .append(" blocked=").append(c.blockedRequests).append('\n')
            }
        }
        return sb.toString()
    }

    private fun symbol(s: CheckStatus) = when (s) {
        CheckStatus.OK -> "[ OK ]"
        CheckStatus.WARN -> "[WARN]"
        CheckStatus.FAIL -> "[FAIL]"
        CheckStatus.SKIPPED -> "[SKIP]"
        else -> "[ .. ]"
    }
}
