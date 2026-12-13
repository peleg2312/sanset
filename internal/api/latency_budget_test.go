package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/aiguard"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func msOf(sp LayerSplit, key string) *float64 { return sp.layer(key).Ms }

// TestSplitLayers: the one formula. Measured layers are taken array, path,
// host, each trimmed to what is left; the rest is unexplained, never put on a
// layer; the owner is the largest, unexplained included.
func TestSplitLayers(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		in                             layerIn
		host, path, array, unexplained *float64
		owner                          string
		text                           string
		trimmed                        map[string]float64
		notMeasured                    []string
	}{
		{name: "array owns it", in: layerIn{VM: 5.3, Host: fp(0.2), Path: fp(1.0), Array: fp(4.1)},
			host: fp(0.2), path: fp(1.0), array: fp(4.1), unexplained: fp(0), owner: layerArray, text: "Layer at fault: array (4.1 of 5.3 ms)"},
		{name: "path owns it", in: layerIn{VM: 8, Host: fp(0.1), Path: fp(6.7), Array: fp(1.2)},
			host: fp(0.1), path: fp(6.7), array: fp(1.2), unexplained: fp(0), owner: layerPath, text: "Layer at fault: path (HBA, FI, fabric) (6.7 of 8.0 ms)"},
		{name: "host owns it", in: layerIn{VM: 7.9, Host: fp(5.2), Path: fp(0.3), Array: fp(0.7)},
			host: fp(5.2), path: fp(0.3), array: fp(0.7), unexplained: fp(1.7), owner: layerHost, text: "Layer at fault: ESXi host (5.2 of 7.9 ms)"},
		{name: "nothing measured on the host side: unexplained, not host", in: layerIn{VM: 10.4, Array: fp(0.8)},
			host: nil, path: nil, array: fp(0.8), unexplained: fp(9.6), owner: layerUnexplained, notMeasured: []string{layerPath, layerHost},
			text: "Layer at fault: not measured (9.6 of 10.4 ms unexplained; largest measured: array 0.8 ms)"},
		{name: "no array number", in: layerIn{VM: 6, Path: fp(0.5), Host: fp(0.1)},
			host: fp(0.1), path: fp(0.5), array: nil, unexplained: fp(5.4), owner: layerUnexplained, notMeasured: []string{layerArray}},
		{name: "measured parts exceed the VM: trimmed, array first", in: layerIn{VM: 5, Host: fp(1), Path: fp(2), Array: fp(4)},
			host: fp(0), path: fp(1), array: fp(4), unexplained: fp(0), owner: layerArray, trimmed: map[string]float64{layerPath: 1, layerHost: 1}},
		{name: "array above the VM (different averaging)", in: layerIn{VM: 3, Array: fp(3.6), Path: fp(0.2)},
			host: nil, path: fp(0), array: fp(3), unexplained: fp(0), owner: layerArray, trimmed: map[string]float64{layerArray: 0.6, layerPath: 0.2}},
		{name: "negative and NaN inputs", in: layerIn{VM: 4, Host: fp(-1), Array: fp(nan())},
			host: fp(0), path: nil, array: nil, unexplained: fp(4), owner: layerUnexplained},
		{name: "no VM latency", in: layerIn{VM: 0, Array: fp(2)}, array: fp(0), host: nil, path: nil, unexplained: fp(0), owner: "", text: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := splitLayers(tc.in)
			if len(sp.Layers) != 4 || sp.Layers[0].Key != layerHost || sp.Layers[3].Key != layerUnexplained {
				t.Fatalf("layers %+v", sp.Layers)
			}
			for _, c := range []struct {
				k    string
				want *float64
			}{{layerHost, tc.host}, {layerPath, tc.path}, {layerArray, tc.array}, {layerUnexplained, tc.unexplained}} {
				got := msOf(sp, c.k)
				if (got == nil) != (c.want == nil) || got != nil && *got != round2(*c.want) {
					t.Errorf("%s: %v, want %v", c.k, ptrStr(got), ptrStr(c.want))
				}
				if got == nil && !strings.HasPrefix(sp.layer(c.k).Source, "not measured") {
					t.Errorf("%s: no number but source %q", c.k, sp.layer(c.k).Source)
				}
			}
			if sp.Owner != tc.owner {
				t.Errorf("owner %q, want %q", sp.Owner, tc.owner)
			}
			if tc.text != "" && sp.Text != tc.text {
				t.Errorf("text %q, want %q", sp.Text, tc.text)
			}
			for k, w := range tc.trimmed {
				if got := sp.layer(k).Trimmed; got != w {
					t.Errorf("%s trimmed %.2f, want %.2f", k, got, w)
				}
			}
			if tc.notMeasured != nil && !slices.Equal(sp.NotMeasured, tc.notMeasured) {
				t.Errorf("not measured %v, want %v", sp.NotMeasured, tc.notMeasured)
			}
			// Never more than the VM's latency.
			var sum float64
			for _, l := range sp.Layers {
				if l.Ms != nil {
					sum += *l.Ms
				}
			}
			if sum > sp.TotalMs+0.02 {
				t.Errorf("layers add to %.2f over the VM's %.2f", sum, sp.TotalMs)
			}
		})
	}
}

