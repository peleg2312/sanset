package probe

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

const volPath = "/univmax/rest/v1/systems/000197900123/volumes?select=id"

func stateOf(sts []FieldState, field string) FieldState {
	for _, s := range sts {
		if s.Field == field {
			return s
		}
	}
	return FieldState{Field: field, Status: "absent from list"}
}

func TestFieldWatch(t *testing.T) {
	src := config.Source{Type: config.TypeUnisphere, Name: "unis01", Unisphere: config.UnisphereOptions{Categories: []string{"FEPort"}}}
	dir := t.TempDir()
	w := NewFieldWatch(src, dir)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cycle := func(at time.Time, ok bool, rs ...httpx.Response) []FieldState {
		t.Helper()
		if !w.Begin(at) {
			t.Fatal("not begun")
		}
		for _, r := range rs {
			w.Observe(r)
		}
		return w.End(ok)
	}
	vol := func(body string, cut bool) httpx.Response {
		return httpx.Response{Path: volPath, Status: 200, Body: []byte(body), Truncated: cut}
	}
	fe := httpx.Response{Path: fePath, Status: 200, Body: []byte(`{"metric_instances":[{"id":"FA-1D:4","metrics":[{"timestamp":1,"PercentBusyPct":3}]}]}`)}

	// Volumes carry wwn (second spelling) and cap_gb; no storage group key.
	sts := cycle(t0, true, vol(`{"resultList":{"result":[{"id":"0001","identifier":"x","wwn":"600","cap_gb":5,"effective_used_capacity_gb":1}]}}`, false), fe)
	wwn := stateOf(sts, "systems/*/volumes: effective_wwn | wwn")
	if wwn.Status != Found || wwn.Used != "wwn" || !wwn.Alt {
		t.Errorf("wwn: %+v", wwn)
	}
	if s := stateOf(sts, "systems/*/volumes: storage_groups.id | storage_group_ids"); s.Status != Missing || len(s.Pages) == 0 {
		t.Errorf("sg: %+v", s)
	}
	if s := stateOf(sts, "FEPort PercentBusy"); s.Status != Missing {
		t.Errorf("PercentBusy: %+v", s)
	}
	if s := stateOf(sts, "symmetrix/*/srp: srpId"); s.Status != NotAsked {
		t.Errorf("srp not asked: %+v", s)
	}
	if s := stateOf(sts, "FEPort PercentBusy"); len(MainOf(s.Pages)) != 0 {
		t.Errorf("FEPort pages %v", s.Pages)
	}

	// Within the hour the call is not due: the client is told not to copy it.
	if !w.Begin(t0.Add(5 * time.Minute)) {
		t.Fatal("not begun")
	}
	if w.Wants(volPath) {
		t.Error("volumes wanted again within the hour")
	}
	w.End(true)

	// An hour later a cut answer without the key proves nothing: still missing
	// (from before), not replaced; a whole answer with it: found.
	sts = cycle(t0.Add(time.Hour), true, vol(`{"resultList":{"result":[{"id":"0001","storage_groups":[{"id":"sg1"}]}]}}`, false))
	if s := stateOf(sts, "systems/*/volumes: storage_groups.id | storage_group_ids"); s.Status != Found || s.Alt {
		t.Errorf("sg back: %+v", s)
	}
	if s := stateOf(sts, "systems/*/volumes: effective_wwn | wwn"); s.Status != Missing {
		t.Errorf("wwn gone: %+v", s)
	}
	sts = cycle(t0.Add(2*time.Hour), true, vol(`{"resultList":{"result":[{"id":"0001"`, true))
	if s := stateOf(sts, "systems/*/volumes: storage_groups.id | storage_group_ids"); s.Status != Found {
		t.Errorf("cut answer changed sg: %+v", s)
	}

	// A new watch reads the saved states.
	w2 := NewFieldWatch(src, dir)
	if s := stateOf(w2.States(), "systems/*/volumes: storage_groups.id | storage_group_ids"); s.Status != Found {
		t.Errorf("reloaded: %+v (%s)", s, filepath.Join(dir, "fields"))
	}
}

