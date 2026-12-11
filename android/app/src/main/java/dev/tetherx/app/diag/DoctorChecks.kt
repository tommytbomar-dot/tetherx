package dev.tetherx.app.diag

import dev.tetherx.app.service.ServiceState
import java.util.Locale

/** Why an active probe failed. */
enum class ProbeError { NO_NETWORK, DNS, TIMEOUT, CONNECT, TLS, INTERCEPTED, HTTP, BUSY, OTHER }

/** HTTPS fetch of a neutral endpoint through the phone's own outbound network. */
data class HttpsOutcome(
    val ok: Boolean,
    val code: Int = 0,
    val ms: Long = 0L,
    val error: ProbeError? = null,
    val endpoint: String = "",
)

/** Whether the hotspot proxy's listeners accept TCP on loopback. */
data class ListenerOutcome(val httpOk: Boolean, val socksOk: Boolean, val httpPort: Int, val socksPort: Int) {
    val ok: Boolean get() = httpOk && socksOk
}

data class DnsOutcome(
    val name: String,
    val ok: Boolean,
    val v4: Int = 0,
    val v6: Int = 0,
    val ms: Long = 0L,
    val error: ProbeError? = null,
    /** A public name resolved to a private/loopback address: likely interception. */
    val privateAnswer: Boolean = false,
)

data class FamilyOutcome(val ok: Boolean, val ms: Long = 0L, val error: ProbeError? = null)

/**
 * Pure Doctor check logic: inputs in, one [DoctorRow] out. No Android calls, so every
 * branch is unit-tested on the JVM.
 */
object DoctorChecks {

    const val HEARTBEAT_STALE_MS = 15_000L
    const val RECENT_STALL_MS = 15 * 60_000L
    private const val CLIENT_IDLE_MS = 2 * 60_000L

    // --- 1. Phone data -----------------------------------------------------------------------

    fun evaluatePhoneData(input: PhoneDataInputs): DoctorRow {
        val id = CheckId.PHONE_DATA
        if (!input.ready) {
            return DoctorRow(
                id, CheckStatus.WARN, "Couldn't read the phone's network status yet.",
                nextStep = "Run Doctor again in a few seconds.", code = "phone_unknown",
            )
        }
        val up = input.upstream()
        if (up == null) {
            return if (input.cellularRequired && input.default != null && !input.default.isVpn) {
                DoctorRow(
                    id, CheckStatus.FAIL,
                    "Mobile data is off or has no signal. Hotspot sharing uses mobile data, not Wi-Fi.",
                    nextStep = "Turn on Mobile data in Quick Settings.",
                    fix = FixAction.OPEN_INTERNET_SETTINGS, code = "no_cellular",
                    detail = "default: ${input.default.describe()}",
                )
            } else {
                DoctorRow(
                    id, CheckStatus.FAIL, "The phone has no internet connection right now.",
                    nextStep = "Turn on Mobile data and check that you have signal.",
                    fix = FixAction.OPEN_INTERNET_SETTINGS, code = "no_network",
                )
            }
        }
        val name = up.displayName
        return when {
            up.blocked -> DoctorRow(
                id, CheckStatus.FAIL,
                "Android is blocking TetherX from using $name (Data Saver or a background-data limit).",
                nextStep = "Allow unrestricted data for TetherX.",
                fix = FixAction.ALLOW_BACKGROUND_DATA, detail = up.describe(), code = "blocked",
            )
            up.captivePortal -> DoctorRow(
                id, CheckStatus.FAIL, "This network wants a sign-in page before it passes any data.",
                nextStep = "Open the sign-in page and log in.",
                fix = FixAction.OPEN_SIGN_IN, detail = up.describe(), code = "captive_portal",
            )
            !up.notSuspended -> DoctorRow(
                id, CheckStatus.FAIL,
                "The phone has signal, but the carrier isn't moving data right now (dead zone or tunnel).",
                nextStep = "Wait or move to better signal. TetherX picks up again by itself.",
                detail = up.describe(), code = "suspended",
            )
            !up.hasInternet -> DoctorRow(
                id, CheckStatus.FAIL, "The connected network doesn't offer internet access.",
                nextStep = "Turn on Mobile data.",
                fix = FixAction.OPEN_INTERNET_SETTINGS, detail = up.describe(), code = "no_internet_cap",
            )
            !up.validated -> DoctorRow(
                id, CheckStatus.WARN, "Android couldn't confirm that $name reaches the internet.",
                nextStep = "If pages don't load, turn Airplane mode on and off.",
                fix = FixAction.OPEN_INTERNET_SETTINGS, detail = up.describe(), code = "not_validated",
            )
            else -> DoctorRow(
                id, CheckStatus.OK,
                if (up.roaming) "${name.replaceFirstChar { it.uppercase() }} works (roaming)." else "${name.replaceFirstChar { it.uppercase() }} works; Android verified internet access.",
                detail = up.describe(), code = "ok",
            )
        }
    }

