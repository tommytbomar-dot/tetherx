package control

import (
	"sort"

	"github.com/tetherx/tetherx/internal/netstack"
)

// maxStatusFlows bounds the flows embedded in /api/status and /ws frames. A TV or
// browser opening thousands of short QUIC flows once made the status JSON 5 MB
// (over the CLI's read limit and heavy for the UI's polling).
const maxStatusFlows = 300

// topFlows returns at most n flows, busiest (rx+tx bytes) first.
func topFlows(flows []netstack.FlowInfo, n int) []netstack.FlowInfo {
	if len(flows) <= n {
		return flows
	}
	out := append([]netstack.FlowInfo(nil), flows...)
	sort.Slice(out, func(i, j int) bool {
		return out[i].RxBytes+out[i].TxBytes > out[j].RxBytes+out[j].TxBytes
	})
	return out[:n]
}
