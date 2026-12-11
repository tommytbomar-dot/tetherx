package dev.tetherx.app.client

/** Client mode phases. [FAILED] means "stopped because of [ClientSnapshot.detail]". */
enum class ClientPhase {
    STOPPED,
    CONNECTING,
    CONNECTED,
    HOST_UNREACHABLE,
    STOPPING,
    FAILED;

    /** The service is (or is about to be) holding the VPN. */
    val active: Boolean get() = this == CONNECTING || this == CONNECTED || this == HOST_UNREACHABLE

    companion object {
        fun fromName(name: String?): ClientPhase = entries.firstOrNull { it.name == name } ?: STOPPED
    }
}

/** What the service reports to the UI and the notification. */
data class ClientSnapshot(
    val phase: ClientPhase = ClientPhase.STOPPED,
    /** `host:port` of the session, empty when none. */
    val host: String = "",
    /** Why the last probe failed, or why the session stopped. */
    val detail: String? = null,
    /** Consecutive failed probes. */
    val attempt: Int = 0,
    /** Delay before the next probe while [ClientPhase.HOST_UNREACHABLE]. */
    val retryInMs: Long = 0L,
    /** TUN established and hev running. */
    val tunnelUp: Boolean = false,
)

/**
 * Client mode lifecycle. Pure and single-threaded: the service feeds it [Event]s on its
 * supervisor thread and executes the returned [Effect]s.
 *
 * The host is probed before the TUN goes up, so a device that is not on the host's network
 * keeps its own internet while it retries. Once the tunnel is up it stays up when the host
 * stops answering (status [ClientPhase.HOST_UNREACHABLE], probes back off), so apps fail
 * closed instead of leaking to another network, and hev is never restarted in-process.
 */
class ClientStateMachine(
    private val backoff: ClientBackoff = ClientBackoff(),
    private val healthyProbeIntervalMs: Long = HEALTHY_PROBE_INTERVAL_MS,
) {
    sealed interface Event {
        data class Start(val endpoint: HostEndpoint) : Event
        data object ProbeSucceeded : Event
        data class ProbeFailed(val reason: String) : Event
        data object TunnelStarted : Event

        /** Anything that ends the session with an error: bad input, no consent, tunnel failure, revoke. */
        data class Fail(val reason: String) : Event
        data object StopRequested : Event
        data object TeardownComplete : Event
    }

    sealed interface Effect {
        data class Probe(val delayMs: Long) : Effect
        data object StartTunnel : Effect

        /** Stop hev, close the TUN, leave the foreground and stop the service. */
        data object Teardown : Effect
    }

    var snapshot: ClientSnapshot = ClientSnapshot()
        private set

    var endpoint: HostEndpoint? = null
        private set

    fun handle(event: Event): List<Effect> {
        val s = snapshot
        return when (event) {
            is Event.Start -> when (s.phase) {
                ClientPhase.STOPPED, ClientPhase.FAILED -> {
                    endpoint = event.endpoint
                    snapshot = ClientSnapshot(phase = ClientPhase.CONNECTING, host = event.endpoint.display())
                    listOf(Effect.Probe(0L))
                }
                // Already running or closing: a duplicate Start changes nothing.
                else -> emptyList()
            }

            Event.ProbeSucceeded -> when (s.phase) {
                ClientPhase.CONNECTING, ClientPhase.HOST_UNREACHABLE, ClientPhase.CONNECTED ->
                    if (s.tunnelUp) {
                        snapshot = s.copy(phase = ClientPhase.CONNECTED, detail = null, attempt = 0, retryInMs = 0L)
                        listOf(Effect.Probe(healthyProbeIntervalMs))
                    } else {
                        snapshot = s.copy(phase = ClientPhase.CONNECTING, detail = null, attempt = 0, retryInMs = 0L)
                        listOf(Effect.StartTunnel)
                    }
                else -> emptyList()
            }

            is Event.ProbeFailed -> when (s.phase) {
                ClientPhase.CONNECTING, ClientPhase.HOST_UNREACHABLE, ClientPhase.CONNECTED -> {
                    val attempt = s.attempt + 1
                    val delay = backoff.delayMs(attempt)
                    snapshot = s.copy(
                        phase = ClientPhase.HOST_UNREACHABLE,
                        detail = event.reason,
                        attempt = attempt,
                        retryInMs = delay,
                    )
                    listOf(Effect.Probe(delay))
                }
                else -> emptyList()
            }

            Event.TunnelStarted -> when (s.phase) {
                ClientPhase.CONNECTING -> {
                    snapshot = s.copy(phase = ClientPhase.CONNECTED, tunnelUp = true, detail = null, attempt = 0, retryInMs = 0L)
                    listOf(Effect.Probe(healthyProbeIntervalMs))
                }
                else -> emptyList()
            }

            is Event.Fail -> when (s.phase) {
                ClientPhase.STOPPING -> emptyList()
                else -> {
                    snapshot = s.copy(phase = ClientPhase.STOPPING, detail = event.reason, retryInMs = 0L)
                    listOf(Effect.Teardown)
                }
            }

            Event.StopRequested -> when (s.phase) {
                ClientPhase.STOPPING -> emptyList()
                else -> {
                    snapshot = s.copy(phase = ClientPhase.STOPPING, detail = null, retryInMs = 0L)
                    listOf(Effect.Teardown)
                }
            }

            Event.TeardownComplete -> when (s.phase) {
                ClientPhase.STOPPING -> {
                    snapshot = s.copy(
                        phase = if (s.detail != null) ClientPhase.FAILED else ClientPhase.STOPPED,
                        tunnelUp = false,
                        attempt = 0,
                        retryInMs = 0L,
                    )
                    emptyList()
                }
                else -> emptyList()
            }
        }
    }

    companion object {
        /** How often a healthy session re-checks the host. */
        const val HEALTHY_PROBE_INTERVAL_MS = 15_000L
    }
}