func nan() float64 { return math.NaN() }

func ptrStr(p *float64) string {
	if p == nil {
		return "nil"
	}
	return num1(*p)
}

// TestBudgetBarSharesFormula: the diagnosis bar is the same split: no host
// slice without KAVG, the gap is its own "unexplained" slice, and a host
// cause marks it.
func TestBudgetBarSharesFormula(t *testing.T) {
	d := &Diagnosis{VM: DiagVM{WriteNow: fp(10)}, Hops: []DiagHop{
		{Key: "group", Items: []DiagItem{{Name: "SG", Checks: []Check{{Label: "Write response", Unit: "ms", Now: fp(2)}}}}},
	}}
	b := budget(d, &Verdict{Where: whereHost})
	if len(b) != 2 || b[0].Where != whereUnexplained || b[0].Ms != 8 || !b[0].Cause || b[1].Ms != 2 {
		t.Fatalf("bar %+v", b)
	}
	if shareOf(b, "host-guest", whereHost) != 8 || shareOf(b, "fab-crc", whereFabric) != 8 || shareOf(b, "pmax-group", whereArray) != 2 {
		t.Errorf("shares changed: %+v", b)
	}
	// With KAVG and SAN Analytics the bar has measured host and fabric slices.
	d.Hops = append(d.Hops,
		DiagHop{Key: "host-esx", Items: []DiagItem{{Name: "naa.1", Checks: []Check{{Label: "DAVG (device)", Now: fp(9)}, {Label: "KAVG (kernel)", Now: fp(6)}, {Label: "QAVG (queued)", Now: fp(5.5)}}}}},
		DiagHop{Key: "flows", Items: []DiagItem{{Name: "f", Checks: []Check{{Label: "Completion time (ECT)"}, {Label: "Of which in the array (DAL)"}, {Label: "Between host and array", Now: fp(1)}}}}})
	b = budget(d, &Verdict{Where: whereHost})
	var host, fab, un float64
	for _, s := range b {
		switch s.Where {
		case whereHost:
			host = s.Ms
			if !s.Cause {
				t.Errorf("host slice not marked: %+v", b)
			}
		case whereFabric:
			fab = s.Ms
		case whereUnexplained:
			un = s.Ms
		}
	}
	if host != 6 || fab != 1 || un != 1 {
		t.Errorf("bar %+v", b)
	}
	if l := diagLayers(d); l == nil || l.Owner != layerHost || *l.layer(layerHost).Ms != host {
		t.Errorf("layers %+v differ from the bar", l)
	}
}