    // --- 2. Service --------------------------------------------------------------------------

    fun evaluateService(
        running: Boolean,
        heartbeatAgeMs: Long?,
        batteryExempt: Boolean,
        threads: ThreadBudgetStatus,
        lastStall: StallEvent?,
        nowMs: Long,
    ): DoctorRow {
        val id = CheckId.SERVICE
        if (!running) {
            return DoctorRow(
                id, CheckStatus.FAIL, "TetherX isn't sharing right now.",
                nextStep = "Tap Start sharing.", fix = FixAction.START_SHARING, code = "not_running",
            )
        }
        if (heartbeatAgeMs == null) {
            return DoctorRow(id, CheckStatus.WARN, "The sharing service is still starting.", nextStep = "Run Doctor again in a moment.", code = "starting")
        }
        if (heartbeatAgeMs > HEARTBEAT_STALE_MS) {
            return DoctorRow(
                id, CheckStatus.FAIL,
                "The sharing service stopped responding (no heartbeat for ${heartbeatAgeMs / 1000} s).",
                // Never advise stop/start here: that drops a working USB/PC session. A stall
                // usually clears by itself; the report captures it if it doesn't.
                nextStep = "Wait a few seconds and run Doctor again. If it stays red, share a report.",
                fix = FixAction.SHARE_REPORT, code = "heartbeat_stale",
            )
        }
        val detail = "heartbeat ${heartbeatAgeMs} ms ago · threads ${threads.current}"
        if (threads.current > threads.threshold) {
            return DoctorRow(
                id, CheckStatus.WARN,
                "TetherX is running ${fmtInt(threads.current)} threads (limit ${fmtInt(threads.threshold)}), usually from too many open connections.",
                nextStep = "If things feel slow, share a report.",
                fix = FixAction.SHARE_REPORT, detail = detail, code = "threads_high",
            )
        }
        if (lastStall != null && nowMs - lastStall.atMs in 0..RECENT_STALL_MS) {
            return DoctorRow(
                id, CheckStatus.WARN,
                "The app froze for ${fmtSeconds(lastStall.durationMs)} at ${fmtClock(lastStall.atMs)}.",
                nextStep = "Share a report so it can be fixed.",
                fix = FixAction.SHARE_REPORT, detail = detail, code = "recent_stall",
            )
        }
        if (!batteryExempt) {
            return DoctorRow(
                id, CheckStatus.WARN, "Battery optimization may pause sharing when the screen is off.",
                nextStep = "Exempt TetherX from battery optimization.",
                fix = FixAction.BATTERY_EXEMPTION, detail = detail, code = "battery_optimized",
            )
        }
        return DoctorRow(id, CheckStatus.OK, "The sharing service is running.", detail = detail, code = "ok")
    }

    // --- 3. Link -----------------------------------------------------------------------------

