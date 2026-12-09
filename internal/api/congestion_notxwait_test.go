package api

import (
	"fmt"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// A switch that reports load but no TxWait (NX-OS 8.2) is named: its
// "no congestion" is not measured.
func TestCongestionNoTxWait(t *testing.T) {
	ports := []topology.FabricPort{{Switch: "sw82", Port: "fc1/1"}, {Switch: "sw82", Port: "fc1/2"}, {Switch: "sw94", Port: "fc1/1"}, {Switch: "unread", Port: "fc1/1"}}
	c := congCounters{util: map[string]float64{"sw82/fc1/1": 0.2, "sw82/fc1/2": 0.1, "sw94/fc1/1": 0.3}, txw: map[string]float64{"sw94/fc1/1": 0}}
	out := classifyCongestion(ports, c, 1, 0.7, 0.9)
	if fmt.Sprint(out.NoTxWait) != "[sw82]" {
		t.Errorf("NoTxWait %v", out.NoTxWait)
	}
}
