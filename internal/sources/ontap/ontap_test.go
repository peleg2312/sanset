package ontap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// fakeVM answers the four reads like VictoriaMetrics with Harvest's labels.
type fakeVM struct {
	answers map[string][]metrics.Series
	recent  map[string][]metrics.Series // the [2h] label reads; nil = same as answers
	asked   []string
}

func (f *fakeVM) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	f.asked = append(f.asked, q)
	if f.recent != nil && strings.Contains(q, "[2h]") {
		for k, v := range f.recent {
			if strings.Contains(q, "("+k+"[") || strings.Contains(q, `"`+k+`|`) {
				return v, nil
			}
		}
		return nil, nil
	}
	for k, v := range f.answers {
		if strings.Contains(q, "("+k+"[") || strings.Contains(q, `"`+k+`|`) {
			return v, nil
		}
	}
	return nil, nil
}

func ser(v float64, kv ...string) metrics.Series {
	l := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return metrics.Series{Labels: l, Points: [][2]float64{{0, v}}}
}

func TestFromHarvest(t *testing.T) {
	vm := &fakeVM{answers: map[string][]metrics.Series{
		"lun_labels": {
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "volume", "vol_esx_01", "lun", "lun_db01", "node", "ntap-11-01", "serial_hex", "38304B733030313530303030"),
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "volume", "vol_esx_01", "lun", "lun_db01", "node", "ntap-11-01", "serial_hex", "38304B733030313530303030"), // twice: kept once
			ser(1, "cluster", "", "lun", "orphan"), // no cluster: dropped
		},
		"lun_size": {ser(1<<40, "cluster", "ntap-11", "svm", "svm_san1", "volume", "vol_esx_01", "lun", "lun_db01")},
		"volume_labels": {
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "volume", "vol_esx_01", "aggr", "aggr1_01", "node", "ntap-11-01", "type", "rw"),
			ser(1, "cluster", "ntap-02", "svm", "svm_nas", "volume", "vol_home", "type", "rw"),
		},
		"volume_size": {ser(2<<40, "cluster", "ntap-11", "svm", "svm_san1", "volume", "vol_esx_01")},
		"fc_lif_labels": {
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "lif", "lif_fc_b", "wwpn", "20:02:00:A0:98:5A:00:41", "home_node", "ntap-11-02", "home_port", "0e", "state", "UP"),
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "lif", "lif_fc_a", "wwpn", "2001 00a0985a0040", "home_node", "ntap-11-01", "home_port", "0e", "state", "up"),
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "lif", "lif_dup", "wwpn", "20:01:00:a0:98:5a:00:40"), // same WWPN: kept once
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "lif", "lif_bad", "wwpn", "not-a-wwpn"),              // dropped
		},
		"igroup_labels": {
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "igroup", "esx01_fc", "protocol", "FCP", "initiator", "10:00:00:90:FA:12:34:56,10000090fa123457"),
			ser(1, "cluster", "ntap-11", "svm", "svm_san1", "igroup", "esx01_iscsi", "protocol", "iscsi", "initiator", "iqn.1998-01.com.vmware:esx01"),
			ser(1, "cluster", "", "igroup", "orphan", "protocol", "fcp"), // no cluster: dropped
		},
	}}
	inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.asked) != 15 { // 5, the short label reads of LUNs, volumes and LIFs, the igroup, LUN map, namespace and current-node (fcp_lif) reads, LUN perf per cluster, the perf collector names (no LUN performance here), and the clusters Harvest names (node_labels)
		t.Errorf("%d reads, want 15", len(vm.asked))
	}
	if len(inv.Igroups) != 2 || inv.Igroups[0].Name != "esx01_fc" || inv.Igroups[0].Protocol != "fcp" ||
		len(inv.Igroups[0].Initiators) != 2 || inv.Igroups[0].Initiators[1] != "10:00:00:90:fa:12:34:57" ||
		inv.Igroups[1].Protocol != "iscsi" || inv.Igroups[1].Initiators[0] != "iqn.1998-01.com.vmware:esx01" {
		t.Errorf("igroups %+v", inv.Igroups)
	}
	if len(inv.LIFs) != 2 {
		t.Fatalf("lifs %+v", inv.LIFs)
	}
	if a := inv.LIFs[0]; a.Name != "lif_fc_a" || a.WWPN != "20:01:00:a0:98:5a:00:40" || a.HomeNode != "ntap-11-01" || a.HomePort != "0e" || a.State != "up" {
		t.Errorf("lif a %+v", a)
	}
	if b := inv.LIFs[1]; b.WWPN != "20:02:00:a0:98:5a:00:41" || b.State != "up" {
		t.Errorf("lif b %+v", b)
	}
	if len(inv.LUNs) != 1 || len(inv.Volumes) != 2 {
		t.Fatalf("inventory %+v", inv)
	}
	l := inv.LUNs[0]
	if l.SerialHex != "38304b733030313530303030" || l.SizeBytes != 1<<40 || l.NAA() != "naa.600a098038304b733030313530303030" {
		t.Errorf("lun %+v %s", l, l.NAA())
	}
	if v := inv.Volumes[1]; v.Cluster != "ntap-11" || v.Aggr != "aggr1_01" || v.SizeBytes != 2<<40 {
		t.Errorf("volumes not sorted or not sized: %+v", inv.Volumes)
	}
	if c := inv.Clusters(); strings.Join(c, ",") != "ntap-02,ntap-11" {
		t.Errorf("clusters %v", c)
	}
	if (LUN{SerialHex: "abc"}).NAA() != "" {
		t.Error("a short serial gave an NAA")
	}
}

