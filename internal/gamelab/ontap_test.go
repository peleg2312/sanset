package gamelab

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestGamelabONTAP(t *testing.T) {
	cases := []struct {
		name    string
		a       Action
		before  State
		changed func(o *sim.LabONTAP) bool
		back    func(o *sim.LabONTAP) bool
		reqs    []string // the changing requests, in order (ids from the fake)
	}{
		{
			name:   "lun qos on a LUN without policy",
			a:      act("ontap-lun-qos", "lab-ntap-01", "svm", "svm_lab", "path", "/vol/lab_vol1/lun1", "iops", "100", "policy", "gd_pol_1"),
			before: State{"qos_policy": "", "lun_uuid": "lun-0001", "policy_existed": "false"},
			changed: func(o *sim.LabONTAP) bool {
				return o.LUNPolicy("/vol/lab_vol1/lun1") == "gd_pol_1" && o.HasPolicy("gd_pol_1")
			},
			back: func(o *sim.LabONTAP) bool { return o.LUNPolicy("/vol/lab_vol1/lun1") == "" && !o.HasPolicy("gd_pol_1") },
			reqs: []string{
				`POST /api/storage/qos/policies {"fixed":{"max_throughput_iops":100},"name":"gd_pol_1","svm":{"name":"svm_lab"}}`,
				`PATCH /api/storage/luns/lun-0001 {"qos_policy":{"name":"gd_pol_1"}}`,
				`PATCH /api/storage/luns/lun-0001 {"qos_policy":{"name":"gd_pol_1"}}`, // the second Apply
				`PATCH /api/storage/luns/lun-0001 {"qos_policy":{"name":""}}`,
				`DELETE /api/storage/qos/policies/qos-g0001`,
			},
		},
		{
			name:    "lun qos on a LUN with its own policy",
			a:       act("ontap-lun-qos", "lab-ntap-01", "svm", "svm_lab", "path", "/vol/lab_vol1/lun2", "iops", "50", "policy", "gd_pol_2"),
			before:  State{"qos_policy": "pg_gold", "lun_uuid": "lun-0002", "policy_existed": "false"},
			changed: func(o *sim.LabONTAP) bool { return o.LUNPolicy("/vol/lab_vol1/lun2") == "gd_pol_2" },
			back: func(o *sim.LabONTAP) bool {
				return o.LUNPolicy("/vol/lab_vol1/lun2") == "pg_gold" && o.HasPolicy("pg_gold")
			},
			reqs: []string{
				`POST /api/storage/qos/policies {"fixed":{"max_throughput_iops":50},"name":"gd_pol_2","svm":{"name":"svm_lab"}}`,
				`PATCH /api/storage/luns/lun-0002 {"qos_policy":{"name":"gd_pol_2"}}`,
				`PATCH /api/storage/luns/lun-0002 {"qos_policy":{"name":"gd_pol_2"}}`,
				`PATCH /api/storage/luns/lun-0002 {"qos_policy":{"name":"pg_gold"}}`,
				`DELETE /api/storage/qos/policies/qos-g0001`,
			},
		},
		{
			name:    "lun qos reusing a policy that existed: never deleted",
			a:       act("ontap-lun-qos", "lab-ntap-01", "svm", "svm_lab", "path", "/vol/lab_vol1/lun1", "iops", "100", "policy", "pg_gold"),
			before:  State{"qos_policy": "", "lun_uuid": "lun-0001", "policy_existed": "true"},
			changed: func(o *sim.LabONTAP) bool { return o.LUNPolicy("/vol/lab_vol1/lun1") == "pg_gold" },
			back:    func(o *sim.LabONTAP) bool { return o.LUNPolicy("/vol/lab_vol1/lun1") == "" && o.HasPolicy("pg_gold") },
			reqs: []string{
				`PATCH /api/storage/luns/lun-0001 {"qos_policy":{"name":"pg_gold"}}`,
				`PATCH /api/storage/luns/lun-0001 {"qos_policy":{"name":"pg_gold"}}`,
				`PATCH /api/storage/luns/lun-0001 {"qos_policy":{"name":""}}`,
			},
		},
		{
			name:    "fc lif down",
			a:       act("ontap-lif-admin", "lab-ntap-01", "svm", "svm_lab", "lif", "lab_fc_02", "state", "down"),
			before:  State{"enabled": "true"},
			changed: func(o *sim.LabONTAP) bool { return !o.LIFEnabled("lab_fc_02") },
			back:    func(o *sim.LabONTAP) bool { return o.LIFEnabled("lab_fc_02") },
			reqs: []string{
				`PATCH /api/network/fc/interfaces/lif-0002 {"enabled":false}`,
				`PATCH /api/network/fc/interfaces/lif-0002 {"enabled":false}`,
				`PATCH /api/network/fc/interfaces/lif-0002 {"enabled":true}`,
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := sim.NewLabONTAP()
			srv := httptest.NewTLSServer(o)
			defer srv.Close()
			ex, err := New(labSys("lab-ntap-01", ONTAP, srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			b := roundTrip(t, ex, c.a, func() bool { return c.changed(o) })
			if !reflect.DeepEqual(b, c.before) {
				t.Errorf("before = %v, want %v", b, c.before)
			}
			if !c.back(o) {
				t.Error("state not back after undo")
			}
			if got := o.Requests(); !reflect.DeepEqual(got, c.reqs) {
				t.Errorf("requests:\n got %q\nwant %q", got, c.reqs)
			}
		})
	}
}

func TestGamelabONTAPPreviewAndErrors(t *testing.T) {
	o := sim.NewLabONTAP()
	srv := httptest.NewTLSServer(o)
	defer srv.Close()
	ex, _ := New(labSys("lab-ntap-01", ONTAP, srv.URL))
	a := act("ontap-lun-qos", "lab-ntap-01", "svm", "svm_lab", "path", "/vol/lab_vol1/lun1", "iops", "100", "policy", "gd_pol_1")
	p, err := ex.Preview(a)
	if err != nil {
		t.Fatal(err)
	}
	want := `PATCH /api/storage/luns/<uuid of /vol/lab_vol1/lun1> {"qos_policy":{"name":"gd_pol_1"}}`
	if len(p.Calls) != 2 || p.Calls[1] != want || len(p.Undo) != 2 {
		t.Errorf("preview %+v", p)
	}
	if len(o.Requests()) != 0 {
		t.Error("preview made a call")
	}
	// A missing LUN, and a wrong password that never shows in the error.
	if _, err := ex.Read(context.Background(), act("ontap-lun-qos", "", "svm", "svm_lab", "path", "/vol/lab_vol1/nope", "iops", "1", "policy", "p")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing LUN: %v", err)
	}
	bad := labSys("lab-ntap-01", ONTAP, srv.URL)
	bad.Password = "s3cret-wrong"
	exb, _ := New(bad)
	_, err = exb.Read(context.Background(), a)
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("wrong password: %v", err)
	}
	// Undo without a before state refuses.
	if err := ex.Undo(context.Background(), a, State{"qos_policy": ""}); err == nil {
		t.Error("undo without policy_existed should refuse")
	}
	if err := ex.Undo(context.Background(), a, State{"qos_policy": "x;y", "policy_existed": "false"}); err == nil {
		t.Error("undo with a bad before policy should refuse")
	}
}