/** User-facing text for a [ClientSnapshot], shared by the phone UI, the TV UI and the notification. */
object ClientStatusText {

    fun title(s: ClientSnapshot): String = when (s.phase) {
        ClientPhase.STOPPED, ClientPhase.FAILED -> "Stopped"
        ClientPhase.CONNECTING -> "Connecting"
        ClientPhase.CONNECTED -> "Connected"
        ClientPhase.HOST_UNREACHABLE -> "Host unreachable"
        ClientPhase.STOPPING -> "Stopping"
    }

    fun detail(s: ClientSnapshot): String {
        val host = s.host.ifBlank { "the host" }
        return when (s.phase) {
            ClientPhase.STOPPED -> "Not connected"
            ClientPhase.FAILED -> s.detail ?: "Stopped after an error"
            ClientPhase.CONNECTING -> if (s.tunnelUp) "Checking $host…" else "Reaching $host…"
            ClientPhase.CONNECTED -> "All traffic goes through $host"
            ClientPhase.HOST_UNREACHABLE -> buildString {
                append("Can't reach ").append(host)
                s.detail?.let { append(" (").append(it).append(')') }
                append(". Trying again in ").append(seconds(s.retryInMs)).append('.')
            }
            ClientPhase.STOPPING -> "Closing the tunnel…"
        }
    }

    fun notificationTitle(s: ClientSnapshot): String = "TetherX client: ${title(s).lowercase()}"

    fun notificationText(s: ClientSnapshot): String = when (s.phase) {
        ClientPhase.HOST_UNREACHABLE ->
            "Retrying ${s.host.ifBlank { "the host" }} in ${seconds(s.retryInMs)}" +
                if (s.tunnelUp) " • apps are paused until it answers" else ""
        else -> detail(s)
    }

    private fun seconds(ms: Long): String {
        val sec = ((ms + 999L) / 1000L).coerceAtLeast(1L)
        return "$sec s"
    }
}
