package wireless

// kickCh carries "look for paired phones now" requests to the daemon (one consumer).
// It holds one pending request; more kicks before the daemon reads it coalesce.
var kickCh = make(chan string, 1)

// Kick asks the daemon to reset its Wi-Fi reconnect backoff and probe every paired,
// disconnected phone right away. Call it whenever the network was likely just
// restored (resume from suspend, hotspot restarted). It never blocks.
func Kick(reason string) {
	select {
	case kickCh <- reason:
	default:
	}
}

// Kicks delivers the reasons passed to Kick.
func Kicks() <-chan string { return kickCh }

// NetEventKind says what changed on the host network.
type NetEventKind int

const (
	// NetLinkUp: an interface came up (administratively up and running).
	NetLinkUp NetEventKind = iota + 1
	// NetAddrAdded: an IPv4 address was added to an interface (e.g. the hotspot's 10.42.0.1/24).
	NetAddrAdded
	// NetNeighAppeared: a neighbor (ARP) entry became valid, e.g. a phone that just
	// joined the hotspot and took a DHCP lease.
	NetNeighAppeared
	// NetLinkGone: an interface went down or was removed (hard: its stations are gone).
	NetLinkGone
	// NetAddrRemoved: an IPv4 address was removed from an interface (hotspot torn down).
	NetAddrRemoved
	// NetNeighFailed: ARP resolution for a neighbor failed (it stopped answering).
	NetNeighFailed
)

// NetEvent is one host network change seen by WatchNetwork.
type NetEvent struct {
	Kind   NetEventKind
	Ifname string
	Addr   string // IPv4 address (NetAddrAdded/Removed, NetNeighAppeared/Failed)
	MAC    string // link-layer address (NetNeighAppeared)
}
