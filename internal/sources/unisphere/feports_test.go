package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// Port list shapes a real Unisphere 10.x may send (site bug 2026-12-09).
func TestParsePortShapes(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      []Port
	}{
		{"id and identifier", `[{"id":"FA-1D:4","identifier":"5000097300A01004"}]`,
			[]Port{{"FA-1D:4", "50:00:09:73:00:a0:10:04"}}},
		{"director_id + numeric port_id, wwn_port_name, null next to list", `{"warnings":null,"count":2,"ports":[{"director_id":"OR-1C","port_id":4,"wwn_port_name":"50:00:09:73:00:A0:10:04"},{"director_id":"SE-1E","port_id":0,"identifier":"iqn.1992-04.com.emc:6000"}]}`,
			[]Port{{"OR-1C:4", "50:00:09:73:00:a0:10:04"}}},
		{"wrapped symmetrixPort with key", `{"symmetrixPort":[{"symmetrixPort":{"symmetrixPortKey":{"directorId":"FA-2D","portId":"5"},"identifier":"0x5000097300a01045","wwn_node":"50000973000a0100"}}]}`,
			[]Port{{"FA-2D:5", "50:00:09:73:00:a0:10:45"}}},
		{"iterator resultList", `{"id":"it1","count":1,"resultList":{"result":[{"id":"FN-1D:6","port_wwn":"nn-0x50000973000a0100:pn-0x5000097300a01006"}],"from":1,"to":1}}`,
			[]Port{{"FN-1D:6", "50:00:09:73:00:a0:10:06"}}},
		{"short id with director", `[{"id":"1D:4","director_id":"FA-1D","wwpn":"5000097300a01004"}]`,
			[]Port{{"FA-1D:4", "50:00:09:73:00:a0:10:04"}}},
		{"empty", `{"count":0,"ports":[]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ps, st := parsePortsStat([]byte(tc.raw))
			if len(ps) != len(tc.want) {
				t.Fatalf("got %+v (%s)", ps, st.String("x"))
			}
			for i := range ps {
				if ps[i] != tc.want[i] {
					t.Errorf("port %d: %+v, want %+v", i, ps[i], tc.want[i])
				}
			}
		})
	}
}

func TestFrontEndDirector(t *testing.T) {
	for id, want := range map[string]bool{"FA-1D:4": true, "OR-1C:0": true, "FN-2D:6": true, "DF-1C:2": false, "RF-3E:8": false, "SE-1E:0": false} {
		if got := frontEndDirector(id); got != want {
			t.Errorf("%s: %v", id, got)
		}
	}
}

// The collector and FEPorts against sansim's port modes: every array of
// unisphere-1 gets its front-end ports and the probe line says from where.
func TestFEPortsSimFaults(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, tc := range []struct{ mode, from string }{
		{sim.FaultUniPortsShape, "from /systems/"},
		{sim.FaultUniPortsClassic, "from classic"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := sim.New(sim.Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(e.Unisphere(0))
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			src.Unisphere.Categories = []string{"StorageGroup"}
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := NewCollector(c)
			if _, err := col.Cycle(context.Background(), time.Now()); err != nil && !sched.IsPartial(err) {
				t.Fatal(err)
			}
			if len(col.good) == 0 {
				t.Fatal("no arrays read")
			}
			for a, ai := range col.good {
				if len(ai.Ports) == 0 {
					t.Errorf("array %s: no front-end ports (%s)", a, c.PortInfo(a))
					continue
				}
				if p := ai.Ports[0]; !strings.HasPrefix(p.ID, "FA-") || !isWWPN(p.WWPN) {
					t.Errorf("array %s: port %+v", a, p)
				}
				for _, p := range ai.Ports {
					if !strings.HasPrefix(p.ID, "FA-") {
						t.Errorf("array %s: not a front-end port %+v", a, p)
					}
				}
				if info := c.PortInfo(a); !strings.Contains(info, tc.from) {
					t.Errorf("array %s: info %q, want %q", a, info, tc.from)
				}
			}
		})
	}
}

// Port details: Unisphere 10.x serves them only under /system (site
// 2026-12-10: every OR port without a WWPN while SANset asked the 9.x
// sloprovisioning path); a 9.x Unisphere without /system still works.
func TestClassicPortDetailPaths(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	const arr = "000120000001"
	detail := `{"symmetrixPort":{"symmetrixPortKey":{"directorId":"OR-3C","portId":"4"},"identifier":"5000097300a03c04","type":"FibreChannel"}}`
	for _, tc := range []struct {
		name     string
		sys, slo bool // which path serves the details
		from     string
	}{
		{"10.x: /system only", true, false, "+ system/director"},
		{"9.x: sloprovisioning only", false, true, "+ sloprovisioning/director"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/"+arr+"/port", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"symmetrixPortKey":[{"directorId":"OR-3C","portId":"4"},{"directorId":"DF-1C","portId":"2"}]}`))
			})
			serve := func(on bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if !on {
						http.Error(w, `{"message":"HTTP 404 Not Found"}`, http.StatusNotFound)
						return
					}
					w.Write([]byte(detail))
				}
			}
			mux.HandleFunc("GET /univmax/restapi/101/system/symmetrix/"+arr+"/director/OR-3C/port/4", serve(tc.sys))
			mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/"+arr+"/director/OR-3C/port/4", serve(tc.slo))
			srv := httptest.NewServer(mux)
			defer srv.Close()
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			ps, info, err := c.portsClassic(context.Background(), "101", arr, 10)
			if err != nil || len(ps) != 1 || ps[0].ID != "OR-3C:4" || ps[0].WWPN != "50:00:09:73:00:a0:3c:04" {
				t.Fatalf("ports %+v err %v (%s)", ps, err, info)
			}
			if !strings.Contains(info, tc.from) {
				t.Errorf("info %q, want %q", info, tc.from)
			}
		})
	}
}
