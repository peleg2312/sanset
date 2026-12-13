package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo estate keeps a week of config copies: two switches change daily,
// mds-b-03 strays from the port-monitor policy.
func TestSwitchConfig(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 64, VMs: 300})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps}
	h := srv.Handler()

	var sc switchConfigResp
	if code := get(t, h, "/api/fabric/mds-a-01/config", &sc); code != 200 {
		t.Fatalf("config: %d", code)
	}
	if !sc.Available || sc.Fabric != "A" || len(sc.Copies) < 2 || len(sc.Changes) == 0 || sc.Diff == nil || sc.Diff.Diff == "" || sc.Affected == nil {
		t.Fatalf("mds-a-01: %+v", sc)
	}
	if strings.Contains(sc.Diff.Diff, "nmsRO") || sc.Changes[0].Diff != "" {
		t.Error("secret in the diff, or diff text in the list")
	}
	if sc.Twin == nil || sc.Twin.Switch != "mds-b-01" || len(sc.Golden) != 4 {
		t.Errorf("twin %+v golden %d", sc.Twin, len(sc.Golden))
	}
	var quiet switchConfigResp
	get(t, h, "/api/fabric/mds-a-03/config", &quiet)
	if !quiet.Available || len(quiet.Changes) != 0 || quiet.Diff != nil {
		t.Errorf("unchanged switch: %+v", quiet.Changes)
	}
	var drift switchConfigResp
	get(t, h, "/api/fabric/mds-b-03/config", &drift)
	off := ""
	for _, g := range drift.Golden {
		if g.State == "off" && (off == "" || g.Rule.Name == "Same port-monitor policy") {
			off = g.Rule.Name // other rules may be off too (planted NTP drift)
		}
	}
	if off != "Same port-monitor policy" || drift.Twin == nil || len(drift.Twin.OnlyHere) == 0 {
		t.Errorf("mds-b-03 golden off %q twin %+v", off, drift.Twin)
	}
	var cmp configCompareResp
	if code := get(t, h, "/api/config-compare", &cmp); code != 200 || cmp.Switches != 12 || len(cmp.Twins) != 6 || !cmp.Defaults || len(cmp.Changes) == 0 {
		t.Fatalf("compare %d: %+v", code, cmp)
	}
	// A rule for fabric A only, from Settings.
	srv.SetGoldenRules([]config.GoldenRule{{Name: "A features", Match: "feature ", Fabric: "A"}})
	get(t, h, "/api/config-compare", &cmp)
	if cmp.Defaults || len(cmp.Rules) != 1 || cmp.Rules[0].Switches != 6 {
		t.Errorf("custom rule: %+v", cmp.Rules)
	}
	// What changed carries kind config, on the switch.
	var ch topology.ChangePage
	get(t, h, "/api/changes?kind=config&related=switch:mds-a-01", &ch)
	if ch.Total == 0 || ch.Rows[0].Kind != "config" {
		t.Errorf("changes: %+v", ch)
	}
	// No model: explain says so.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/fabric/mds-a-01/config/explain?day="+sc.Day, nil))
	if rec.Code != 503 {
		t.Errorf("explain without a model: %d", rec.Code)
	}
	// With a model: it gets SANset's facts and the diff, nothing else.
	fm := &explainModel{}
	srv.AI = NewAssistant(fm)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/fabric/mds-a-01/config/explain?day="+sc.Day, nil))
	if rec.Code != 200 || !strings.Contains(fm.prompt, `"affected"`) || !strings.Contains(fm.prompt, "+++ mds-a-01 "+sc.Day) || fm.tools != 0 {
		t.Errorf("explain: %d %s", rec.Code, rec.Body.String())
	}
	// The MCP tool.
	out, isErr, err := srv.RunTool(context.Background(), "switch_config_diff", map[string]any{"switch": "mds-b-02"})
	if err != nil || isErr || !strings.Contains(out, "mds-b-02") {
		t.Errorf("tool: %v %.200s", isErr, out)
	}
}

type explainModel struct {
	prompt string
	tools  int
}

func (f *explainModel) Name() string { return "fake" }
func (f *explainModel) Extract(context.Context, string, string, Tool) (map[string]any, error) {
	return nil, nil
}
func (f *explainModel) Agent(_ context.Context, _ string, turns []ChatTurn, tools []Tool, _ ToolRunner) (string, []Step, error) {
	f.prompt, f.tools = turns[len(turns)-1].Text, len(tools)
	return "- fc1/5 was shut", nil, nil
}