    fun evaluateLink(s: ServiceState): DoctorRow {
        val id = CheckId.LINK
        if (!s.running) {
            return DoctorRow(id, CheckStatus.SKIPPED, "Start sharing to check the link.", code = "skipped")
        }
        val transport = s.transport.lowercase(Locale.US)
        val usbSession = s.connected && (transport == "adb" || transport == "aoa")
        val sessionText = when {
            usbSession -> "Computer connected over USB (${transport.uppercase(Locale.US)}${rttText(s)})"
            s.connected -> "Computer connected over Wi-Fi${rttText(s)}"
            else -> null
        }
        val hotspot = s.wifiDirectHotspotEnabled
        if (!s.connected && !hotspot) {
            return if (s.wirelessEnabled) {
                DoctorRow(
                    id, CheckStatus.WARN, "The PC wireless bridge is waiting for your computer to pair.",
                    nextStep = "Enter the pairing code shown on Home in TetherX on your computer.", code = "wireless_waiting",
                )
            } else {
                DoctorRow(
                    id, CheckStatus.FAIL, "Nothing is linked: no computer on USB and the Wi-Fi Direct hotspot is off.",
                    nextStep = "Plug in USB with TetherX running on your computer (USB debugging on), or turn on the hotspot.",
                    fix = FixAction.TURN_ON_HOTSPOT, code = "no_link",
                )
            }
        }
        if (hotspot && !s.wifiDirectActive) {
            return DoctorRow(
                id, CheckStatus.FAIL,
                "The hotspot is on, but its Wi-Fi Direct network isn't up" + (s.wifiDirectError?.let { " ($it)" } ?: "") + ".",
                nextStep = "Make sure Wi-Fi is on, then restart Wi-Fi Direct.",
                fix = FixAction.RECREATE_GROUP, detail = sessionText.orEmpty(), code = "group_down",
            )
        }
        if (hotspot && s.hotspotPaused) {
            return DoctorRow(
                id, CheckStatus.WARN,
                "The hotspot is paused" + (s.autoPauseReason?.let { ": $it" } ?: "") + ".",
                nextStep = "Resume to let devices load pages again.",
                fix = FixAction.RESUME_HOTSPOT, detail = sessionText.orEmpty(), code = "hotspot_paused",
            )
        }
        val hotspotText = if (hotspot) {
            val n = s.wifiDirectClientCount
            "Wi-Fi Direct up · ${plural(n, "device")} joined"
        } else {
            null
        }
        if (hotspot && !s.connected && s.wifiDirectClientCount == 0) {
            return DoctorRow(
                id, CheckStatus.WARN, "The hotspot is up, but no device has joined yet.",
                nextStep = "On the other device, join the Wi-Fi network shown on Home.",
                detail = hotspotText.orEmpty(), code = "no_clients",
            )
        }
        return DoctorRow(
            id, CheckStatus.OK, listOfNotNull(sessionText, hotspotText).joinToString(" · ") + ".", code = "ok",
        )
    }

    // --- 4. Proxy end-to-end -----------------------------------------------------------------

