package probe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

const fx = "../sources/"

func fixture(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(fx + p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// nxapi wraps recorded command bodies the way NX-API answers a joined call.
func nxapi(t *testing.T, cmds map[string]string) []byte {
	var outs []any
	for cmd, file := range cmds {
		var body any = ""
		if file != "" {
			if err := json.Unmarshal(fixture(t, file), &body); err != nil {
				t.Fatal(file, err)
			}
		}
		outs = append(outs, map[string]any{"input": cmd, "code": "200", "msg": "Success", "body": body})
	}
	b, _ := json.Marshal(map[string]any{"ins_api": map[string]any{"outputs": map[string]any{"output": outs}}})
	return b
}

type call struct {
	method, path string
	body         []byte
	status       int
}

func TestFieldCheckWithFixtures(t *testing.T) {
	aria := config.Source{Type: config.TypeAria}
	aria.Aria.StatKeys = []string{"virtualDisk|totalReadLatency_average", "virtualDisk|readLatency_peak", "cpu|readyPct"}
	u4p := config.Source{Type: config.TypeUnisphere}
	u4p.Unisphere.Categories = []string{"StorageGroup", "FEPort", "FEDirector"}
	tests := []struct {
		name  string
		src   config.Source
		calls func(t *testing.T) []call
		want  map[string]string // field label -> status
	}{
		{"aria", aria, func(t *testing.T) []call {
			return []call{
				{"GET", "/suite-api/api/resources?page=0", fixture(t, "aria/testdata/resources_page0.json"), 200},
				{"POST", "/suite-api/api/resources/stats/query", fixture(t, "aria/testdata/stats.json"), 200},
			}
		}, map[string]string{
			"stat key virtualDisk|totalReadLatency_average":          Found,
			"stat key virtualDisk|readLatency_peak":                  Found,
			"stat key cpu|readyPct":                                  Missing,
			"resources: identifierType.name = VMEntityVCID":          Found,
			"resources: identifierType.name = VCURL":                 Missing,
			"resources: pageInfo.totalCount":                         Found,
			"stats/query: values.stat-list.stat | values.stats.stat": Found,
		}},
		{"unisphere", u4p, func(t *testing.T) []call {
			return []call{
				{"GET", "/univmax/restapi/version", fixture(t, "unisphere/testdata/version.json"), 200},
				{"GET", "/univmax/rest/v1/systems/000120000001/volumes?select=id", fixture(t, "unisphere/testdata/volumes.json"), 200},
				{"GET", "/univmax/rest/v1/systems/000120000001/performance-categories/StorageGroup", fixture(t, "unisphere/testdata/perf_StorageGroup.json"), 200},
				{"GET", "/univmax/rest/v1/systems/000120000001/performance-categories/FEPort", fixture(t, "unisphere/testdata/perf_FEPort.json"), 200},
				{"GET", "/univmax/restapi/101/replication/symmetrix/000120000001/rdf_group/10", fixture(t, "unisphere/testdata/replication/rdf_group_10.json"), 200},
				{"GET", "/univmax/restapi/101/sloprovisioning/symmetrix/000120000001/srp/SRP_1", fixture(t, "unisphere/testdata/srp.json"), 200},
				{"GET", "/univmax/rest/v1/systems/000120000001/performance-categories/FEDirector", []byte(`{"message":"no"}`), 500},
			}
		}, map[string]string{
			"version: version":                                Found,
			"StorageGroup HostIOs":                            Found,
			"StorageGroup WriteResponseTime":                  Missing,
			"StorageGroup ~^timestamp$":                       Found,
			"FEDirector PercentBusy":                          NotAsked,
			"systems/*/ports: id":                             NotAsked,
			"replication: remoteSymmetrix | remote_symmetrix": Found,
			"symmetrix/*/srp: srp_capacity.usable_total_tb | total_usable_cap_gb": Found,
		}},
		{"powerflex", config.Source{Type: config.TypePowerFlex}, func(t *testing.T) []call {
			return []call{
				{"GET", "/api/types/Volume/instances", fixture(t, "powerflex/testdata/Volume.json"), 200},
				{"POST", "/api/instances/querySelectedStatistics", fixture(t, "powerflex/testdata/stats.json"), 200},
			}
		}, map[string]string{
			"Volume/instances: mappedSdcInfo.sdcId":                                    Found,
			"querySelectedStatistics: Volume.*.userDataSdcReadLatency.totalWeightInKb": Found,
			"querySelectedStatistics: StoragePool.*.netCapacityInUseInKb":              Missing,
			"Sdc: sdcIp": NotAsked,
		}},
		{"mds", config.Source{Type: config.TypeMDS}, func(t *testing.T) []call {
			return []call{{"POST", "/ins", nxapi(t, map[string]string{
				"show interface":                   "mds/testdata/show_interface.json",
				"show interface counters detailed": "mds/testdata/counters_detailed.json",
				"show cores":                       "",
				"show version":                     "mds/testdata/show_version.json",
				"show port-channel database":       "mds/testdata/port_channel_database.json",
			}), 200}}
		}, map[string]string{
			"mds:show interface: rx_invalid_crc":                          Found,
			"mds:show interface counters detailed: ~txwait":               Found,
			"mds:show interface counters detailed: ~creditloss":           Found,
			"mds:show cores: process_name":                                Missing,
			"mds:show version: rr_reason":                                 Found,
			"mds:show port-channel database: ~^(port|member|memberport)$": Found,
			"mds:show interface transceiver details: ~warnlo":             NotAsked,
		}},
		{"ucs", config.Source{Type: config.TypeUCS}, func(t *testing.T) []call {
			return []call{
				{"POST", "/nuova", fixture(t, "ucs/testdata/vnicFc.xml"), 200},
				{"POST", "/nuova", fixture(t, "ucs/testdata/central/adaptorHostFcIf.xml"), 200},
			}
		}, map[string]string{
			"vnicFc: vnicFc.addr":                     Found,
			"adaptorHostFcIf: adaptorHostFcIf.vnicDn": Found,
			"computeSystem: computeSystem.id":         NotAsked,
		}},
		{"ocp", config.Source{Type: config.TypeOCP}, func(t *testing.T) []call {
			return []call{{"GET", "/api/v1/persistentvolumes?limit=500", fixture(t, "ocp/testdata/pvs-1.json"), 200}}
		}, map[string]string{
			"persistentvolumes: spec.csi.driver":                 Found,
			"persistentvolumes: spec.claimRef.name":              Found,
			"pods: spec.volumes.persistentVolumeClaim.claimName": NotAsked,
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			capt, _ := NewCapture("", 1<<20, 3)
			check := NewChecker(FieldsFor(tc.src))
			o := capt.For(tc.src.Type, "x", check)
			for _, c := range tc.calls(t) {
				o.Observe(httpx.Response{Method: c.method, Path: c.path, Status: c.status, Body: c.body, XML: strings.HasSuffix(c.path, "nuova")})
			}
			capt.Drain()
			got := map[string]FieldResult{}
			for _, r := range check.Results() {
				got[r.Field] = r
			}
			for f, want := range tc.want {
				r, ok := got[f]
				if !ok {
					t.Errorf("no field %q (have %v)", f, sortedKeys(got))
					continue
				}
				if r.Status != want {
					t.Errorf("%s: %s, want %s", f, r.Status, want)
				}
			}
		})
	}
}

func TestFieldCheckDetailAndEmpty(t *testing.T) {
	c := NewChecker([]Field{
		{Source: "mds", Keys: []string{"~txwait"}},
		{Source: "mds", Keys: []string{"session"}},
		{Source: "x", Call: "nothing", Keys: []string{"a"}},
	})
	c.Observe("mds:show x", map[string]any{"ROW": []any{map[string]any{"tx_wait_cnt": json.Number("0"), "session": ""}}})
	rs := c.Results()
	if rs[0].Status != Found || rs[0].Detail != "keys tx_wait_cnt" {
		t.Errorf("regexp field: %+v", rs[0])
	}
	if rs[1].Status != Empty {
		t.Errorf("empty field: %+v", rs[1])
	}
	if rs[2].Status != NotAsked {
		t.Errorf("not asked: %+v", rs[2])
	}
	merged := MergeFields([]*Report{{Fields: rs}, {Fields: []FieldResult{{Source: "mds", Field: rs[0].Field, Status: Missing}}}})
	if merged[0].Status != "MISSING 1, found 1" {
		t.Errorf("merged %+v", merged[0])
	}
}

func TestCaptureWritesSanitizedFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cap")
	capt, err := NewCapture(dir, 2<<10, 1)
	if err != nil {
		t.Fatal(err)
	}
	o := capt.For("aria", "aria-prod.corp.local", nil)
	o.Observe(httpx.Response{Method: "POST", Path: "/suite-api/api/auth/token/acquire", Status: 200, Body: []byte(`{"token":"abc","validity":1800000}`)})
	o.Observe(httpx.Response{Method: "GET", Path: "/suite-api/api/resources?page=0", Status: 200, Body: fixture(t, "aria/testdata/resources_page0.json")})
	o.Observe(httpx.Response{Method: "GET", Path: "/suite-api/api/resources?page=1", Status: 200, Body: fixture(t, "aria/testdata/resources_page1.json")}) // over per-call cap
	u := capt.For("unisphere", "u4p", nil)
	u.Observe(httpx.Response{Method: "GET", Path: "/univmax/restapi/101/sloprovisioning/symmetrix", Status: 200, Body: fixture(t, "unisphere/testdata/symmetrix.json")})
	rep := SanitizeReports(capt.San, []*Report{{Source: "unisphere", Instance: "u4p", Steps: []Step{{Name: "000120000001 volumes (ids)", Err: "HTTP 500"}}, Notes: map[string]string{"x": "dial tcp 10.0.0.1:443"}}})
	var md strings.Builder
	WriteMarkdown(&md, rep)
	if err := capt.Close([]byte(md.String())); err != nil {
		t.Fatal(err)
	}
	if capt.Files() != 3 {
		t.Errorf("files %d, want 3", capt.Files())
	}
	var all strings.Builder
	err = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b, _ := os.ReadFile(p)
			all.WriteString(p + "\n" + string(b) + "\n")
			if strings.HasSuffix(p, ".json") && !jsonValid(b) {
				t.Errorf("%s is not valid JSON", p)
			}
		}
		return nil
	})
	out := all.String()
	for _, leak := range []string{"aria-prod", "corp", "app01", "vm-1201", "4F1C2D3E", "000120000001", "10.0.0.1", `"abc"`, "1800000"} {
		if strings.Contains(out, leak) {
			t.Errorf("leak %q in capture:\n%s", leak, out)
		}
	}
	for _, want := range []string{"README.txt", "probe.md", "index.tsv", "01-auth-token-acquire.json", "02-resources.json", "01-sloprovisioning-symmetrix.json",
		`"token": "REDACTED"`, `"resourceKindKey": "VirtualMachine"`, `"name": "VMEntityObjectID"`, "volumes (ids): HTTP 500", "dial tcp ip-"} {
		if !strings.Contains(out, want) {
			t.Errorf("capture lacks %q", want)
		}
	}
	if _, err := NewCapture(dir, 1, 1); err == nil {
		t.Error("reused a non-empty capture dir")
	}
}

func jsonValid(b []byte) bool { return json.Valid(b) }
