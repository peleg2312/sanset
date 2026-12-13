package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/interop"
	"github.com/peleg2312/sanset/internal/topology"
)

func interopPack(t *testing.T, priv ed25519.PrivateKey, version string) []byte {
	t.Helper()
	files := interop.SampleFiles()
	if err := interop.SignFiles(files, advisory.Manifest{Name: "t", Version: version}, priv); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := advisory.WriteTarGz(files, &b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestInteropUploadAndReview: signed pack only from admins and trusted
// keys; an unsigned CSV and a model draft wait for an admin; confirmed
// rows are matched.
func TestInteropUploadAndReview(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	for _, c := range []struct {
		editors string
		want    int
	}{{"nobody", 403}, {"everyone", 200}} {
		s, _ := settingsServer(t, c.editors)
		s.Snaps = &Snapshots{}
		s.Interop = &InteropConf{Store: &MemStore{}, Keys: func() ([]ed25519.PublicKey, error) { return []ed25519.PublicKey{pub}, nil }}
		h := s.Handler()
		if rec := advSend(h, "POST", "/api/interop/pack", "application/octet-stream", interopPack(t, priv, "2026-12-01")); rec.Code != c.want {
			t.Fatalf("editors %s: upload %d %s", c.editors, rec.Code, rec.Body.String())
		}
		if c.want != 200 {
			continue
		}
		if rec := advSend(h, "POST", "/api/interop/pack", "application/octet-stream", interopPack(t, other, "2026-12-02")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "not signed by a trusted key") {
			t.Errorf("untrusted: %d %s", rec.Code, rec.Body.String())
		}
		if rec := advSend(h, "POST", "/api/interop/pack", "application/octet-stream", packBytes(t, priv, "2026-12-02")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "kind") {
			t.Errorf("advisory pack as interop: %d %s", rec.Code, rec.Body.String())
		}
		if rec := advSend(h, "POST", "/api/interop/pack", "application/octet-stream", interopPack(t, priv, "2026-11-01")); rec.Code != 409 {
			t.Errorf("older pack: %d", rec.Code)
		}
		ctx := context.Background()
		st, _, _ := s.interopConf().load(ctx, true)
		if n := len(st.activeRows()); n != 12 {
			t.Fatalf("rows in use after the pack: %d", n)
		}
		// An unsigned CSV: a draft, not matched until confirmed.
		csv := "id,component,models,driver,driver_versions,firmware,esxi,colour\nSITE-1,hba,Cisco VIC 1440,nfnic,5.0.0.37,5.2(1a),8.0U3,x\nSITE-2,hba,,nfnic,,,,\n"
		if rec := advSend(h, "POST", "/api/interop/import?name=../site%20list.csv", "application/octet-stream", []byte(csv)); rec.Code != 200 {
			t.Fatalf("import: %d %s", rec.Code, rec.Body.String())
		}
		st, _, _ = s.interopConf().load(ctx, true)
		d := st.Drafts["file:site_list.csv"]
		if d == nil || d.Status != "draft" || len(d.Rows) != 1 || len(d.Problems) != 1 || len(d.Ignored) != 1 || len(st.activeRows()) != 12 {
			t.Fatalf("import draft: %+v", d)
		}
		if rec := advSend(h, "POST", "/api/interop/import?name=p.tgz", "application/octet-stream", interopPack(t, priv, "x")); rec.Code != 400 {
			t.Errorf("archive as import: %d", rec.Code)
		}
		ok, _ := json.Marshal(iopReview{Action: "confirm"})
		if rec := advSend(h, "PUT", "/api/interop/drafts/file:site_list.csv", "application/json", ok); rec.Code != 200 {
			t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
		}
		st, _, _ = s.interopConf().load(ctx, true)
		if n := len(st.activeRows()); n != 13 {
			t.Errorf("after confirm: %d rows", n)
		}
		// An edited row that does not validate is refused.
		bad, _ := json.Marshal(iopReview{Action: "confirm", Rows: []interop.Row{{ID: "x", Component: "hba"}}})
		if rec := advSend(h, "PUT", "/api/interop/drafts/file:site_list.csv", "application/json", bad); rec.Code != 400 {
			t.Errorf("invalid row confirmed: %d", rec.Code)
		}
		// Model drafts: 503 without a model; with one, a draft that waits.
		if rec := advSend(h, "POST", "/api/interop/docs/UCS-HCL-B200M6-43/draft", "application/json", nil); rec.Code != 503 {
			t.Errorf("draft without model: %d", rec.Code)
		}
		rng := []any{map[string]any{"from": "", "to": "", "below": "", "prefix": "8.0U3"}}
		s.AI = NewAssistant(&advDraftModel{raw: map[string]any{"applies": true, "rows": []any{map[string]any{
			"component": "hba", "status": "supported", "source": "cisco", "models": []any{"Cisco UCS VIC 1440"}, "driver": "nfnic",
			"driver_versions": []any{}, "firmware": []any{}, "esxi": rng, "ucs": []any{}, "server_models": []any{}, "os": []any{},
			"title": "t", "note": "", "evidence": "Cisco UCS VIC 1440   nfnic 5.0.0.45     5.2(3e)"}}}})
		if rec := advSend(h, "POST", "/api/interop/docs/UCS-HCL-B200M6-43/draft", "application/json", nil); rec.Code != 200 {
			t.Fatalf("draft: %d %s", rec.Code, rec.Body.String())
		}
		st, _, _ = s.interopConf().load(ctx, true)
		if dd := st.Drafts["doc:UCS-HCL-B200M6-43"]; dd == nil || dd.Status != "draft" || len(dd.Rows) != 1 || !dd.Rows[0].EvidenceFound || len(st.activeRows()) != 13 {
			t.Fatalf("model draft: %+v", dd)
		}
		// A newer pack keeps the imports and the doc drafts; removing the pack keeps the imports.
		if rec := advSend(h, "POST", "/api/interop/pack", "application/octet-stream", interopPack(t, priv, "2026-12-15")); rec.Code != 200 {
			t.Fatalf("newer pack: %d", rec.Code)
		}
		st, _, _ = s.interopConf().load(ctx, true)
		if st.Drafts["file:site_list.csv"] == nil || st.Drafts["doc:UCS-HCL-B200M6-43"] == nil {
			t.Errorf("drafts lost on a newer pack: %v", st.Drafts)
		}
		if rec := advSend(h, "DELETE", "/api/interop/pack", "application/json", nil); rec.Code != 200 {
			t.Fatalf("remove: %d", rec.Code)
		}
		st, _, _ = s.interopConf().load(ctx, true)
		if st.Pack != nil || len(st.activeRows()) != 1 {
			t.Errorf("after remove: pack %v, %d rows", st.Pack != nil, len(st.activeRows()))
		}
	}
}

// TestDemoInterop: on the demo estate with the sample pack, the mixed
// cluster's odd hosts are off-list, the bad-rollout hosts are known-bad,
// the rest listed; the mixed groups name the cluster; the MCP tool answers.
func TestDemoInterop(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	var ds []demo.Source
	for _, sw := range e.MDS {
		ds = append(ds, demo.Source{Type: "mds", Name: sw})
	}
	vm := httptest.NewServer(&demo.Metrics{E: e, Sources: ds})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	s := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Interop: demoInteropConf()}
	h := s.Handler()
	var v interopResp
	if code := get(t, h, "/api/interop?limit=500", &v); code != 200 {
		t.Fatalf("interop %d", code)
	}
	if v.Pack == nil || v.Rows != 12 || len(v.Drafts) != 1 || v.Drafts[0].Status != "draft" {
		t.Fatalf("pack %+v rows %d drafts %+v", v.Pack, v.Rows, v.Drafts)
	}
	mixed := e.HBAMixedCluster()
	if mixed == "" {
		t.Fatal("the demo has no mixed cluster")
	}
	byHost := map[string]iopHostRow{}
	for _, x := range v.Hosts {
		byHost[x.Host] = x
	}
	if len(byHost) != v.Total || v.Total == 0 {
		t.Fatalf("%d hosts of %d", len(byHost), v.Total)
	}
	odd, bad := 0, 0
	for _, x := range v.Hosts {
		hc := x.Checks[0]
		switch {
		case x.VC+"/"+x.Cluster == mixed && strings.Contains(hc.Have, "nfnic 5.0.0.37"):
			odd++
			if hc.Verdict != interop.VerdictOffList || len(hc.Nearest) == 0 {
				t.Errorf("odd host %s: %+v", x.Host, hc)
			}
		case x.ESXi == "8.0U3c":
			bad++
			if x.Verdict != interop.VerdictBad || hc.Rows[0] != "CSCwx-VIC1440-80U3c" {
				t.Errorf("rollout host %s: %s %+v", x.Host, x.Verdict, hc)
			}
		case hc.Verdict != interop.VerdictListed:
			t.Errorf("host %s: HBA %+v", x.Host, hc)
		}
		// UCS through Central: the release is unknown, and says why.
		if x.UCSDomain != "" && (x.UCS != "" || !strings.Contains(x.UCSWhy, "Central")) {
			t.Errorf("host %s UCS %q %q", x.Host, x.UCS, x.UCSWhy)
		}
	}
	if odd == 0 || v.Counts[interop.VerdictOffList] < odd {
		t.Errorf("odd hosts %d, counts %v", odd, v.Counts)
	}
	tc := map[string]int{}
	for _, x := range v.Hosts {
		for _, c := range x.Checks {
			tc[c.Component]++
		}
	}
	t.Logf("checks per component %v", tc)
	t.Logf("verdicts %v, %d rollout hosts, %d combinations judged", v.Counts, bad, v.Combos)
	found := false
	for _, g := range v.Mixed {
		found = found || g.Scope == "cluster" && g.Name == mixed && g.What == interop.WhatDriver && g.OddCount == odd
	}
	if !found {
		t.Errorf("mixed groups lack %s: %+v", mixed, v.Mixed)
	}
	// Filters: verdict, cluster, component, paging; a bad verdict is a 400.
	var f interopResp
	if get(t, h, "/api/interop?verdict=off_list&limit=5", &f); f.Total != v.Counts[interop.VerdictOffList] || len(f.Hosts) > 5 {
		t.Errorf("verdict filter: total %d, %d rows", f.Total, len(f.Hosts))
	}
	if get(t, h, "/api/interop?cluster="+mixed, &f); f.Total == 0 || f.Hosts[0].VC+"/"+f.Hosts[0].Cluster != mixed {
		t.Errorf("cluster filter: %+v", f.Hosts)
	}
	if get(t, h, "/api/interop?component=powermax&limit=1", &f); f.Total == 0 {
		t.Errorf("component filter: none")
	}
	if code := get(t, h, "/api/interop?verdict=maybe", nil); code != 400 {
		t.Errorf("bad verdict: %d", code)
	}
	var rows struct{ Total int }
	if get(t, h, "/api/interop/rows?component=hba", &rows); rows.Total != 6 {
		t.Errorf("hba rows: %d", rows.Total)
	}
	out, err := s.interopTool(context.Background(), "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), mixed) || !strings.Contains(string(b), "off_list") {
		t.Errorf("tool answer: %s", b)
	}
}
