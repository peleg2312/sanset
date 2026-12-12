package aria

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func readKeys(t *testing.T, file string) (props, stats []string) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Property []struct{ Name string } `json:"property"`
		StatKey  []struct{ Key string }  `json:"stat-key"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	for _, x := range p.Property {
		props = append(props, x.Name)
	}
	for _, x := range p.StatKey {
		stats = append(stats, x.Key)
	}
	return props, stats
}

func TestLearnHostKeys(t *testing.T) {
	props, _ := readKeys(t, "host_properties.json")
	_, stats := readKeys(t, "host_statkeys.json")
	tests := []struct {
		name         string
		props, stats []string
		paths, wwn   string
		hbaRead      string
		disk         bool
		adapters     int
	}{
		{"recorded host", props, stats, "config|storageDevice|plugStoreTopology|numberofPath", "storageAdapter:x|port_WWN",
			"storageAdapter:x|totalReadLatency_average", true, 3},
		{"other spelling, disk stats off",
			[]string{"configuration|storagedevice|plugstoretopology|numberofpaths", "configuration|storagedevice|multipathinfo|numberofactivepaths", "StorageAdapter:vmhba1|Port_WWN"},
			[]string{"StorageAdapter:vmhba1|TotalReadLatency_average"},
			"configuration|storagedevice|plugstoretopology|numberofpaths", "StorageAdapter:x|Port_WWN", "StorageAdapter:x|TotalReadLatency_average", false, 1},
		{"nothing listed: canonical keys", nil, nil, propPaths, "storageAdapter:x|port_WWN", "storageAdapter:x|totalReadLatency_average", false, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			k := learnHostKeys(tc.props, tc.stats)
			if k.paths != tc.paths {
				t.Errorf("paths key %q, want %q", k.paths, tc.paths)
			}
			if got := k.wwn.of("x"); got != tc.wwn {
				t.Errorf("wwn key %q, want %q", got, tc.wwn)
			}
			if got := k.hba[hbaFirst].of("x"); got != tc.hbaRead {
				t.Errorf("hba read key %q, want %q", got, tc.hbaRead)
			}
			if k.diskListed != tc.disk {
				t.Errorf("disk listed %v, want %v", k.diskListed, tc.disk)
			}
			if len(k.adapters) != tc.adapters {
				t.Errorf("adapters %v, want %d", k.adapters, tc.adapters)
			}
		})
	}
}

func TestParseHostProps(t *testing.T) {
	k := learnHostKeys(readKeys(t, "host_properties.json"))
	h := parseHostProps(k, map[string]string{
		"config|storageDevice|plugStoreTopology|numberofPath":   "16",
		"config|storageDevice|multipathInfo|numberofActivePath": "12",
		"config|storageDevice|multipathInfo|multipathPolicy":    "VMW_PSP_RR",
		"storageAdapter:vmhba2|port_WWN":                        "20:00:00:25:B5:0A:00:01",
		"storageAdapter:vmhba3|port_WWN":                        "0x20000025b50b0001",
		"storageAdapter:vmhba0|port_WWN":                        "",                    // a local controller
		"storageAdapter:vmhba4|port_WWN":                        "2305843009213693953", // decimal (PowerCLI)
	})
	if h.Paths != 16 || h.Active != 12 || h.Policy != "VMW_PSP_RR" {
		t.Errorf("paths %v active %v policy %q", h.Paths, h.Active, h.Policy)
	}
	want := map[string]string{"vmhba2": "20:00:00:25:b5:0a:00:01", "vmhba3": "20:00:00:25:b5:0b:00:01", "vmhba4": "20:00:00:00:00:00:00:01"}
	for a, w := range want {
		if h.WWPN[a] != w {
			t.Errorf("%s WWPN %q, want %q", a, h.WWPN[a], w)
		}
	}
	if _, ok := h.WWPN["vmhba0"]; ok {
		t.Error("an adapter without a WWN counted as FC")
	}
}

func TestMapHosts(t *testing.T) {
	kup := []KupHost{
		{VC: "vc01", Name: "esx01.corp.local", WWPNs: []string{"20:00:00:25:b5:0a:00:01"}, LUNs: []string{"naa.1", "naa.2", "naa.3"}},
		{VC: "vc01", Name: "esx02.corp.local"},
		{VC: "vc02", Name: "esx01.corp.local"},
		{VC: "vc03", Name: "esx77"},
	}
	vcOf := func(r Resource) string { return map[string]string{"VC-1": "vc01"}[r.VCID] }
	res := []Resource{
		{ID: "a", Name: "ESX01.corp.local", VCID: "VC-1"}, // case
		{ID: "b", Name: "esx02", VCID: "VC-1"},            // short vs FQDN
		{ID: "c", Name: "esx77.corp.local"},               // no vCenter: unique short name
		{ID: "d", Name: "esx01.corp.local"},               // no vCenter, two vCenters have it: never guessed
	}
	rows, unmapped := mapHosts(res, vcOf, kup, 2)
	want := []struct{ vc, host string }{{"vc01", "esx01.corp.local"}, {"vc01", "esx02.corp.local"}, {"vc03", "esx77"}, {"", "esx01.corp.local"}}
	for i, w := range want {
		if rows[i].vc != w.vc || rows[i].host != w.host {
			t.Errorf("%s: %s/%s, want %s/%s", res[i].Name, rows[i].vc, rows[i].host, w.vc, w.host)
		}
	}
	if unmapped != 1 || rows[3].kup != nil {
		t.Errorf("unmapped %d, want 1", unmapped)
	}
	if len(rows[0].luns) != 2 {
		t.Errorf("luns %v, want capped at 2", rows[0].luns)
	}
}

func TestHostsFromExportsUsedFirst(t *testing.T) {
	ex := []*kuparashit.Export{{VC: "vc01",
		ESX: map[string]kuparashit.Host{"esx01.corp.local": {PWWNs: []string{"20000025B50A0001"}, LUNs: []string{"naa.a", "naa.b", "naa.c"}, Cluster: "cl1"}},
		VMs: map[string]kuparashit.VM{"vm1": {Hostname: "ESX01.corp.local", Datastore: "ds-c", NAAs: []string{"naa.b", "naa.zz"}}},
		DS:  map[string]kuparashit.Datastore{"ds-c": {NAA: "naa.c"}},
	}}
	h := HostsFromExports(ex)
	if len(h) != 1 || strings.Join(h[0].LUNs, ",") != "naa.c,naa.b,naa.a" || h[0].WWPNs[0] != "20:00:00:25:b5:0a:00:01" {
		t.Fatalf("%+v: want the used LUNs first, a LUN the host does not see left out, WWPN normalised", h)
	}
}

func TestHostSamples(t *testing.T) {
	k := learnHostKeys(readKeys(t, "host_statkeys.json"))
	rows := []hostRow{
		{Resource: Resource{ID: "h-1"}, vc: "vc01", host: "esx01", luns: []string{"naa.60000970000197900123533030303431"},
			props: HostProps{WWPN: map[string]string{"vmhba2": "20:00:00:25:b5:0a:00:01", "vmhba3": "20:00:00:25:b5:0b:00:01"}}},
		{Resource: Resource{ID: "h-2"}, vc: "vc01", host: "esx02"}, // no WWN read: every adapter kept
	}
	b, _ := os.ReadFile("testdata/host_stats.json")
	var resp statsResponse
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatal(err)
	}
	out, hba, disk := k.hostSamples(rows, map[string]int{"h-1": 0, "h-2": 1}, flatten(resp).Samples, "aria-1")
	if hba != 4 || disk != 1 {
		t.Fatalf("hba %d disk %d, want 4 and 1 (vmhba0 not FC, an unknown LUN dropped)", hba, disk)
	}
	got := map[string]bool{}
	for _, s := range out {
		got[s.Name+" "+labelOf(s, "hba")+labelOf(s, "naa")+" "+labelOf(s, "wwpn")] = true
		if s.Time.IsZero() || s.Time.Equal(time.Now()) {
			t.Error("not the source timestamp")
		}
	}
	for _, w := range []string{
		"sanset_esx_hba_read_latency_ms vmhba2 20:00:00:25:b5:0a:00:01",
		"sanset_esx_hba_write_latency_ms vmhba3 20:00:00:25:b5:0b:00:01",
		"sanset_esx_hba_queue_ms vmhba2 ",
		"sanset_esx_lun_kernel_latency_ms naa.60000970000197900123533030303431 ",
		"sanset_esx_cpu_usage_pct  ", // host CPU usage, same call
	} {
		if !got[w] {
			t.Errorf("missing %q in %v", w, got)
		}
	}
}

func labelOf(s metrics.Sample, name string) string {
	for _, l := range s.Labels {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}

func TestHostBatches(t *testing.T) {
	rows := make([]hostRow, 250)
	for i := range rows {
		rows[i].luns = []string{"naa.shared", "naa.own" + string(rune('a'+i%26)) + string(rune('a'+i/26))}
	}
	b := hostBatches(rows, 30, 4)
	if len(b) != 3 || len(b[0]) != hostBatch {
		t.Fatalf("batches %d (first %d), want 3 of <= %d", len(b), len(b[0]), hostBatch)
	}
	// Many LUNs: the key cap splits sooner.
	for i := range rows {
		for j := 0; j < 16; j++ {
			rows[i].luns = append(rows[i].luns, "naa.x"+string(rune('a'+i%26))+string(rune('a'+i/26))+string(rune('a'+j)))
		}
	}
	for _, idx := range hostBatches(rows, 30, 4) {
		if n := len(learnHostKeys(nil, nil).statKeysFor(rows, idx)); n > hostKeysMax+6*4 {
			t.Errorf("batch of %d hosts asks %d keys", len(idx), n)
		}
	}
}

// fakeHostAria answers the host calls; latest says whether the
// latest-properties query exists (else the bulk GET).
func fakeHostAria(t *testing.T, latest bool, calls *atomic.Int64, statKeys *[]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.URL.Path == pathAcquire:
			w.Write([]byte(`{"token":"t0k","validity":1800000}`))
		case r.URL.Path == pathRelease:
		case r.URL.Path == pathList && r.URL.Query().Get("resourceKind") == HostKind:
			http.ServeFile(w, r, "testdata/hosts_page0.json")
		case r.URL.Path == pathList:
			w.Write([]byte(`{"pageInfo":{"totalCount":0},"resourceList":[]}`))
		case r.URL.Path == pathList+"/h-1/properties":
			http.ServeFile(w, r, "testdata/host_properties.json")
		case r.URL.Path == pathList+"/h-1/statkeys":
			http.ServeFile(w, r, "testdata/host_statkeys.json")
		case r.URL.Path == pathPropsLatest && latest:
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"instanced":true`) || !strings.Contains(string(b), "storageAdapter:vmhba2|port_WWN") {
				http.Error(w, "bad query "+string(b), 400)
				return
			}
			http.ServeFile(w, r, "testdata/host_props_latest.json")
		case r.URL.Path == pathPropsLatest:
			http.NotFound(w, r)
		case r.URL.Path == pathPropsBulk:
			http.ServeFile(w, r, "testdata/host_props_bulk.json")
		case r.URL.Path == pathQuery:
			var q statsQuery
			json.NewDecoder(r.Body).Decode(&q)
			*statKeys = q.StatKey
			http.ServeFile(w, r, "testdata/host_stats.json")
		default:
			http.Error(w, "unexpected "+r.URL.Path, http.StatusTeapot)
		}
	}))
}

func TestHostCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	for _, latest := range []bool{true, false} {
		var calls atomic.Int64
		var keys []string
		srv := fakeHostAria(t, latest, &calls, &keys)
		src := testSource(srv.URL)
		src.Aria.Hosts, src.Aria.HostLUNs = nil, 16
		col := NewCollector(mustNew(t, src))
		col.vcOf = map[string]string{"vc-uuid-1": "vc01"}
		col.Hosts = func() []KupHost {
			return []KupHost{{VC: "vc01", Name: "esx01.corp.local", WWPNs: []string{"20:00:00:25:b5:0a:00:01"}, LUNs: []string{"naa.60000970000197900123533030303431"}},
				{VC: "vc01", Name: "esx02.corp.local"}}
		}
		now := time.UnixMilli(1765087560000).UTC()
		ctx := context.Background()
		samples, state, err := col.hostCycle(ctx, now)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		vals := map[string]float64{}
		for _, s := range state {
			vals[s.Name+"/"+labelOf(s, "host")+labelOf(s, "policy")] = s.Value
		}
		if latest {
			if vals["sanset_esx_paths/esx02.corp.local"] != 16 || vals["sanset_esx_paths_active/esx02.corp.local"] != 12 || vals["sanset_esx_multipath_policy/esx02.corp.localVMW_PSP_MRU"] != 1 {
				t.Errorf("latest: state %v", vals)
			}
			// list + one host's properties and stat keys + 1 properties query + 1 stats query
			if n := calls.Load(); n != 5 {
				t.Errorf("latest: %d calls, want 5", n)
			}
		} else if vals["sanset_esx_paths/esx01.corp.local"] != 8 || vals["sanset_esx_paths_active/esx01.corp.local"] != 6 {
			t.Errorf("bulk: state %v", vals)
		}
		if vals["sanset_aria_hosts_unmapped/"] != 1 {
			t.Errorf("unmapped %v, want 1 (esx99 in an unknown vCenter)", vals["sanset_aria_hosts_unmapped/"])
		}
		if len(samples) == 0 {
			t.Error("no host samples")
		}
		disk := false
		for _, k := range keys {
			disk = disk || strings.HasPrefix(k, "disk:naa.60000970000197900123533030303431|")
			if strings.HasPrefix(k, "disk:") && !strings.Contains(k, "naa.60000970000197900123533030303431") {
				t.Errorf("asked a LUN kuparashit does not list: %s", k)
			}
		}
		if !disk {
			t.Errorf("per-LUN keys not asked: %v", keys)
		}
		// Second cycle within the hour: only the stats query.
		calls.Store(0)
	}
}

func TestProbeHostRows(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	var calls atomic.Int64
	var keys []string
	srv := fakeHostAria(t, true, &calls, &keys)
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.Hosts = nil
	rep := mustNew(t, src).Probe(context.Background(), time.UnixMilli(1765087560000))
	got := map[string]string{}
	for _, c := range rep.Checks {
		got[c.Name] = c.Detail
	}
	for name, want := range map[string]string{
		"aria host paths keys":   "1 with fewer active paths than total",
		"aria HBA metrics":       "samples for",
		"aria per-LUN DAVG/KAVG": "samples for 1 LUNs",
	} {
		if !strings.Contains(got[name], want) {
			t.Errorf("%s: %q, want %q", name, got[name], want)
		}
	}
}
