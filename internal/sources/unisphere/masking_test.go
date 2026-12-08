package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// TestMasking reads masking views, port groups and initiator groups through
// the enhanced API (with a refused select, as an older 10.x may) and through
// the classic sloprovisioning fallback (enhanced objects answer 404).
func TestMasking(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	enhanced := map[string]string{
		"masking-views": `{"count":2,"masking_views":[{"id":"MV_esx1","storage_group_id":"SG1","port_group_id":"PG_2","host_id":"IH_esx1"},
			{"id":"MV_CL1","storage_group":{"id":"SG1"},"port_group":{"id":"PG_4"},"host_group_id":"HG_CL1"}]}`,
		"port-groups": `[{"id":"PG_2","ports":[{"id":"FA-1D:4"},{"id":"FA-1D:5"}]},{"id":"PG_4","ports":["FA-1D:4","FA-2D:4","fa-1d:5","FA-2D:5"]}]`,
		"hosts":       `[{"id":"IH_esx1","initiators":["10000090FA000001",{"id":"10:00:00:90:fa:00:00:02"},"iqn.1998-01.com.vmware:esx1"]},{"id":"IH_esx2","initiators":["FA-1D:4:10000090fa000003"]}]`,
		"host-groups": `[{"id":"HG_CL1","hosts":[{"id":"IH_esx2"}]}]`,
	}
	classic := map[string]string{
		"maskingview":         `{"maskingViewId":["MV_esx1","MV_CL1"]}`,
		"maskingview/MV_esx1": `{"maskingView":[{"maskingViewId":"MV_esx1","hostId":"IH_esx1","portGroupId":"PG_2","storageGroupId":"SG1"}]}`,
		"maskingview/MV_CL1":  `{"maskingViewId":"MV_CL1","hostGroupId":"HG_CL1","portGroupId":"PG_4","storageGroupId":"SG1"}`,
		"portgroup/PG_2":      `{"portGroup":[{"portGroupId":"PG_2","symmetrixPortKey":[{"directorId":"FA-1D","portId":"4"},{"directorId":"FA-1D","portId":"5"}]}]}`,
		"portgroup/PG_4":      `{"portGroupId":"PG_4","symmetrixPortKey":[{"directorId":"FA-1D","portId":"FA-1D:4"},{"directorId":"FA-2D","portId":"4"},{"directorId":"FA-1D","portId":"5"},{"directorId":"FA-2D","portId":"5"}]}`,
		"host/IH_esx1":        `{"hostId":"IH_esx1","initiator":["10000090fa000001","10000090fa000002"]}`,
		"hostgroup/HG_CL1":    `{"hostGroupId":"HG_CL1","host":[{"hostId":"IH_esx2","initiator":["10000090fa000003"]}]}`,
	}
	want := Masking{
		Views:      []MaskingView{{ID: "MV_CL1", SG: "SG1", PG: "PG_4", IG: "HG_CL1"}, {ID: "MV_esx1", SG: "SG1", PG: "PG_2", IG: "IH_esx1"}},
		PortGroups: []PortGroup{{ID: "PG_2", Ports: []string{"FA-1D:4", "FA-1D:5"}}, {ID: "PG_4", Ports: []string{"FA-1D:4", "FA-1D:5", "FA-2D:4", "FA-2D:5"}}},
		Initiators: []InitiatorGroup{{ID: "HG_CL1", WWPNs: []string{"10:00:00:90:fa:00:00:03"}}, {ID: "IH_esx1", WWPNs: []string{"10:00:00:90:fa:00:00:01", "10:00:00:90:fa:00:00:02"}}},
	}
	for _, tc := range []struct {
		name        string
		hasEnh      bool
		wantClassic bool
	}{{"enhanced", true, false}, {"classic", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("non-GET %s", r.URL.Path)
				}
				if rest, ok := strings.CutPrefix(r.URL.Path, "/univmax/rest/v1/systems/A1/"); ok && tc.hasEnh {
					if r.URL.Query().Get("select") != "" && rest == "masking-views" {
						http.Error(w, `{"message":"invalid select"}`, http.StatusBadRequest)
						return
					}
					if b, ok := enhanced[rest]; ok {
						w.Write([]byte(b))
						return
					}
				}
				if rest, ok := strings.CutPrefix(r.URL.Path, "/univmax/restapi/101/sloprovisioning/symmetrix/A1/"); ok {
					if b, ok := classic[rest]; ok {
						w.Write([]byte(b))
						return
					}
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()
			c, err := New(testSource(srv.URL), nil)
			if err != nil {
				t.Fatal(err)
			}
			cache := maskCache{}
			m, err := c.Masking(context.Background(), "101", "A1", cache)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(m, want) {
				t.Errorf("masking\n got %+v\nwant %+v", m, want)
			}
			if c.classicMasking.Load() != tc.wantClassic {
				t.Errorf("classic %v", c.classicMasking.Load())
			}
			if tc.wantClassic {
				// The next hour reads the views again; port groups and hosts come from the cache.
				before := c.http.Stats().Calls
				if m2, err := c.Masking(context.Background(), "101", "A1", cache); err != nil || !reflect.DeepEqual(m2, want) {
					t.Errorf("second read %+v %v", m2, err)
				}
				if n := c.http.Stats().Calls - before; n != 3 {
					t.Errorf("second read: %d calls, want 3 (list + 2 views)", n)
				}
			}
		})
	}
}