    fun evaluateProxy(https: HttpsOutcome, listeners: ListenerOutcome?, selfHeal: SelfHealStatus?): DoctorRow {
        val id = CheckId.PROXY
        if (!https.ok) {
            val (status, cause, next) = when (https.error) {
                ProbeError.BUSY -> Triple(CheckStatus.WARN, "An earlier check is still running.", "Run Doctor again in a moment.")
                ProbeError.NO_NETWORK -> Triple(CheckStatus.FAIL, "There is no data network to send traffic through.", "Turn on Mobile data.")
                ProbeError.DNS -> Triple(CheckStatus.FAIL, "Couldn't look up the test site: DNS isn't answering.", "See the DNS check below.")
                ProbeError.TIMEOUT -> Triple(CheckStatus.FAIL, "The test page timed out over the phone's data connection.", "Signal may be too weak, or the carrier is holding back traffic. Try again with better signal.")
                ProbeError.TLS -> Triple(CheckStatus.FAIL, "A secure connection to the test site failed; the network may be intercepting traffic.", "Check for a sign-in page or a data plan limit.")
                ProbeError.INTERCEPTED -> Triple(CheckStatus.FAIL, "The network answered with a different page (sign-in or block page).", "Open a browser on the phone and finish any sign-in.")
                ProbeError.HTTP -> Triple(CheckStatus.FAIL, "The test site answered with an error (HTTP ${https.code}).", "Try again in a minute.")
                else -> Triple(CheckStatus.FAIL, "The phone couldn't reach the internet through its data connection.", "Turn Airplane mode on and off, then run Doctor again.")
            }
            return DoctorRow(
                id, status, cause, nextStep = next,
                fix = if (status == CheckStatus.FAIL && https.error == ProbeError.NO_NETWORK) FixAction.OPEN_INTERNET_SETTINGS else null,
                detail = https.endpoint, code = "upstream_" + (https.error ?: ProbeError.OTHER).name.lowercase(Locale.US),
            )
        }
        val okText = "Internet works through the phone (test page in ${https.ms} ms)."
        if (listeners != null && !listeners.ok) {
            val port = if (!listeners.httpOk) listeners.httpPort else listeners.socksPort
            val heal = selfHeal?.let { selfHealLine(it) }.orEmpty()
            return DoctorRow(
                id, CheckStatus.FAIL, "The hotspot proxy isn't accepting connections on port $port.",
                nextStep = "Restart the proxy; devices reconnect by themselves.",
                fix = FixAction.RESTART_PROXY,
                detail = listOf(okText, heal).filter { it.isNotBlank() }.joinToString(" "), code = "listener_down",
            )
        }
        val detail = buildList {
            if (https.endpoint.isNotBlank()) add(https.endpoint)
            if (listeners != null) add("proxy :${listeners.httpPort} / :${listeners.socksPort} accepting")
        }.joinToString(" · ")
        return DoctorRow(id, CheckStatus.OK, okText, detail = detail, code = "ok")
    }

    // --- 5. DNS ------------------------------------------------------------------------------

    fun evaluateDns(results: List<DnsOutcome>, privateDnsStrict: Boolean): DoctorRow {
        val id = CheckId.DNS
        if (results.isEmpty() || results.all { it.error == ProbeError.BUSY }) {
            return DoctorRow(id, CheckStatus.WARN, "An earlier check is still running.", nextStep = "Run Doctor again in a moment.", code = "busy")
        }
        if (results.all { it.error == ProbeError.NO_NETWORK }) {
            return DoctorRow(id, CheckStatus.FAIL, "There is no data network to look names up on.", nextStep = "Turn on Mobile data.", code = "no_network")
        }
        val ok = results.filter { it.ok }
        val detail = results.joinToString(" · ") { r ->
            if (r.ok) "${r.name}: ${r.v4}×v4 ${r.v6}×v6 ${r.ms} ms" else "${r.name}: ${(r.error ?: ProbeError.OTHER).name.lowercase(Locale.US)}"
        }
        val privateHint = if (privateDnsStrict) {
            "Private DNS is set to a custom provider; set it to Automatic in Settings > Network > Private DNS."
        } else {
            "Turn Airplane mode on and off; if it keeps failing, set Private DNS to Automatic."
        }
        return when {
            ok.isEmpty() -> DoctorRow(
                id, CheckStatus.FAIL, "Names don't resolve: the phone's DNS isn't answering.",
                nextStep = privateHint, fix = FixAction.OPEN_NETWORK_SETTINGS, detail = detail, code = "dns_down",
            )
            ok.any { it.privateAnswer } -> DoctorRow(
                id, CheckStatus.WARN, "DNS returned a local address for a public site; the network may be intercepting lookups.",
                nextStep = "Check for a sign-in page or a carrier block.", detail = detail, code = "dns_private_answer",
            )
            ok.size < results.size -> DoctorRow(
                id, CheckStatus.WARN, "Some names didn't resolve (${ok.size} of ${results.size}).",
                nextStep = privateHint, detail = detail, code = "dns_partial",
            )
            else -> DoctorRow(
                id, CheckStatus.OK, "Names resolve (${ok.size} of ${results.size}, ${ok.maxOf { it.ms }} ms).",
                detail = detail, code = "ok",
            )
        }
    }