func TestSplitHistory(t *testing.T) {
	times := []int64{0, 300, 600, 900}
	in := budgetInputs{
		vm:      map[int64]float64{0: 2, 300: 6, 600: 10, 900: 3},
		array:   map[int64]float64{0: 1, 300: 5, 600: 8, 900: 2},
		path:    map[int64]float64{300: 0.5, 600: 1},
		host:    map[int64]float64{0: 0.1, 300: 0.2, 600: 0.5, 900: 0.1},
		hostSrc: srcHostKAVG,
	}
	h := splitHistory(in, times)
	if h.Owner != layerArray || h.Worst == nil || h.WorstAt != 600 || h.Worst.TotalMs != 10 || h.Now == nil || h.Now.TotalMs != 3 {
		t.Fatalf("owner %q worst %+v at %d now %+v", h.Owner, h.Worst, h.WorstAt, h.Now)
	}
	path := h.Layers[1]
	if path.Key != layerPath || !path.Measured || path.Ms[0] != nil || path.Ms[2] == nil || *path.Ms[2] != 1 {
		t.Errorf("path %+v", path)
	}
	if !strings.HasPrefix(h.Text, "Layer at fault: array (4.0 of 5.2 ms)") {
		t.Errorf("text %q", h.Text)
	}
	// A step without VM latency has no layers.
	h = splitHistory(budgetInputs{vm: map[int64]float64{300: 4}}, times)
	if h.VM[0] != nil || h.Layers[3].Ms[0] != nil || h.Layers[3].Ms[1] == nil || *h.Layers[3].Ms[1] != 4 || h.Owner != layerUnexplained {
		t.Errorf("%+v", h)
	}
}

func TestIncidentLayersOf(t *testing.T) {
	arr := splitLayers(layerIn{VM: 5.3, Array: fp(4.1), Path: fp(0.5)})
	arr2 := splitLayers(layerIn{VM: 4, Array: fp(3.5)})
	fab := splitLayers(layerIn{VM: 6, Array: fp(1), Path: fp(4)})
	ok := splitLayers(layerIn{VM: 9, Array: fp(1)})
	out := incidentLayersOf(&IncidentLayers{VMs: []IncidentVMLayers{
		{VM: "vc1/a", Slow: true, Layers: &arr}, {VM: "vc1/b", Slow: true, Layers: &arr2}, {VM: "vc1/c", Slow: true, Layers: &fab},
		{VM: "vc1/d", Slow: false, Layers: &ok}, {VM: "vc1/e"}}})
	if out.Owner != layerPath || out.VM != "vc1/c" || out.Agree != 1 || out.Slow != 3 || out.Read != 4 {
		t.Errorf("%+v", out)
	}
	if out.Text != "Layer at fault: path (HBA, FI, fabric) (4.0 of 6.0 ms) on vc1/c (1 of 3 slow sample VMs agree)" {
		t.Errorf("text %q", out.Text)
	}
	out = incidentLayersOf(&IncidentLayers{VMs: []IncidentVMLayers{{VM: "vc1/d", Layers: &ok}}})
	if out.Owner != "" || !strings.Contains(out.Text, "None of the 1") {
		t.Errorf("%+v", out)
	}
}

// layerFamily: the layers a cause's place may own. Host and fabric causes
// may sit in "unexplained": the guest, and the HBA, FI and host link, are
// never measured on their own.
func layerFamily(code string) []string {
	switch code {
	case "na-network": // an ONTAP delay center: inside the LUN's own latency
		return []string{layerArray}
	case "fab-slow-drain-array": // the array's own latency counts the wait for write data held at its slow port
		return []string{layerPath, layerArray, layerUnexplained}
	case "host-queue-full": // the array refuses commands: they wait in the host, not in its service time
		return []string{layerHost, layerUnexplained}
	case "host-thinprov-space": // writes the full pool refuses are retried in the host, not in the array's service time
		return []string{layerHost, layerUnexplained}
	}
	switch whereOf(code) {
	case whereHost:
		return []string{layerHost, layerUnexplained}
	case whereFabric:
		return []string{layerPath, layerUnexplained}
	case whereSAN:
		return []string{layerPath, layerArray, layerUnexplained}
	}
	return []string{layerArray}
}