func TestSaveLoadHash(t *testing.T) {
	dir := t.TempDir()
	if inv, err := Load(dir); inv != nil || err != nil {
		t.Fatalf("empty dir: %v %v", inv, err)
	}
	a := &Inventory{Collected: time.Unix(1, 0), LUNs: []LUN{{Cluster: "c", SVM: "s", Volume: "v", Name: "l", SerialHex: "00"}}}
	if err := a.Save(dir); err != nil {
		t.Fatal(err)
	}
	b, err := Load(dir)
	if err != nil || b == nil || len(b.LUNs) != 1 {
		t.Fatalf("load %+v %v", b, err)
	}
	b.Collected = time.Unix(99, 0)
	if a.Hash() != b.Hash() {
		t.Error("the collection time changed the hash")
	}
	b.LUNs[0].Name = "l2"
	if a.Hash() == b.Hash() {
		t.Error("a renamed LUN kept the hash")
	}
}

func TestNormWWPN(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"20:01:00:a0:98:5a:00:40", "20:01:00:a0:98:5a:00:40"},
		{"20:01:00:A0:98:5A:00:40", "20:01:00:a0:98:5a:00:40"},
		{"200100a0985a0040", "20:01:00:a0:98:5a:00:40"},
		{"20-01-00-a0-98-5a-00-40", "20:01:00:a0:98:5a:00:40"},
		{"0x200100A0985A0040", "20:01:00:a0:98:5a:00:40"},
		{"20:01:00:a0:98:5a:00", ""},
		{"zz:01:00:a0:98:5a:00:40", ""},
		{"", ""},
	} {
		if got := NormWWPN(c.in); got != c.want {
			t.Errorf("NormWWPN(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func inv(at time.Time, clusters ...string) *Inventory {
	out := &Inventory{Collected: at}
	for _, c := range clusters {
		out.Volumes = append(out.Volumes, Volume{Cluster: c, SVM: "s", Name: "v"})
		out.LUNs = append(out.LUNs, LUN{Cluster: c, SVM: "s", Volume: "v", Name: "l", SerialHex: "38304b733030313530303030"})
	}
	return out
}

// A cluster Harvest stops reporting keeps its last good LUNs, marked stale
// with its old collected time, until MaxStale.
func TestSaveKeepsMissingCluster(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		next     *Inventory
		clusters string
		stale    string
	}{
		{"all present", inv(t0.Add(time.Hour), "a", "b"), "a,b", ""},
		{"b missing is kept stale", inv(t0.Add(time.Hour), "a"), "a,b", "b"},
		{"b missing past MaxStale is dropped", inv(t0.Add(MaxStale+2*time.Hour), "a"), "a", ""},
		{"new cluster added", inv(t0.Add(time.Hour), "a", "b", "c"), "a,b,c", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := inv(t0, "a", "b").Save(dir); err != nil {
				t.Fatal(err)
			}
			if tc.name == "b missing past MaxStale is dropped" {
				// first noticed missing at t0+1h, then again much later
				if err := inv(t0.Add(time.Hour), "a").Save(dir); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.next.Save(dir); err != nil {
				t.Fatal(err)
			}
			got, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if c := strings.Join(got.Clusters(), ","); c != tc.clusters {
				t.Errorf("clusters %s, want %s", c, tc.clusters)
			}
			var stale []string
			for c, s := range got.Stale {
				stale = append(stale, c)
				if !s.Collected.Equal(t0) {
					t.Errorf("stale %s collected %v, want the old %v", c, s.Collected, t0)
				}
			}
			if strings.Join(stale, ",") != tc.stale {
				t.Errorf("stale %v, want %s", stale, tc.stale)
			}
		})
	}
}

// TestSerialOnly: a lun_labels series with the raw serial and no serial_hex
// still gives the NAA ESXi shows (the hex of the 12 serial characters).
func TestSerialOnly(t *testing.T) {
	vm := &fakeVM{answers: map[string][]metrics.Series{
		"lun_labels": {ser(1, "cluster", "ntap-11", "svm", "s", "volume", "v", "lun", "l1", "serial", "80Ks00150000")},
	}}
	inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.LUNs) != 1 || inv.LUNs[0].NAA() != "naa.600a098038304b733030313530303030" {
		t.Fatalf("luns %+v", inv.LUNs)
	}
	if !strings.Contains(strings.Join(vm.asked, " "), "serial,") {
		t.Errorf("the LUN read does not keep the serial label: %v", vm.asked)
	}
	if serialHex("", "short") != "" || serialHex("ABC", "80Ks00150000") != "38304b733030313530303030" {
		t.Error("serialHex")
	}
}