    // --- 6. IPv4 vs IPv6 ---------------------------------------------------------------------

    fun evaluateIpFamilies(v4: FamilyOutcome, v6: FamilyOutcome, link: LinkInfo?): DoctorRow {
        val id = CheckId.IP_FAMILIES
        if (v4.error == ProbeError.BUSY || v6.error == ProbeError.BUSY) {
            return DoctorRow(id, CheckStatus.WARN, "An earlier check is still running.", nextStep = "Run Doctor again in a moment.", code = "busy")
        }
        if (v4.error == ProbeError.NO_NETWORK && v6.error == ProbeError.NO_NETWORK) {
            return DoctorRow(id, CheckStatus.FAIL, "There is no data network to test.", nextStep = "Turn on Mobile data.", code = "no_network")
        }
        val xlat = link?.nat64 == true
        val detail = listOfNotNull(
            "IPv4 ${if (v4.ok) "${v4.ms} ms" else "failed"}",
            "IPv6 ${if (v6.ok) "${v6.ms} ms" else "failed"}",
            "carrier is IPv6-only (464XLAT)".takeIf { xlat },
        ).joinToString(" · ")
        return when {
            v4.ok && v6.ok -> DoctorRow(id, CheckStatus.OK, "IPv4 and IPv6 both work.", detail = detail, code = "ok")
            v4.ok && link != null && !link.hasGlobalIpv6 -> DoctorRow(
                id, CheckStatus.OK, "IPv4 works; the carrier gives this phone no IPv6 (that's normal).", detail = detail, code = "ipv4_only",
            )
            v4.ok -> DoctorRow(
                id, CheckStatus.WARN, "IPv6 is broken; apps fall back to IPv4, which can make the first load slower.",
                nextStep = "Turn Airplane mode on and off. If it persists, it's on the carrier's side.", detail = detail, code = "ipv6_broken",
            )
            v6.ok -> DoctorRow(
                id, CheckStatus.WARN,
                if (xlat) "IPv4 isn't working: the carrier's IPv4-over-IPv6 translation (464XLAT) looks broken. IPv6 sites still load."
                else "IPv4 isn't working; only IPv6 sites will load.",
                nextStep = "Turn Airplane mode on and off. If it persists, contact your carrier.", detail = detail, code = "ipv4_broken",
            )
            else -> DoctorRow(
                id, CheckStatus.FAIL, "Neither IPv4 nor IPv6 test servers answered.",
                nextStep = "Check signal and your data plan.", detail = detail, code = "both_broken",
            )
        }
    }

    // --- 7. Per-client table -----------------------------------------------------------------

    fun evaluateClients(s: ServiceState, nowMs: Long): DoctorRow {
        val id = CheckId.CLIENTS
        if (!s.running || !s.wifiDirectHotspotEnabled) {
            return DoctorRow(id, CheckStatus.SKIPPED, "The hotspot is off, so there are no guest devices to check.", code = "skipped")
        }
        val rows = s.wifiDirectDevices.map { c ->
            val profile = s.deviceProfiles[c.address]
            val ago = (nowMs - c.lastSeenMs).coerceAtLeast(0L)
            val (st, note) = when {
                profile?.blocked == true -> CheckStatus.WARN to "Blocked by you"
                s.hotspotPaused -> CheckStatus.WARN to "Hotspot paused"
                c.activeConnections > 0 -> CheckStatus.OK to "Active"
                ago <= CLIENT_IDLE_MS -> CheckStatus.OK to "Idle"
                else -> CheckStatus.WARN to "Not seen for ${fmtAgo(ago)}"
            }
            ClientRow(
                address = c.address,
                name = profile?.name.orEmpty(),
                activeConnections = c.activeConnections,
                rxBytes = c.rxBytes,
                txBytes = c.txBytes,
                lastSeenAgoMs = ago,
                blockedRequests = c.blockedHosts,
                status = st,
                note = note,
            )
        }
        val joined = s.wifiDirectClientCount
        return when {
            joined > 0 && rows.isEmpty() -> DoctorRow(
                id, CheckStatus.WARN, "${plural(joined, "device")} joined Wi-Fi Direct but none has used the proxy yet.",
                nextStep = "On each device set the Wi-Fi proxy to Auto with the PAC address shown on Home (or Manual ${s.wifiDirectHost.ifBlank { "192.168.49.1" }}:${s.wifiDirectHttpProxyPort}).",
                code = "joined_not_using",
            )
            rows.isEmpty() -> DoctorRow(id, CheckStatus.OK, "No guest devices yet.", code = "none")
            else -> {
                val active = rows.count { it.status == CheckStatus.OK }
                DoctorRow(
                    id, if (rows.any { it.status == CheckStatus.WARN }) CheckStatus.WARN else CheckStatus.OK,
                    "${plural(rows.size, "device")} used the hotspot; $active active or idle.",
                    clients = rows, code = "ok",
                )
            }
        }
    }