// TestDemoLatencyBudget: on the demo estate every diagnosis case's largest
// layer matches its cause family, Ask without a model names it with numbers
// the guard finds in the tool result, and the history endpoint agrees.
func TestDemoLatencyBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Events: demo.Events(e)}).Handler()
	byVM := map[string]string{}
	for _, sc := range e.Scenarios {
		byVM[sc.VM] = sc.Cause
		var raw json.RawMessage
		if code := get(t, h, "/api/vms/"+sc.VC+"/"+sc.VM+"/diagnosis", &raw); code != 200 {
			t.Fatalf("%s: %d", sc.VM, code)
		}
		var d Diagnosis
		json.Unmarshal(raw, &d)
		if d.Layers == nil {
			t.Errorf("%s: no layers", sc.VM)
			continue
		}
		if sc.Cause == "clean" {
			continue
		}
		fam := layerFamily(sc.Cause)
		if !slices.Contains(fam, d.Layers.Owner) {
			t.Errorf("%s (%s): layer at fault %q, want one of %v: %s", sc.VM, sc.Cause, d.Layers.Owner, fam, d.Layers.Text)
		}
		if d.Layers.Owner == layerUnexplained && whereOf(sc.Cause) == whereFabric &&
			!strings.Contains(d.Layers.layer(layerUnexplained).Source, "HBA, FI") {
			t.Errorf("%s: unexplained does not say it holds the HBA and FI: %q", sc.VM, d.Layers.layer(layerUnexplained).Source)
		}
		// Ask without a model: the line is there and every number is in the tool result.
		ans := explainPlain(&d)
		if !strings.Contains(ans, d.Layers.Text) {
			t.Errorf("%s: Ask answer lacks %q: %s", sc.VM, d.Layers.Text, ans)
		}
		if r := aiguard.CheckWith(d.Layers.Text, []string{string(raw)}, aiguard.Options{}); !r.OK() {
			t.Errorf("%s: guard: %+v", sc.VM, r.Unsupported)
		}
	}
	// History: the known causes own their range too.
	// The case VMs keep neutral names: find them by case (demo ScenarioVM).
	// fab-crc sits on the switch port facing a NetApp LIF (NPV: no host port
	// of its own), a path SAN Analytics does not see: unexplained, as the
	// slow-drain host's.
	for key, want := range map[string]string{"pmax-fe-director": layerArray, "fab-crc": layerUnexplained, "host-lun-qdepth": layerHost, "fab-slow-drain-host": layerUnexplained} {
		vc, vmName := e.ScenarioVM(key)
		var sc *demo.Scenario
		for i := range e.Scenarios {
			if e.Scenarios[i].VC == vc && e.Scenarios[i].VM == vmName {
				sc = &e.Scenarios[i]
			}
		}
		if sc == nil {
			t.Fatalf("no demo VM for %s", key)
		}
		var bh BudgetHistory
		if code := get(t, h, "/api/vms/"+sc.VC+"/"+sc.VM+"/budget?range=1h", &bh); code != 200 {
			t.Fatalf("%s budget: %d", vmName, code)
		}
		if bh.Now == nil || bh.Now.Owner != want || len(bh.Times) == 0 || len(bh.Layers) != 4 {
			t.Errorf("%s (%s): budget now %+v, want owner %s; notes %v", vmName, byVM[vmName], bh.Now, want, bh.Notes)
			continue
		}
		t.Logf("%s: %s; now %s", vmName, bh.Text, bh.Now.Text)
	}
}
