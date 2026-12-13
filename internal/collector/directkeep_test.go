package collector

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// A paused vcenter source's direct-*.json must leave (site 2026-12-13: a
// paused vCenter kept feeding the topology from its file on disk).
func TestDirectKeepDropsPausedVCenter(t *testing.T) {
	all := []config.Source{
		{Name: "vc-a", Type: config.TypeVCenter},
		{Name: "vc-b", Type: config.TypeVCenter, Disabled: true},
		{Name: "pm-1", Type: config.TypeUnisphere, Disabled: true},
	}
	keep := directKeep(sourceNames(all), all)
	if !keep["vc-a"] || keep["vc-b"] || !keep["pm-1"] {
		t.Fatalf("keep = %v, want vc-a and pm-1 only", keep)
	}
	if directKeep(nil, all) != nil {
		t.Fatal("nil names (not loaded yet) must stay nil: prune nothing")
	}
}