    // --- Cross-row rules ---------------------------------------------------------------------

    /**
     * Rules that need more than one row. If Android couldn't validate the upstream (yellow) and
     * our own fetch also failed for network reasons, the phone's data really is down: promote
     * row 1 to red so it, not a later symptom, is the root cause.
     */
    fun reconcile(rows: List<DoctorRow>): List<DoctorRow> {
        val phone = rows.firstOrNull { it.id == CheckId.PHONE_DATA } ?: return rows
        val proxy = rows.firstOrNull { it.id == CheckId.PROXY } ?: return rows
        val upstreamFailed = proxy.status == CheckStatus.FAIL && proxy.code.startsWith("upstream_")
        if (phone.status == CheckStatus.WARN && phone.code == "not_validated" && upstreamFailed) {
            val promoted = phone.copy(
                status = CheckStatus.FAIL,
                cause = "The phone's data connection isn't reaching the internet (Android's check and TetherX's test both failed).",
                code = "not_validated_confirmed",
            )
            return rows.map { if (it.id == CheckId.PHONE_DATA) promoted else it }
        }
        return rows
    }

    fun selfHealLine(s: SelfHealStatus): String = when {
        s.pausedUntilMs > 0L -> "Auto-repair paused until ${fmtClock(s.pausedUntilMs)} after ${s.budgetUsed} repairs in 10 min."
        s.proxyRestarts + s.groupRecreates == 0 -> "Auto-repair is on; nothing needed fixing."
        else -> "Auto-repair: ${plural(s.proxyRestarts, "proxy restart")}, ${plural(s.groupRecreates, "Wi-Fi Direct restart")}" +
            (if (s.lastActionAtMs > 0L) ", last at ${fmtClock(s.lastActionAtMs)}." else ".")
    }

    // --- formatting helpers ------------------------------------------------------------------

    private fun rttText(s: ServiceState): String = if (s.rttMs > 0.0) ", ${s.rttMs.toInt()} ms" else ""

    fun plural(n: Int, noun: String): String = if (n == 1) "1 $noun" else "$n ${noun}s"

    fun fmtInt(n: Int): String = String.format(Locale.US, "%,d", n)

    fun fmtSeconds(ms: Long): String = String.format(Locale.US, "%.1f s", ms / 1000.0)

    fun fmtClock(epochMs: Long): String {
        val cal = java.util.Calendar.getInstance()
        cal.timeInMillis = epochMs
        return String.format(Locale.US, "%02d:%02d", cal.get(java.util.Calendar.HOUR_OF_DAY), cal.get(java.util.Calendar.MINUTE))
    }

    fun fmtAgo(ms: Long): String = when {
        ms < 60_000L -> "${ms / 1000} s"
        ms < 3_600_000L -> "${ms / 60_000L} min"
        else -> "${ms / 3_600_000L} h"
    }
}
