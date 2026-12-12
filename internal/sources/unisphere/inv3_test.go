package unisphere

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// invSim runs one collector cycle against sansim unisphere-1 with the given
// fault modes; it returns the arrays read and how many answers were 400.
func invSim(t *testing.T, modes ...string) (map[string]ArrayInventory, *Collector, int64) {
	t.Helper()
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	if len(modes) > 0 {
		if err := e.SetFaults(strings.Join(modes, ",")); err != nil {
			t.Fatal(err)
		}
	}
	var refused atomic.Int64
	h := e.Unisphere(0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code == http.StatusBadRequest {
			refused.Add(1)
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	if _, err := col.Cycle(context.Background(), time.Now()); err != nil && !sched.IsPartial(err) {
		t.Fatalf("cycle: %v", err)
	}
	return col.good, col, refused.Load()
}

// sansim unisphere-paging: every enhanced list comes in pages. Before the
// fix SANset read page 1 only: about two thirds of each array's devices had
// no NAA, its storage groups, masking views and ports were cut the same way.
func TestInventorySimPaging(t *testing.T) {
	want, _, _ := invSim(t)
	got, _, _ := invSim(t, sim.FaultUniPaging)
	if len(want) == 0 || len(got) != len(want) {
		t.Fatalf("arrays: %d paged, %d plain", len(got), len(want))
	}
	for a, w := range want {
		g := got[a]
		if len(g.Volumes) != len(w.Volumes) {
			t.Errorf("array %s: %d of %d volumes read", a, len(g.Volumes), len(w.Volumes))
		}
		for _, v := range g.Volumes {
			if v.NAA == "" || v.NAAFrom == "derived" {
				t.Errorf("array %s device %s: NAA %q from %q", a, v.ID, v.NAA, v.NAAFrom)
				break
			}
		}
		if len(g.Ports) != len(w.Ports) {
			t.Errorf("array %s: %d of %d front-end ports", a, len(g.Ports), len(w.Ports))
		}
		if w.Masking != nil && (g.Masking == nil || len(g.Masking.Views) != len(w.Masking.Views) || len(g.Masking.PortGroups) != len(w.Masking.PortGroups)) {
			t.Errorf("array %s: masking %+v of %d views", a, g.Masking, len(w.Masking.Views))
		}
	}
}

// sansim unisphere-strict-select: the 10.1-10.3 volume attributes. Before
// the fix every array's hourly volume read asked for allocated_percent,
// got a 400, read the metadata and asked again (3 calls, a warning per
// array per hour) and reclaim had no space held for any PowerMax device.
func TestInventorySimStrictSelect(t *testing.T) {
	got, col, refused := invSim(t, sim.FaultUniStrictSelect)
	if refused != 0 {
		t.Errorf("%d refused calls, want 0", refused)
	}
	if len(got) == 0 {
		t.Fatal("no arrays read")
	}
	for a, ai := range got {
		alloc := 0
		for _, v := range ai.Volumes {
			if v.AllocBytes != nil && *v.AllocBytes > 0 && *v.AllocBytes <= v.SizeBytes {
				alloc++
			}
			if v.NAA == "" || len(v.SGs) == 0 && alloc == 0 {
				t.Errorf("array %s device %+v", a, v)
				break
			}
		}
		if alloc < len(ai.Volumes)*9/10 {
			t.Errorf("array %s: %d of %d devices with the space they hold", a, alloc, len(ai.Volumes))
		}
	}
	_ = col
}

// A select refused once is remembered: the next hour asks with the one
// that worked, not 400 + metadata + retry again for every array.
func TestVolumeSelectRemembered(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var calls, refused atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/volumes/metadata"):
			w.Write([]byte(`[{"name":"id"},{"name":"wwn"},{"name":"cap_gb"}]`))
		case strings.Contains(r.URL.Query().Get("select"), "identifier"):
			refused.Add(1)
			w.WriteHeader(400)
			w.Write([]byte(`{"message":"Invalid select","httpStatusCode":400,"errorCode":0}`))
		default:
			json.NewEncoder(w).Encode(map[string]any{"volumes": []any{map[string]any{"id": "00001", "wwn": "60000970000120000001533030303031", "cap_gb": 1}}})
		}
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"000120000001", "000120000002", "000120000003"} {
		vs, err := c.Volumes(context.Background(), a)
		if err != nil || len(vs) != 1 || vs[0].NAA == "" {
			t.Fatalf("%s: %v %+v", a, err, vs)
		}
	}
	if refused.Load() != 1 || calls.Load() != 5 {
		t.Errorf("%d calls, %d refused; want 5 and 1", calls.Load(), refused.Load())
	}
}