func TestFieldWatchMDSExact(t *testing.T) {
	w := NewFieldWatch(config.Source{Type: config.TypeMDS, Name: "mds-a1"}, "")
	w.Begin(time.Unix(0, 0))
	body := `{"ins_api":{"outputs":{"output":[{"input":"show interface transceiver details","code":"200","body":{"TABLE_interface":{"ROW_interface":[{"interface":"fc1/1","rx_pwr":"-3"}]}}}]}}}`
	w.Observe(httpx.Response{Path: "/ins", Status: 200, Body: []byte(body)})
	sts := w.End(true)
	if s := stateOf(sts, "mds:show interface: rx_bytes"); s.Status != NotAsked {
		t.Errorf("show interface fields asked by the transceiver answer: %+v", s)
	}
	if s := stateOf(sts, "mds:show interface transceiver details: ~(rxpwr|rxpower|rxoptical)"); s.Status != Found {
		t.Errorf("rx power: %+v", s)
	}
}

func TestPagesOf(t *testing.T) {
	for _, f := range append(FieldsFor(config.Source{Type: config.TypeUnisphere, Unisphere: config.UnisphereOptions{Categories: []string{"StorageGroup", "FEPort"}}}), KuparashitFields()...) {
		if len(PagesOf(f)) == 0 {
			t.Errorf("%s %s: no page", f.Source, f.label())
		}
	}
	sg := Field{Source: config.TypeUnisphere, Call: "performance-categories/StorageGroup", Keys: []string{"metric_instances.metrics.ReadResponseTime"}}
	if m := MainOf(PagesOf(sg)); len(m) == 0 || m[0] != PageVM {
		t.Errorf("StorageGroup ReadResponseTime main pages %v", m)
	}
	for _, typ := range []string{config.TypeAria, config.TypeMDS, config.TypePowerFlex, config.TypeUCS, config.TypeOCP, config.TypeVAST, config.TypeONTAPRest} {
		for _, f := range FieldsFor(config.Source{Type: typ}) {
			if len(PagesOf(f)) == 0 {
				t.Errorf("%s %s: no page", typ, f.label())
			}
		}
	}
}

// An older NX-OS refuses or reshapes the JSON of "show flogi database" and
// "show zoneset active"; the collector reads their printed text instead.
// The text answer (cli_show_ascii, body a string) supplied the fields: they
// are found, not "MDS answers lack show flogi database: port_name".
func TestFieldWatchMDSTextFallback(t *testing.T) {
	w := NewFieldWatch(config.Source{Type: config.TypeMDS, Name: "mds-b3"}, "")
	w.Begin(time.Unix(0, 0))
	// The JSON try answered 200 with other keys, then the printed form.
	js := `{"ins_api":{"outputs":{"output":[{"input":"show flogi database","code":"200","body":{"TABLE_flogi_entry":{"ROW_flogi_entry":[{"if":"fc1/1"}]}}}]}}}`
	txt := `{"ins_api":{"type":"cli_show_ascii","outputs":{"output":[` +
		`{"input":"show flogi database","code":"200","body":"fc1/1  10  0x010000  10:00:00:00:c9:00:00:01 20:00:00:00:c9:00:00:01\n"},` +
		`{"input":"show zoneset active","code":"200","body":"zoneset name zs1 vsan 10\n  zone name z1 vsan 10\n    pwwn 10:00:00:00:c9:00:00:01\n"}]}}}`
	w.Observe(httpx.Response{Path: "/ins", Status: 200, Body: []byte(js)})
	w.Observe(httpx.Response{Path: "/ins", Status: 200, Body: []byte(txt)})
	sts := w.End(true)
	for _, f := range []string{"mds:show flogi database: port_name", "mds:show flogi database: node_name", "mds:show zoneset active: zone_name", "mds:show zoneset active: ~wwn"} {
		if s := stateOf(sts, f); s.Status != Found {
			t.Errorf("%s: %+v", f, s)
		}
	}
	if s := stateOf(sts, "mds:show interface: rx_bytes"); s.Status != NotAsked {
		t.Errorf("unrelated command marked: %+v", s)
	}
	// A JSON switch that really lacks the key is still missing.
	w2 := NewFieldWatch(config.Source{Type: config.TypeMDS, Name: "mds-a1"}, "")
	w2.Begin(time.Unix(0, 0))
	w2.Observe(httpx.Response{Path: "/ins", Status: 200, Body: []byte(js)})
	if s := stateOf(w2.End(true), "mds:show flogi database: port_name"); s.Status != Missing {
		t.Errorf("JSON without the key: %+v", s)
	}
}