// TestReadsGoToHarvest: every inventory and EMS read is one the router sends
// to Harvest's own database (metrics.harvest.url). A read that stays on
// SANset's database finds nothing when Harvest writes elsewhere (FC LIFs did).
func TestReadsGoToHarvest(t *testing.T) {
	for _, q := range []string{qLIFLabels, qLUNLabels, qLUNSize, qVolLabels, qVolSize, emsSelector, recent(qLUNLabels), recent(qVolLabels), recent(qLIFLabels)} {
		if !metrics.IsHarvestQuery(q) {
			t.Errorf("not routed to Harvest's database: %s", q)
		}
	}
}

// A LUN deleted and re-created with the same name (new serial), a volume
// moved to another aggregate and a LIF that went down have two series in
// the 6 h window: the one still reported in the last 2 h wins, whatever
// order the database answers in.
func TestFromHarvestPrefersCurrentSeries(t *testing.T) {
	oldL := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "lun", "l1", "serial_hex", "111111111111111111111111")
	newL := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "lun", "l1", "serial_hex", "222222222222222222222222")
	oldV := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "aggr", "a1", "node", "n1", "type", "rw")
	newV := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "aggr", "a2", "node", "n2", "type", "rw")
	upF := ser(1, "cluster", "c1", "svm", "s", "lif", "f1", "wwpn", "20:01:00:a0:98:5a:00:40", "state", "up")
	downF := ser(1, "cluster", "c1", "svm", "s", "lif", "f1", "wwpn", "20:01:00:a0:98:5a:00:40", "state", "down")
	vm := &fakeVM{
		answers: map[string][]metrics.Series{"lun_labels": {oldL, newL}, "volume_labels": {oldV, newV}, "fc_lif_labels": {upF, downF}},
		recent:  map[string][]metrics.Series{"lun_labels": {newL}, "volume_labels": {newV}, "fc_lif_labels": {downF}},
	}
	inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.LUNs) != 1 || inv.LUNs[0].SerialHex != "222222222222222222222222" {
		t.Errorf("luns %+v", inv.LUNs)
	}
	if len(inv.Volumes) != 1 || inv.Volumes[0].Aggr != "a2" || inv.Volumes[0].Node != "n2" {
		t.Errorf("volumes %+v", inv.Volumes)
	}
	if len(inv.LIFs) != 1 || inv.LIFs[0].State != "down" {
		t.Errorf("lifs %+v", inv.LIFs)
	}
}

// Older Harvest templates: serial_number instead of serial_hex, and only path.
func TestFromSeriesLabelVariants(t *testing.T) {
	ll := []metrics.Series{
		{Labels: map[string]string{"cluster": "c1", "svm": "s", "path": "/vol/v1/lun1", "serial_number": "80Ks00150000"}, Points: [][2]float64{{0, 1}}},
		{Labels: map[string]string{"cluster": "c1", "svm": "s", "volume": "v2", "lun": "l2", "serial": "38304B733030313530303031"}, Points: [][2]float64{{0, 1}}},
	}
	inv := fromSeries(ll, nil, nil, nil, time.Unix(0, 0))
	if len(inv.LUNs) != 2 {
		t.Fatalf("%+v", inv.LUNs)
	}
	if l := inv.LUNs[0]; l.Volume != "v1" || l.Name != "lun1" || l.NAA() != "naa.600a098038304b733030313530303030" {
		t.Errorf("%+v %s", l, l.NAA())
	}
	if l := inv.LUNs[1]; l.NAA() != "naa.600a098038304b733030313530303031" {
		t.Errorf("%+v %s", l, l.NAA())
	}
}

