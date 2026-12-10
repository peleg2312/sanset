package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

func mdsAsk(t *testing.T, h http.Handler, typ, cmd string) []byte {
	t.Helper()
	req := httptest.NewRequest("POST", "/ins", strings.NewReader(`{"ins_api":{"version":"1.0","type":"`+typ+`","chunk":"0","sid":"1","input":"`+cmd+`","output_format":"json"}}`))
	req.SetBasicAuth("ro", "x")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	b, _ := io.ReadAll(w.Result().Body)
	return b
}

func mdsCollector(t *testing.T, url string) *mds.Collector {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: sw, type: mds, url: https://sw.example, username: ro, password_file: " + pw + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	src := cfg.Sources[0]
	src.URL = url
	src.Budget.MaxCallsPerSecond = 1000
	resetMDSLogins(t) // one test's refused login must not hold the next one's
	c, err := mds.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mds.NewCollector(c, "")
}

func TestFaultMDSBadJSON(t *testing.T) {
	e := New(Small, 1)
	if b := mdsAsk(t, e.MDS(1), "cli_show", "show interface"); !json.Valid(b) {
		t.Fatal("default answer is not valid JSON")
	}
	e = New(Small, 1)
	if err := e.SetFaults(FaultMDSBadJSON); err != nil {
		t.Fatal(err)
	}
	b := mdsAsk(t, e.MDS(1), "cli_show", "show interface")
	if json.Valid(b) || !bytes.Contains(b, []byte(MDSBadDescription)) {
		t.Fatal("fault did not plant an unescaped description")
	}
	if b := mdsAsk(t, e.MDS(0), "cli_show", "show interface"); !json.Valid(b) {
		t.Error("switch 0 changed too")
	}
	// Full scale answers "show interface" as XML; the fault must also bite on a small answer.
	if b := mdsAsk(t, e.MDS(1), "cli_show", "show version"); json.Valid(b) || !bytes.Contains(b, []byte(MDSBadDescription)) {
		t.Error("show version not planted")
	}
	srv := httptest.NewServer(e.MDS(1))
	defer srv.Close()
	r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.Pull.Objects == 0 || len(r.Samples) == 0 || r.Inventory == nil {
		t.Errorf("objects %d samples %d inventory %v", r.Pull.Objects, len(r.Samples), r.Inventory != nil)
	}
}

func TestFaultMDSZoneForms(t *testing.T) {
	run := func(fault string) *mds.Inventory {
		e := New(Small, 1)
		if err := e.SetFaults(fault); err != nil {
			t.Fatal(err)
		}
		if fault != "" {
			b := mdsAsk(t, e.MDS(0), "cli_show", "show zoneset active")
			if !bytes.Contains(b, []byte("z_fault_forms")) || !bytes.Contains(b, []byte("san-port-channel1")) {
				t.Fatal("fault did not change the zoneset")
			}
			if b := mdsAsk(t, e.MDS(0), "cli_show", "show device-alias database"); bytes.Contains(b, []byte(`"pwwn":"50:`)) {
				t.Error("aliases still have colons")
			}
		}
		srv := httptest.NewServer(e.MDS(0))
		defer srv.Close()
		r, err := mdsCollector(t, srv.URL).Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil {
			t.Fatal(err)
		}
		return r.Inventory
	}
	base, odd := run(""), run(FaultMDSZoneForms)
	members := func(inv *mds.Inventory) (n int) {
		for _, z := range inv.Zones {
			n += len(z.Members)
		}
		return n
	}
	if members(base) == 0 || members(odd) != members(base) {
		t.Errorf("pWWN members %d, want %d as without the fault", members(odd), members(base))
	}
	if len(odd.Aliases) != len(base.Aliases) {
		t.Errorf("aliases %d, want %d", len(odd.Aliases), len(base.Aliases))
	}
	var forms *mds.Zone
	for k := range odd.Zones {
		if odd.Zones[k].Name == "z_fault_forms" {
			forms = &odd.Zones[k]
		}
	}
	if forms == nil {
		t.Fatal("z_fault_forms not read")
	}
	got := map[string]bool{}
	for _, r := range forms.Refs {
		got[r.Port+"/"+r.SWWN+"/"+strings.Repeat("d", r.Domain)] = true
	}
	if !got["san-port-channel1/20:00:00:3a:9c:00:00:00/"] || !got["fc1/1//dd"] {
		t.Errorf("refs %+v", forms.Refs)
	}
	// The printed zoneset (releases with no JSON for it) reads the same.
	e := New(Small, 1)
	e.SetFaults(FaultMDSZoneForms)
	var out struct {
		API struct {
			Outputs struct {
				Output struct{ Body string } `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	json.Unmarshal(mdsAsk(t, e.MDS(0), "cli_show_ascii", "show zoneset active"), &out)
	tz := mds.ParseZonesText(out.API.Outputs.Output.Body)
	tm := 0
	for _, z := range tz {
		tm += len(z.Members)
	}
	if len(tz) != len(odd.Zones) || tm != members(odd) {
		t.Errorf("text: %d zones %d members, JSON: %d zones %d members", len(tz), tm, len(odd.Zones), members(odd))
	}
}

func TestMDSAnalyticsFaults(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultMDSAnalyticsText + "," + FaultMDSAnalyticsHalf); err != nil {
		t.Fatal(err)
	}
	if txt, ok := e.mdsAnalyticsFault(0, "show analytics query 'select x from fc-scsi.scsi_initiator_it_flow'", `{"values":{"1":{"total_read_io_time":"1","port":"fc1/1"}}}`); !ok || strings.Contains(txt, "{") {
		t.Errorf("text fault: %q %v", txt, ok)
	}
	if _, ok := e.mdsAnalyticsFault(0, "show analytics query 'select x from fc-scsi.scsi_target_it_flow'", "{}"); ok {
		t.Error("half fault: target view answered")
	}
}

// resetMDSLogins clears the process-wide refused-login hold now and after
// the test: sim switches share one user, password and often the name "sw".
func resetMDSLogins(t *testing.T) {
	mds.ResetLoginHolds()
	t.Cleanup(mds.ResetLoginHolds)
}
