package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// A small estate: two clusters, a shared datastore, RDMs, storage groups
// and an OpenShift volume.
func appTestGraph() *topology.AppGraph {
	return &topology.AppGraph{
		VMs: []topology.AppVM{
			{ID: 1, VC: "vc1", Name: "sap-prd-01", Host: 10, Datastore: 100, Cluster: "SAP"},
			{ID: 2, VC: "vc1", Name: "sap-prd-02", Host: 10, Datastore: 100, Cluster: "SAP"},
			{ID: 3, VC: "vc1", Name: "app-0001", Host: 11, Datastore: 100, Cluster: "GEN"},
			{ID: 4, VC: "vc1", Name: "ora-prod-db01", Host: 12, Datastore: 101, Cluster: "PROD-ORA"},
			{ID: 5, VC: "vc2", Name: "sap-prd-01", Host: 13, Datastore: 102, Cluster: "DR"}, // same name, other vCenter
			{ID: 6, VC: "vc1", Name: "exch-mbx01", Host: 14, Datastore: 103, Cluster: "EXCH"},
		},
		Hosts: []topology.AppHost{
			{ID: 10, VC: "vc1", Name: "esx-sap-1", Cluster: "SAP"},
			{ID: 11, VC: "vc1", Name: "esx-gen-1", Cluster: "GEN"},
			{ID: 12, VC: "vc1", Name: "esx-ora-1", Cluster: "PROD-ORA"},
			{ID: 13, VC: "vc2", Name: "esx-dr-1", Cluster: "DR"},
			{ID: 14, VC: "vc1", Name: "esx-exch-1", Cluster: "EXCH"},
		},
		Datastores: []topology.AppDatastore{
			{ID: 100, VC: "vc1", Name: "DS_SAP_01", LUN: 1000},
			{ID: 101, VC: "vc1", Name: "DS_ORA_01", LUN: 1001},
			{ID: 102, VC: "vc2", Name: "DS_DR_01", LUN: 1002},
			{ID: 103, VC: "vc1", Name: "DS_MAIL", LUN: 1005},
		},
		LUNs: []topology.AppLUN{
			{ID: 1000, NAA: "naa-sap", Bytes: 100, Groups: []int{0}},
			{ID: 1001, NAA: "naa-ora-ds", Bytes: 200, Groups: []int{1}},
			{ID: 1002, NAA: "naa-dr", Bytes: 50},
			{ID: 1003, NAA: "naa-ora-rdm", Bytes: 300, Groups: []int{2}},
			{ID: 1004, NAA: "naa-ocp", Bytes: 10, OCP: []string{"ocp-prod-01"}},
			{ID: 1005, NAA: "naa-mail", Bytes: 5},
			{ID: 1006, NAA: "naa-orphan", Bytes: 7},
		},
		Groups:      []string{"A1/SG_SAP_PRD", "A1/SG_GEN", "A1/SG_ORA_RAC"},
		RDMs:        [][2]int64{{4, 1003}},
		OCPClusters: []string{"ocp-prod-01"},
	}
}

