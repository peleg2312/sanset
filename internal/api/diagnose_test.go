package api

import "testing"

func TestHopWhyLead(t *testing.T) {
	busy := func(v float64, state string) []Check {
		return []Check{{Label: "Busy", Unit: "%", Now: &v, State: state}, {Label: "Queue depth used", Unit: "%", State: "nodata"}}
	}
	h := &DiagHop{Key: "fe", Items: []DiagItem{
		{Name: "FA-2D", Sub: "director, PMAX …0412", Checks: busy(89, "bad")},
		{Name: "FA-4D", Sub: "director, PMAX …0412", Checks: busy(91, "bad")},
		{Name: "FA-2D:4", Sub: "front-end port, PMAX …0412", Checks: busy(93, "bad")},
		{Name: "FA-4D:4", Sub: "front-end port, PMAX …0412", Checks: busy(85, "bad")},
		{Name: "FA-4D:5", Sub: "front-end port, PMAX …0412", Checks: busy(80, "bad")},
		{Name: "FA-4D:6", Sub: "front-end port, PMAX …0999", Checks: busy(99, "bad")}, // same name, another array
		{Name: "FA-1D:4", Sub: "front-end port, PMAX …0412", Checks: busy(10, "ok")},
	}}
	for _, c := range []struct {
		name string
		lead *DiagItem
		want string
	}{
		{"no lead: the worst finding", nil, "FA-4D:6: Busy 99% (+5 more)"},
		{"lead director: its busiest own port first", &h.Items[1], "FA-4D:4: Busy 85% (+5 more)"},
		{"another lead director: its own port", &h.Items[0], "FA-2D:4: Busy 93% (+5 more)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := hopWhy(h, c.lead); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	quiet := &DiagHop{Key: "fe", Items: []DiagItem{
		{Name: "FA-4D", Sub: "director, PMAX …0412", Checks: busy(91, "bad")},
		{Name: "FA-2D:4", Sub: "front-end port, PMAX …0412", Checks: busy(93, "bad")},
		{Name: "FA-4D:4", Sub: "front-end port, PMAX …0412", Checks: busy(20, "ok")},
	}}
	if got := hopWhy(quiet, &quiet.Items[0]); got != "FA-4D: Busy 91% (+1 more)" {
		t.Errorf("director with no busy port: %q", got)
	}
}

func TestOnDirector(t *testing.T) {
	dir := &DiagItem{Name: "FA-4D", Sub: "director, PMAX …0412"}
	for _, c := range []struct {
		item DiagItem
		want bool
	}{
		{DiagItem{Name: "FA-4D:4", Sub: "front-end port, PMAX …0412"}, true},
		{DiagItem{Name: "FA-4D:4", Sub: "front-end port, PMAX …0999"}, false},
		{DiagItem{Name: "FA-4DX:4", Sub: "front-end port, PMAX …0412"}, false},
		{DiagItem{Name: "FA-4D", Sub: "director, PMAX …0412"}, false},
	} {
		if got := onDirector(&c.item, dir); got != c.want {
			t.Errorf("%s %s: %v", c.item.Name, c.item.Sub, got)
		}
	}
}
