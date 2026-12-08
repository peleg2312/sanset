package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func whatIfDemo(t *testing.T) (*Server, *demo.Estate) {
	t.Helper()
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 400, VMs: 3000})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	return &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}, e
}

func postWhatIf(t *testing.T, s *Server, req WhatIfReq) (int, *WhatIfResp, string) {
	t.Helper()
	b, _ := json.Marshal(req)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest("POST", "/api/whatif", bytes.NewReader(b)))
	var out WhatIfResp
	json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, &out, rr.Body.String()
}

func TestWhatIfDemoExplore(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	s, e := whatIfDemo(t)
	for _, req := range []WhatIfReq{
		{Objects: []string{"SG_ORA_RAC"}, Action: "move", Target: e.Arrays[5]},
		{Objects: []string{"SG_ORA_RAC"}, Action: "scale", Factor: 2},
		{Action: "new", IOPS: 5000, MBs: 150, SizeGB: 20000, Cluster: "SQL-PROD"},{Action: "new", IOPS: 5000, MBs: 150, SizeGB: 20000, Cluster: "SQL-PROD", Target: "0560"},
	} {
		code, _, body := postWhatIf(t, s, req)
		var pretty bytes.Buffer
		json.Indent(&pretty, []byte(body), "", " ")
		t.Logf("%d %s", code, pretty.String())
	}
}
