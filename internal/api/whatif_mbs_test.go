package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// A new workload with few IOPS but large blocks (MB/s) fills a 16G front-end port the busy % never shows.
func TestWIFEMBRows(t *testing.T) {
	mk := func(speed string, base *howProf) map[string]*wiArrayData {
		a := &wiArrayData{allPorts: []topology.WIPort{{Port: "FA-1D:4", Speed: speed}}}
		if base != nil {
			a.portMBs = map[string]*howProf{"FA-1D:4": base}
		}
		return map[string]*wiArrayData{"A1": a}
	}
	fl := []wiFlow{{array: "A1", ports: []string{"FA-1D:4"}, mbs: flatProf(1000), sign: 1}}
	for _, c := range []struct {
		name, speed string
		base        *howProf
		state       string // "" = no row
		note        string // in NotCounted
	}{
		{"fits", "32G", flatProf(100), "ok", ""},
		{"fills a 16G port", "16G", flatProf(500), "bad", ""},
		{"speed unknown (auto)", "auto", flatProf(500), "", "port speed unknown"},
		{"no per-port history", "16G", nil, "", "no MB/s history"},
	} {
		rows, nc := wiFEMBRows(fl, mk(c.speed, c.base), map[string]string{"A1": "target"})
		switch {
		case c.state == "" && len(rows) != 0:
			t.Errorf("%s: want no row, got %+v", c.name, rows)
		case c.state != "" && (len(rows) != 1 || rows[0].State != c.state):
			t.Errorf("%s: want one %s row, got %+v", c.name, c.state, rows)
		}
		if c.note != "" && !strings.Contains(strings.Join(nc, "|"), c.note) {
			t.Errorf("%s: note %q missing in %v", c.name, c.note, nc)
		}
	}
}

func TestWIReplNote(t *testing.T) {
	loads := []WIObjectLoad{{WIObject: topology.WIObject{Kind: "navol", SVM: "s1", Name: "v1"}}}
	repl := &replSet{Items: []ReplItem{{Kind: "snapmirror", Object: "d1:v1_dst", Source: "s1:v1"}}}
	if n := wiReplNote(loads, nil, repl); !strings.Contains(n, "SnapMirror") || !strings.Contains(n, "not checked") {
		t.Errorf("snapmirror volume: %q", n)
	}
	if n := wiReplNote(loads, []WIRow{{Kind: "srdf"}}, nil); !strings.Contains(n, "SRDF") {
		t.Errorf("srdf: %q", n)
	}
	if n := wiReplNote(loads, nil, &replSet{}); n != "" {
		t.Errorf("not replicated: %q", n)
	}
}
