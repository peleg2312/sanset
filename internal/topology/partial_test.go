package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

const (
	pA = "naa.60000970000197801234533030303441"
	pB = "naa.60000970000197801234533030303442"
	pC = "naa.60000970000197801234533030303443"
	pD = "naa.60000970000197801234533030303444"
	pE = "naa.60000970000197801234533030303445"
	pF = "naa.60000970000197801234533030303446"
	pG = "naa.60000970000197801234533030303447"
)

// TestLeftOutAndOddIDsNeverFreeToUnmask: what the kuparashit parser leaves
// out or reads in an odd form must not turn a LUN in use into "unmask it,
// then delete". Before: a datastore left out (one item SANset could not
// read) made its LUN unused; a VM whose naas came joined in one string lost
// its RDMs; a datastore given as "naa.X:1" pointed at a device no host has;
// a host left out made a live RDM "stale"; a boot LUN seen by one host was
// offered for unmasking.
func TestLeftOutAndOddIDsNeverFreeToUnmask(t *testing.T) {
	v := `{"vc":"v","esx":{"h1":{"cluster":"c","pwwns":["500143802426baf4"],"luns":["` + pA + `","` + pB + `"]},"h9":"oops"},
	"vms":{"vm1":{"hostname":"h1","datastore":"ds1"},"vm2":{"hostname":"h1","naas":"` + pG + `"}},
	"ds":{"ds1":{"naa":"` + pA + `:1"},"ds2":"unreadable"}}`
	w := `{"vc":"w","esx":{"w1":{"cluster":"k","pwwns":["500143802426baf6"],"luns":["` + pC + `","` + pD + `","` + pE + `","` + pF + `"]},
	  "w2":{"cluster":"k","pwwns":["500143802426baf8"],"luns":["` + pD + `","` + pE + `","` + pF + `"]}},
	"vms":{"rdmvm":{"hostname":"w1","naas":"` + pE + `, ` + pF + `"}},"ds":{}}`
	var ex []*kuparashit.Export
	for _, doc := range []string{v, w} {
		e, err := kuparashit.Parse([]byte(doc), "x")
		if err != nil {
			t.Fatal(err)
		}
		ex = append(ex, e)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, c := range []struct{ naa, kind, verdict, reason string }{
		{pA, "datastore", "in_use", ""}, // "naa.X:1" is the device the host sees
		{pB, "unused", "check_first", "v (left out 1 host, 1 datastore) was read in part"}, // maybe ds2's
		{pG, "rdm", "check_first", "read in part"},                                         // no host sees it, but h9 was left out
		{pC, "unused", "check_first", "boot LUN"},                                          // only w1 sees it
		{pD, "unused", "check_first", "reads no array"},                                    // two hosts, vCenter read whole
		{pE, "rdm", "in_use", ""},                                                          // joined naas
		{pF, "rdm", "in_use", ""},
	} {
		d, err := s.LUN(ctx, c.naa)
		if err != nil {
			t.Fatalf("%s: %v", c.naa, err)
		}
		all := d.Delete.Reason + " " + strings.Join(d.Delete.Hold, " ")
		if c.naa == pD && (strings.Contains(all, "boot") || strings.Contains(all, "read in part")) {
			t.Errorf("%s: %s", c.naa, all)
		}
		if d.Kind != c.kind || d.Delete.Verdict != c.verdict || !strings.Contains(all, c.reason) {
			t.Errorf("%s: %s %s: %s", c.naa, d.Kind, d.Delete.Verdict, all)
		}
	}
	issues, _ := s.IssueCounts(ctx)
	if issues["vcenter_partial"] != 1 {
		t.Errorf("issues %v", issues)
	}
	rc, err := s.Reclaim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range rc.Items {
		if it.Kind == "lun" {
			got[it.Ref] = it.Reason
			if it.Safe {
				t.Errorf("%s safe", it.Ref)
			}
		}
	}
	if !strings.Contains(got[pB], "read in part") || !strings.Contains(got[pC], "boot LUN") ||
		strings.Contains(got[pD], "boot LUN") || strings.Contains(got[pD], "read in part") || got[pA] != "" {
		t.Errorf("reclaim reasons %q", got)
	}
}
