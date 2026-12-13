package api

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestIncidentMetrics: /metrics is open, so with sign-in on it carries no
// names (counts only); with sign-in off the named blast radius is capped
// over VMs and hosts together and built once, not on every scrape.
func TestIncidentMetrics(t *testing.T) {
	db := fixtureDB(t)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	ts, err := topology.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := ts.ElementIndex(context.Background())
	ts.Close()
	if err != nil {
		t.Fatal(err)
	}
	vc := idx.VMs[0].VC
	vms, hosts, _ := idx.Blast([]string{"vcenter:" + vc})
	if len(vms) < 2 || len(hosts) < 2 {
		t.Fatalf("fixture too small: %d VMs %d hosts", len(vms), len(hosts))
	}
	eng := &incidents.Engine{Store: &MemStore{}, Self: "api-0"}
	now := time.Now()
	if _, err := eng.Update(context.Background(), func(st *incidents.State) (bool, error) {
		st.Incidents = []*incidents.Incident{{ID: "INC-1", Element: "vcenter:" + vc, Severity: "crit", Start: now, Updated: now,
			Blast: incidents.Blast{VMs: len(vms), Hosts: len(hosts)}}}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Snaps: snaps, Incidents: &IncidentConf{Engine: eng}}
	scrape := func() string {
		var b bytes.Buffer
		s.writeIncidentMetrics(&b)
		return b.String()
	}

	// Sign-in off: named series, VMs and hosts both count against the cap.
	defer func(n int) { incMetricAll = n }(incMetricAll)
	incMetricAll = len(vms) + 1
	out := scrape()
	if got := strings.Count(out, "sanset_incident_vm{") + strings.Count(out, "sanset_incident_host{"); got != incMetricAll {
		t.Errorf("named series: %d, want cap %d\n%s", got, incMetricAll, out)
	}
	if !strings.Contains(out, `element="`+vc+`"`) {
		t.Errorf("sign-in off should name the element:\n%s", out)
	}
	first := s.Incidents.promTxt
	scrape()
	if len(first) == 0 || &first[0] != &s.Incidents.promTxt[0] {
		t.Error("blast radius rebuilt on a second scrape of the same state and snapshot")
	}

	// Sign-in on: counts only.
	key := filepath.Join(t.TempDir(), "k")
	os.WriteFile(key, []byte("0123456789abcdef0123456789abcdef!!"), 0o600)
	sess, err := auth.NewSessions(key, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	s.Auth = &auth.Handler{Check: okChecker{}, Sessions: sess}
	out = scrape()
	for _, bad := range []string{"sanset_incident_vm{", "sanset_incident_host{", "element=", vc, vms[0].Name} {
		if strings.Contains(out, bad) {
			t.Errorf("open /metrics with sign-in on has %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{`sanset_incident_open{incident="INC-1",kind="vcenter",severity="crit"} 1`,
		`sanset_incident_vms{incident="INC-1"} ` + strconv.Itoa(len(vms)), `sanset_incident_hosts{incident="INC-1"} ` + strconv.Itoa(len(hosts)), "sanset_incidents_open 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

// TestIncidentTokensCached: the webhook token file is read again only when
// it changes, and no more than every incTokenCheck.
func TestIncidentTokensCached(t *testing.T) {
	f := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(f, []byte("# c\none\n"), 0o600)
	c := &IncidentConf{TokenFile: f, Tokens: []string{"fixed"}}
	if got := c.tokens(); strings.Join(got, ",") != "fixed,one" {
		t.Fatalf("tokens: %v", got)
	}
	os.WriteFile(f, []byte("two\nthree\n"), 0o600)
	if got := c.tokens(); strings.Join(got, ",") != "fixed,one" {
		t.Fatalf("re-read within incTokenCheck: %v", got)
	}
	c.tokAt = c.tokAt.Add(-incTokenCheck) // time passes
	if got := c.tokens(); strings.Join(got, ",") != "fixed,two,three" {
		t.Fatalf("change not picked up: %v", got)
	}
	os.Remove(f)
	c.tokAt = c.tokAt.Add(-incTokenCheck)
	if got := c.tokens(); strings.Join(got, ",") != "fixed" {
		t.Fatalf("removed file still gives tokens: %v", got)
	}
}