func TestAppResolution(t *testing.T) {
	conf := config.Apps{
		Rules: []config.AppRule{
			{Kind: "vm", Match: `^sap-prd-`, App: "SAP", Owner: "SAP Basis"},
			{Kind: "vm", Match: `^ora-(prod|rac)-`, App: "Oracle"},
			{Kind: "sg", Match: `^SG_(ORA)_`, App: "$1", Owner: "DBA"},
			{Kind: "ocp", Match: `^ocp-`, App: "OpenShift"},
			{Kind: "vm", Match: `^app-`, App: "General"},
		},
		// An explicit tag beats the rule: vc2/sap-prd-01 is the DR copy.
		Tags: "name,kind,app,owner\nvc2/sap-prd-01,vm,SAP DR,BC team\nEXCH,cluster,Exchange,Messaging\nnaa-orphan,lun,Legacy,\n",
	}
	x := buildAppIndex(appTestGraph(), compileApps(conf))
	vm := func(vc, n string) appRef { return x.vm[x.vmByKey[vc+"/"+n]] }
	lun := func(naa string) appRef { return x.lun[x.lunByNAA[naa]] }
	tests := []struct {
		name string
		got  appRef
		want appRef
	}{
		{"vm by rule", vm("vc1", "sap-prd-01"), appRef{"SAP", "SAP Basis", appByRule}},
		{"csv beats rule", vm("vc2", "sap-prd-01"), appRef{"SAP DR", "BC team", appByTag}},
		{"vm from cluster tag", vm("vc1", "exch-mbx01"), appRef{"Exchange", "Messaging", appByCluster}},
		{"rule without owner", vm("vc1", "ora-prod-db01"), appRef{"Oracle", "", appByRule}}, // DBA owns the app "ORA" (the SG rule), not "Oracle"
		{"datastore used by most VMs", x.ds[0], appRef{"SAP", "SAP Basis", appByUse}},
		{"lun used by most VMs", lun("naa-sap"), appRef{"SAP", "SAP Basis", appByUse}},
		{"rdm lun from its storage group", lun("naa-ora-rdm"), appRef{"ORA", "DBA", appByStorage}},
		{"lun from openshift cluster", lun("naa-ocp"), appRef{"OpenShift", "", appByUse}},
		{"csv lun", lun("naa-orphan"), appRef{"Legacy", "", appByTag}},
		{"lun used by tagged dr vm", lun("naa-dr"), appRef{"SAP DR", "BC team", appByUse}},
		{"sg own", x.sg[2], appRef{"ORA", "DBA", appByRule}},
		{"sg from devices", x.sg[0], appRef{"SAP", "SAP Basis", appByUse}},
		{"host from its VMs", x.host[0], appRef{"SAP", "SAP Basis", appByUse}},
		{"host from cluster", x.host[4], appRef{"Exchange", "Messaging", appByCluster}},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, tc.got, tc.want)
		}
	}
	if ids := x.vmIDs("sap"); len(ids) != 2 { // case-insensitive
		t.Errorf("vmIDs(sap) = %v", ids)
	}
	if ids := x.vmIDs(appNone); len(ids) != 0 {
		t.Errorf("every VM has an app, got untagged %v", ids)
	}
	if ids := x.lunIDs("Legacy"); len(ids) != 1 || ids[0] != 1006 {
		t.Errorf("lunIDs(Legacy) = %v", ids)
	}
}

func TestParseAppTags(t *testing.T) {
	tests := []struct {
		name, in string
		n        int
		err      string
	}{
		{"header and aliases", "name,kind,app,owner\nSG_X,storage group,X,\nesx1,esxi,Y,team\n", 2, ""},
		{"no header, three fields", "vm1,vm,A\n", 1, ""},
		{"comments and blanks", "# list\n\nvm1,vm,A,o\n", 1, ""},
		{"last line wins", "vm1,vm,A\nVM1,vm,B\n", 1, ""},
		{"bad kind", "vm1,switch,A\n", 0, "kind"},
		{"no app", "vm1,vm,\n", 0, "app is empty"},
		{"too many fields", "vm1,vm,A,o,x\n", 0, "want name,kind,app,owner"},
		{"too big", strings.Repeat("x", config.MaxAppTagBytes+1), 0, "at most"},
	}
	for _, tc := range tests {
		got, err := config.ParseAppTags(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.err)
			}
			continue
		}
		if err != nil || len(got) != tc.n {
			t.Errorf("%s: %d tags, err %v", tc.name, len(got), err)
		}
	}
}

func TestSettingsApps(t *testing.T) {
	s, ovPath := settingsServer(t, "everyone")
	h := s.Handler()
	_, cur := put(t, h, "GET", "/api/settings", "")
	body := `{"version":"` + cur.Version + `","value":{"rules":[{"kind":"VM","match":"^sap-","app":"SAP","owner":""}],"tags":"vm9, vm ,X\n"}}`
	rec, got := put(t, h, "PUT", "/api/settings/apps", body)
	if rec.Code != 200 {
		t.Fatalf("save apps: %d %s", rec.Code, rec.Body)
	}
	if len(got.Apps.Rules) != 1 || got.Apps.Rules[0].Kind != "vm" || got.Apps.Tags != "name,kind,app,owner\nvm9,vm,X,\n" {
		t.Errorf("stored apps: %+v", got.Apps)
	}
	if conf, _ := s.appConf(); len(conf.Rules) != 1 {
		t.Errorf("applied: %+v", conf)
	}
	if !strings.Contains(got.History[0].What, "1 rule, 1 tag") {
		t.Errorf("history: %+v", got.History)
	}
	_ = ovPath
	bad := []string{
		`{"rules":[{"kind":"vm","match":"(","app":"A"}],"tags":""}`,
		`{"rules":[{"kind":"switch","match":"x","app":"A"}],"tags":""}`,
		`{"rules":[],"tags":"a,b,c,d,e"}`,
	}
	for _, v := range bad {
		rec, _ := put(t, h, "PUT", "/api/settings/apps", `{"version":"`+got.Version+`","value":`+v+`}`)
		if rec.Code != 400 {
			t.Errorf("%s: %d, want 400", v, rec.Code)
		}
	}
	// 20,000 tags of long names do not fit the ConfigMap.
	var b strings.Builder
	for i := 0; i < 19000; i++ {
		b.WriteString(strings.Repeat("n", 30) + string(rune('a'+i%26)) + strconv.Itoa(i) + ",vm,App,Owner\n")
	}
	big := strings.ReplaceAll(b.String(), "\n", `\n`)
	rec, _ = put(t, h, "PUT", "/api/settings/apps", `{"version":"`+got.Version+`","value":{"rules":[],"tags":"`+big+`"}}`)
	if rec.Code != 400 && rec.Code != 413 {
		t.Errorf("oversized tags: %d", rec.Code)
	}
}