// Harvest before 26.02 has no serial on lun_labels and before 24.02 names a
// qtree LUN after its qtree (lun.yaml "split: path / ,,,lun"): both are
// counted and said; a lun_serial_labels series (SANset's sanset_lun_serial.yaml)
// fills the serial of the same LUN.
func TestHarvestReleaseNotes(t *testing.T) {
	for _, c := range []struct {
		name               string
		labels             []metrics.Series
		noSerial, qtree, n int
		naa                string
	}{
		{"24.05 no serial", []metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v", "lun", "l1", "qtree", "")}, 1, 0, 1, ""},
		{"23.08 qtree LUN", []metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v", "lun", "q1", "qtree", "q1")}, 1, 1, 1, ""},
		{"serial template", []metrics.Series{
			ser(1, "cluster", "c", "svm", "s", "volume", "v", "lun", "l1", "qtree", "", "node", "n1"),
			ser(1, "cluster", "c", "svm", "s", "volume", "v", "lun", "l1", "qtree", "", "path", "/vol/v/l1", "serial_number", "80Ks00150000"),
		}, 0, 0, 1, "naa.600a098038304b733030313530303030"},
	} {
		t.Run(c.name, func(t *testing.T) {
			inv := fromSeries(c.labels, nil, nil, nil, time.Unix(0, 0))
			if inv.Read.NoSerial != c.noSerial || inv.Read.QtreeName != c.qtree || len(inv.LUNs) != c.n {
				t.Fatalf("notes %+v luns %+v", inv.Read, inv.LUNs)
			}
			if inv.LUNs[0].NAA() != c.naa {
				t.Errorf("naa %q", inv.LUNs[0].NAA())
			}
			lines := strings.Join(inv.Read.Lines(), "\n")
			if c.noSerial > 0 && !strings.Contains(lines, "26.02") || c.qtree > 0 && !strings.Contains(lines, "24.02") {
				t.Errorf("lines %q", lines)
			}
		})
	}
	if !strings.Contains(qLUNLabels, "lun_serial_labels") {
		t.Error("the LUN read does not read lun_serial_labels")
	}
}

// TestSerialHexForms: the 12-character ONTAP serial becomes the hex of its
// ASCII; a value already in hex is kept, never hex-encoded twice.
func TestSerialHexForms(t *testing.T) {
	const hx = "80Ks00150000"
	want := "38304b733030313530303030"
	tests := []struct {
		name, hx string
		serials  []string
		want     string
	}{
		{"text serial", "", []string{hx}, want},
		{"text serial in serial_number", "", []string{"", hx}, want},
		{"hex in serial_hex", want, nil, want},
		{"upper hex in serial_hex", strings.ToUpper(want), []string{hx}, want},
		{"0x prefixed serial_hex", "0x" + want, nil, want},
		{"short serial_hex falls back to serial", "3830", []string{hx}, want},
		{"hex under serial name", "", []string{want}, want},
		{"upper hex under serial name", "", []string{strings.ToUpper(want)}, want},
		{"24 non-hex chars", "", []string{"zzzzzzzzzzzzzzzzzzzzzzzz"}, ""},
		{"padded serial", "", []string{" " + hx + " "}, want},
		{"11 chars", "", []string{"80Ks0015000"}, ""},
		{"none", "", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serialHex(tt.hx, tt.serials...); got != tt.want {
				t.Errorf("got %q want %q", got, tt.want)
			}
		})
	}
	if got := (LUN{SerialHex: serialHex("", hx)}).NAA(); got != NAAPrefix+want {
		t.Errorf("NAA %s", got)
	}
}

// A cluster whose volumes Harvest still exports but whose Rest Lun object
// stopped (template error, role change) must not lose its LUNs from the
// topology after 6 h; the keep is bounded by MaxStale.
func TestMergeKeepsLUNsOfLiveClusterWithoutLUNs(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	prev := &Inventory{Collected: t0,
		Volumes: []Volume{{Cluster: "a", SVM: "s", Name: "v1"}, {Cluster: "z", SVM: "s", Name: "vz"}},
		LUNs:    []LUN{{Cluster: "a", SVM: "s", Volume: "v1", Name: "l1", SerialHex: "aa"}, {Cluster: "z", SVM: "s", Volume: "vz", Name: "lz"}}}
	old := *prev
	old.Stale = map[string]StaleCluster{"a": {Collected: t0, MissingSince: t0}, "z": {Collected: t0, MissingSince: t0}}
	for _, tc := range []struct {
		name     string
		prev     *Inventory
		cur      *Inventory
		at       time.Time
		wantLUNs int
		stale    bool
	}{
		{"luns gone, volumes live", prev, &Inventory{Volumes: []Volume{{Cluster: "a", SVM: "s", Name: "v1"}, {Cluster: "z", SVM: "s", Name: "vz"}}}, t0.Add(time.Hour), 2, true},
		{"luns gone for over 7 days", &old, &Inventory{Volumes: []Volume{{Cluster: "a", SVM: "s", Name: "v1"}, {Cluster: "z", SVM: "s", Name: "vz"}}}, t0.Add(MaxStale + time.Hour), 0, false},
		{"luns back", prev, &Inventory{Volumes: []Volume{{Cluster: "a", SVM: "s", Name: "v1"}}, LUNs: []LUN{{Cluster: "a", SVM: "s", Volume: "v1", Name: "l2"}}}, t0.Add(time.Hour), 2, false}, // l2 and the missing cluster z's lz
	} {
		got := Merge(tc.prev, tc.cur, tc.at)
		if len(got.LUNs) != tc.wantLUNs {
			t.Errorf("%s: %d LUNs, want %d", tc.name, len(got.LUNs), tc.wantLUNs)
		}
		if _, ok := got.Stale["a"]; ok != tc.stale && tc.name != "luns back" {
			t.Errorf("%s: stale %v", tc.name, ok)
		}
	}
}

// A LUN read without its serial this hour keeps the serial it had (the NAA
// link to its ESXi device must not drop for an hour).
func TestFillKeepsSerial(t *testing.T) {
	const hx = "38304b733030313530303030"
	prev := &Inventory{LUNs: []LUN{
		{Cluster: "c", SVM: "s", Volume: "v", Name: "l1", SerialHex: hx},
		{Cluster: "c", SVM: "s", Volume: "v", Name: "l2", SerialHex: hx[:20]}, // not 24 digits: not trusted
	}}
	tests := []struct {
		name string
		lun  LUN
		want string
	}{
		{"missing serial", LUN{Cluster: "c", SVM: "s", Volume: "v", Name: "l1"}, hx},
		{"new serial wins", LUN{Cluster: "c", SVM: "s", Volume: "v", Name: "l1", SerialHex: strings.Repeat("a", 24)}, strings.Repeat("a", 24)},
		{"same name other volume", LUN{Cluster: "c", SVM: "s", Volume: "w", Name: "l1"}, ""},
		{"bad old serial", LUN{Cluster: "c", SVM: "s", Volume: "v", Name: "l2"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := &Inventory{LUNs: []LUN{tt.lun}}
			if tt.lun.SerialHex == "" {
				inv.Read.NoSerial = 1
			}
			inv.Fill(prev)
			if got := inv.LUNs[0].SerialHex; got != tt.want {
				t.Errorf("serial %q want %q", got, tt.want)
			}
			if tt.want != "" && tt.lun.SerialHex == "" && inv.Read.NoSerial != 0 {
				t.Errorf("NoSerial %d", inv.Read.NoSerial)
			}
		})
	}
}

// A serial reused for a day is dropped: the LUN may have been re-created.
func TestFillSerialKeptBounded(t *testing.T) {
	const hx = "38304b733030313530303030"
	l := LUN{Cluster: "c", SVM: "s", Volume: "v", Name: "l1", SerialHex: hx}
	prev := &Inventory{LUNs: []LUN{l}}
	for h := 1; h <= MaxSerialKept+2; h++ {
		inv := &Inventory{LUNs: []LUN{{Cluster: "c", SVM: "s", Volume: "v", Name: "l1"}}}
		inv.Fill(prev)
		want := h <= MaxSerialKept
		if got := inv.LUNs[0].SerialHex == hx; got != want {
			t.Fatalf("hour %d kept=%v want %v", h, got, want)
		}
		prev = inv
	}
}
