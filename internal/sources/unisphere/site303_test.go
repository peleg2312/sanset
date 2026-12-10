package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

func simClient(t *testing.T, mode string) (*Client, string, *atomic.Int64, *map[string]int) {
	t.Helper()
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(mode); err != nil {
		t.Fatal(err)
	}
	h := e.Unisphere(0)
	var n atomic.Int64
	seen := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		seen[r.URL.Path+"?"+r.URL.Query().Get("select")]++
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, e.ArrayIDs[0], &n, &seen
}

// Site 2026-12-10: "FE ports none ... HTTP 303 couldn't find resource for full
// path". A 303 is "no such path on this version": the director list is read.
func TestSite303Ports(t *testing.T) {
	c, a, _, seen := simClient(t, sim.FaultUni303Paths)
	for i := 0; i < 3; i++ {
		ps, info, err := c.FEPorts(context.Background(), "101", a)
		if err != nil || len(ps) == 0 {
			t.Fatalf("round %d: no ports: %v (%s)", i, err, info)
		}
		if !strings.Contains(info, "/director + /director/{dir}/port") {
			t.Errorf("info %q", info)
		}
		for _, p := range ps {
			if !strings.HasPrefix(p.ID, "FA-") || !isWWPN(p.WWPN) {
				t.Errorf("port %+v", p)
			}
		}
	}
	// What was missing twice is not asked again within the hour.
	for k, n := range *seen {
		if (strings.HasSuffix(strings.SplitN(k, "?", 2)[0], "/ports") || strings.HasSuffix(strings.SplitN(k, "?", 2)[0], "/sloprovisioning/symmetrix/"+a+"/port")) && n > 2 {
			t.Errorf("%s asked %d times", k, n)
		}
	}
}

func TestIsMissingPath(t *testing.T) {
	c, a, _, _ := simClient(t, sim.FaultUni303Paths)
	var raw any
	err := c.http.GetJSON(context.Background(), "/univmax/rest/v1/systems/"+a+"/ports", &raw)
	if !isMissingPath(err) || !strings.Contains(err.Error(), "303") {
		t.Fatalf("303 not a missing path: %v", err)
	}
}

// Site 2026-12-10: "unread array SRDF and SnapVX ... HTTP 500".
func TestSite303Replication500(t *testing.T) {
	c, a, _, _ := simClient(t, sim.FaultUniRepl500)
	rep, err := c.Replication(context.Background(), "101", a, Replication{}, MaxRepSGs)
	if err != nil {
		t.Fatalf("the group and storage group lists failed but the per-group reads answer: %v", err)
	}
	if len(rep.SRDF) == 0 || len(rep.Snaps) == 0 || rep.Failed != 0 {
		t.Errorf("srdf %d snaps %d failed %d", len(rep.SRDF), len(rep.Snaps), rep.Failed)
	}
}

func TestSite303ReplicationAll500(t *testing.T) {
	c, a, n, _ := simClient(t, sim.FaultUniRepl500All)
	_, err := c.Replication(context.Background(), "101", a, Replication{}, MaxRepSGs)
	if err == nil || !is5xxErr(err) {
		t.Fatalf("want the 500, got %v", err)
	}
	if n.Load() > 6 {
		t.Errorf("%d calls for an array that answers 500 to everything", n.Load())
	}
	// noteRep says it once an hour, and keeps the devices "check first".
	col := NewCollector(c)
	now := time.Now()
	col.noteRep(a, err, now)
	said := col.repSt[a].said
	col.noteRep(a, err, now.Add(10*time.Minute))
	if !col.repSt[a].said.Equal(said) || said.IsZero() {
		t.Errorf("problem raised again within the hour")
	}
	if v := col.repReadSample(a, now); len(v) != 1 || v[0].Value != 0 {
		t.Errorf("replication_read: %+v", v)
	}
}

// Site 2026-12-10: "refused the data reduction fields on the storage group
// list, HTTP 400". Only the named field goes (else all optional ones), the
// list still loads, and the select that worked is asked first the next time.
func TestSite303Select400(t *testing.T) {
	for _, mode := range []string{sim.FaultUniSelect400, sim.FaultUniSelect400Plain} {
		t.Run(mode, func(t *testing.T) {
			c, a, _, seen := simClient(t, mode)
			ctx := context.Background()
			ids, dr, err := c.StorageGroups(ctx, a)
			if err != nil || len(ids) == 0 {
				t.Fatalf("storage groups: %v %d", err, len(ids))
			}
			base := "/univmax/rest/v1/systems/" + a + "/storage-groups?"
			if mode == sim.FaultUniSelect400 && (*seen)[base+"id,data_reduction_ratio,data_reduction_ratio_to_one,reducible_data_gb"] != 1 {
				t.Errorf("only the named field should go: %v", *seen)
			}
			if mode == sim.FaultUniSelect400Plain && (*seen)[base+"id"] != 1 {
				t.Errorf("no field named: all optional ones should go: %v", *seen)
			}
			_ = dr
			if _, _, err := c.StorageGroups(ctx, a); err != nil {
				t.Fatal(err)
			}
			full := "/univmax/rest/v1/systems/" + a + "/storage-groups?" + strings.Join(sgReductionFields, ",")
			if (*seen)[full] != 1 {
				t.Errorf("the refused select was asked %d times", (*seen)[full])
			}
			ps, info, err := c.FEPorts(ctx, "101", a)
			if err != nil || len(ps) == 0 {
				t.Fatalf("ports: %v (%s)", err, info)
			}
			vs, err := c.Volumes(ctx, a)
			if err != nil || len(vs) == 0 {
				t.Fatalf("volumes: %v", err)
			}
		})
	}
}

func TestNamedFields(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{"The attribute port_wwn is not valid", 1},
		{"unknown select wwn", 1}, // wwn only, not port_wwn
		{"nothing named", 0},
	} {
		got := namedFields(tc.body, []string{"wwn", "port_wwn", "identifier"})
		if len(got) != tc.want {
			t.Errorf("%q: %v", tc.body, got)
		}
	}
}