func TestListPage(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		n        int
		ok       bool
		tok      string
		rem      int
	}{
		{"bare", `[{"id":"a"},{"id":"b"}]`, 2, true, "", 0},
		{"paged", `{"volumes":[{"id":"a"}],"paging":{"resume_token":"t1","total_instances":"3","remaining_instances":2}}`, 1, true, "t1", 2},
		{"null next to list", `{"paging":null,"storage_groups":[{"id":"a"},{"id":"b"}]}`, 2, true, "", 0},
		{"warnings next to list", `{"warnings":["x","y","z"],"hosts":[{"id":"a"}]}`, 1, true, "", 0},
		{"one bad item", `{"ports":[{"id":"a"},"junk",null,{"id":"b"}]}`, 2, true, "", 0},
		{"empty list", `{"volumes":[]}`, 0, true, "", 0},
		{"no list", `{"message":"Not ready"}`, 0, false, "", 0},
		{"resultList", `{"resultList":{"result":[{"id":"a"}]}}`, 1, true, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, items, pg, ok := listPage(json.RawMessage(tc.in))
			if ok != tc.ok || len(items) != tc.n || pg.Token != tc.tok || pg.Remaining != tc.rem {
				t.Errorf("ok %v items %d paging %+v", ok, len(items), pg)
			}
		})
	}
}

// A resume_token that repeats ends the read with an error (last good kept),
// not an endless loop.
func TestGetListLoopingToken(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"volumes":[{"id":"00001"}],"paging":{"resume_token":"same","total_instances":5,"remaining_instances":4}}`))
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, _ := New(src, nil)
	var raw json.RawMessage
	err := c.getList(context.Background(), "/univmax/rest/v1/systems/x/volumes", &raw)
	if err == nil || !strings.Contains(err.Error(), "resume_token repeats") || calls.Load() != 2 {
		t.Errorf("err %v after %d calls", err, calls.Load())
	}
}

// Front-end ports or masking views that cannot be read are said in the
// cycle's error (Settings > Sources, probe), not only in the log: before,
// an array whose port list failed every hour showed no FE ports and no
// reason anywhere but the collector log.
func TestPortsFailureSaid(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	e := sim.New(sim.Small, 1)
	h := e.Unisphere(0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ports") || strings.HasSuffix(r.URL.Path, "/port") || strings.HasSuffix(r.URL.Path, "/masking-views") || strings.HasSuffix(r.URL.Path, "/maskingview") {
			http.Error(w, `{"message":"Access denied","httpStatusCode":403,"errorCode":0}`, http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	_, err = col.Cycle(context.Background(), time.Now())
	if err == nil || !sched.IsPartial(err) || !strings.Contains(err.Error(), "front-end ports not read") || !strings.Contains(err.Error(), "masking views not read") {
		t.Errorf("cycle err %v, want a partial saying ports and masking were not read", err)
	}
}

// A release that sends a resume_token and a total but no remaining count:
// the list was cut after the first page without a word (inventory short by
// everything past page one). The next pages are asked for while the total
// says objects are missing, and an empty last page ends the read.
func TestGetListNoRemainingCount(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, tc := range []struct {
		name  string
		total string
		want  int
	}{{"total known", `,"total_instances":3`, 3}, {"total unknown", ``, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch r.URL.Query().Get("resume_token") {
				case "":
					w.Write([]byte(`{"volumes":[{"id":"1"},{"id":"2"}],"paging":{"resume_token":"t1"` + tc.total + `}}`))
				case "t1":
					w.Write([]byte(`{"volumes":[{"id":"3"}],"paging":{"resume_token":"t2"` + tc.total + `}}`))
				default:
					w.Write([]byte(`{"volumes":[],"paging":{"resume_token":"t2"` + tc.total + `}}`))
				}
			}))
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			c, _ := New(src, nil)
			var raw json.RawMessage
			if err := c.getList(context.Background(), "/univmax/rest/v1/systems/x/volumes", &raw); err != nil {
				t.Fatal(err)
			}
			var items []json.RawMessage
			json.Unmarshal(raw, &items)
			if len(items) != tc.want {
				t.Errorf("read %d objects, want %d (%d calls)", len(items), tc.want, calls.Load())
			}
		})
	}
}

// Arrays typed in the config as "197900123" or " 000197900124 " are the arrays
// the server lists as 12 digits: one key everywhere.
func TestConfiguredArraysNormalised(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	src := testSource("http://127.0.0.1:1")
	src.Unisphere.Arrays = []string{"197900123", " 000197900124 ", "", "VMAX-1"}
	c, _ := New(src, nil)
	got, err := c.Arrays(context.Background(), "101")
	want := []string{"000197900123", "000197900124", "VMAX-1"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v want %v", got, err, want)
	}
	got2, _, _ := c.ArraysAny(context.Background(), Version{})
	if !slices.Equal(got2, want) {
		t.Errorf("ArraysAny %v", got2)
	}
}
