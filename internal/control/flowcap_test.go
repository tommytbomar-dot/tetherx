package control

import (
	"testing"

	"github.com/tetherx/tetherx/internal/netstack"
)

func TestTopFlowsCapsAndKeepsBusiest(t *testing.T) {
	var fl []netstack.FlowInfo
	for i := 0; i < 1000; i++ {
		fl = append(fl, netstack.FlowInfo{ID: uint64(i), RxBytes: uint64(i)})
	}
	got := topFlows(fl, 300)
	if len(got) != 300 || got[0].RxBytes != 999 || got[299].RxBytes != 700 {
		t.Fatalf("len=%d first=%d last=%d", len(got), got[0].RxBytes, got[len(got)-1].RxBytes)
	}
	if small := topFlows(fl[:5], 300); len(small) != 5 {
		t.Fatalf("small list changed: %d", len(small))
	}
}