// TestDemoApps resolves the demo's app rules over a demo estate and checks
// the filters and the showback agree.
func TestDemoApps(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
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
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Owners: demo.OwnerRules}
	s.SetApps(demo.AppRules)
	h := s.Handler()
	var apps appsResp
	if code := get(t, h, "/api/apps", &apps); code != 200 {
		t.Fatalf("apps: %d", code)
	}
	by := map[string]AppRow{}
	slow := 0
	for _, a := range apps.Apps {
		by[a.App] = a
		if a.Slow != nil {
			slow += *a.Slow
		}
	}
	for _, a := range apps.Apps {
		t.Logf("%-12s owner %-18s vms %5d luns %5d groups %3d given %6.0f TB", a.App, a.Owner, a.VMs, a.LUNs, a.Groups, float64(a.Bytes)/(1<<40))
	}
	t.Logf("no app: %d VMs, %d LUNs", apps.None.VMs, apps.None.LUNs)
	for _, a := range []string{"SAP", "Oracle", "VDI", "Web", "SQL Server"} {
		if by[a].VMs == 0 || by[a].Bytes == 0 {
			t.Errorf("app %s: %+v", a, by[a])
		}
	}
	if by["Oracle"].Owner != "DBA" || by["Oracle"].Groups == 0 || by["Oracle"].Used == nil {
		t.Errorf("Oracle: %+v", by["Oracle"])
	}
	if apps.MetricsErr != "" || slow == 0 || by["Oracle"].Slow == nil || *by["Oracle"].Slow == 0 {
		t.Errorf("slow VMs per app: total %d, err %q", slow, apps.MetricsErr)
	}

	// The VM list filter agrees with the count, and every row carries the app.
	var vms struct {
		Rows  []VMAppRow
		Total int
	}
	get(t, h, "/api/vms?app=Oracle&limit=500", &vms)
	if vms.Total != by["Oracle"].VMs || len(vms.Rows) == 0 || vms.Rows[0].App != "Oracle" {
		t.Errorf("vms?app=Oracle: %d rows of %d, want %d", len(vms.Rows), vms.Total, by["Oracle"].VMs)
	}
	get(t, h, "/api/vms?app=Oracle&sort=-lat&limit=50", &vms)
	if vms.Total != by["Oracle"].VMs || vms.Rows[0].App != "Oracle" {
		t.Errorf("vms?app=Oracle sorted by latency: %d", vms.Total)
	}
	get(t, h, "/api/vms?app=-&limit=5", &vms)
	if vms.Total != apps.None.VMs {
		t.Errorf("untagged VMs: %d, want %d", vms.Total, apps.None.VMs)
	}
	var luns struct {
		Rows  []LUNAppRow
		Total int
	}
	get(t, h, "/api/luns?app=SAP&sort=-size&limit=50", &luns)
	if luns.Total != by["SAP"].LUNs || len(luns.Rows) == 0 || luns.Rows[0].App != "SAP" {
		t.Errorf("luns?app=SAP: %d, want %d", luns.Total, by["SAP"].LUNs)
	}
	var groups struct {
		Rows  []GroupCap
		Total int
	}
	get(t, h, "/api/capacity/groups?app=Oracle&limit=100", &groups)
	if groups.Total == 0 || !strings.HasPrefix(groups.Rows[0].Group, "SG_ORA") || groups.Rows[0].App != "Oracle" {
		t.Errorf("capacity groups of Oracle: %+v", groups)
	}
	// The MCP list tools take the app too.
	if txt, isErr, err := s.RunTool(context.Background(), "list_vms", map[string]any{"app": "VDI", "limit": 1}); err != nil || isErr || !strings.Contains(txt, `"App":"VDI"`) {
		t.Errorf("list_vms app: %v %v %.200s", isErr, err, txt)
	}
	if txt, isErr, err := s.RunTool(context.Background(), "apps", map[string]any{}); err != nil || isErr || !strings.Contains(txt, `"SAP"`) {
		t.Errorf("apps tool: %v %v %.200s", isErr, err, txt)
	}
}
