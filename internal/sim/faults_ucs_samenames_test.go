package sim

import (
	"context"
	"testing"
	"time"
)

// ucs-same-names-sites: the second Central answers one domain named ucs-01,
// as the first does, and every series carries the source it came from.
func TestUCSSameNamesSites(t *testing.T) {
	e := New(Small, 1).with(FaultUCSSameNames)
	r1, err := ucsCollector(t, e).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	e2 := New(Small, 1).with(FaultUCSSameNames)
	col2 := ucsCollectorFor(t, e2.UCSCentral2())
	r2, err := col2.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.Changed) != 1 || r2.Changed[0].Domain != "ucs-01" || len(r2.Changed[0].VHBAs) == 0 {
		t.Fatalf("second Central: %d inventories, want one named ucs-01 with vHBAs", len(r2.Changed))
	}
	for _, s := range append(r1.State, r2.State...) {
		ok := false
		for _, l := range s.Labels {
			if l.Name == "source" && l.Value != "" {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("%s has no source label: %v", s.Name, s.Labels)
		}
	}
}
