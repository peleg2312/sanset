package ocp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const pmNAA = "naa.60000970000197901226533032304146"

func vec(t *testing.T, s string) *promVector {
	var v promVector
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

func TestParseNodePaths(t *testing.T) {
	v := vec(t, `{"status":"success","data":{"result":[
	 {"metric":{"instance":"worker-1","device":"sdb","path":"pci-0000:3b:00.0-fc-0x5000097300a1b005-lun-3","serial":"60000970000197901226533032304146","wwn":"0x6000097000019790"},"value":[1,"1"]},
	 {"metric":{"instance":"worker-1","device":"sdc","path":"pci-0000:d8:00.0-fc-0x5000097300a1b009-lun-3","serial":"60000970000197901226533032304146"},"value":[1,"1"]},
	 {"metric":{"instance":"worker-1","device":"sdc","path":"pci-0000:d8:00.0-fc-0x5000097300a1b009-lun-3","serial":"60000970000197901226533032304146"},"value":[1,"1"]},
	 {"metric":{"instance":"worker-1","device":"dm-3","uuid":"mpath-360000970000197901226533032304146"},"value":[1,"1"]},
	 {"metric":{"instance":"10.0.0.2:9100","device":"sdb","path":"ip-10.1.2.3:3260-iscsi-iqn.1992-08.com.netapp:sn.1-lun-0","serial":"3600a098038303053453f4b2d4a6f5a41"},"value":[1,"1"]},
	 {"metric":{"instance":"worker-1","device":"sda","path":"pci-0000:00:17.0-ata-1","serial":"S3Z9NB0K123"},"value":[1,"1"]},
	 {"metric":{"instance":"worker-1","device":"dm-0","uuid":"LVM-abc"},"value":[1,"1"]}
	]}}`)
	got, err := ParseNodePaths(v)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Node != "10.0.0.2" || got[0].NAA != "naa.600a098038303053453f4b2d4a6f5a41" || len(got[0].Paths) != 1 || got[0].MPath {
		t.Errorf("iscsi: %+v", got[0])
	}
	if got[1].Node != "worker-1" || got[1].NAA != pmNAA || len(got[1].Paths) != 2 || !got[1].MPath {
		t.Errorf("fc: %+v", got[1])
	}
	if _, err := ParseNodePaths(vec(t, `{"status":"error","errorType":"bad_data","error":"parse error"}`)); err == nil {
		t.Error("error answer read as success")
	}
}

func TestParseNodeLat(t *testing.T) {
	v := vec(t, `{"status":"success","data":{"result":[
	 {"metric":{"instance":"worker-1","device":"dm-3","uuid":"mpath-360000970000197901226533032304146","m":"await"},"value":[1765540800,"18.25"]},
	 {"metric":{"instance":"worker-1","device":"dm-3","uuid":"mpath-360000970000197901226533032304146","m":"iops"},"value":[1765540800,"312"]},
	 {"metric":{"instance":"worker-1","device":"dm-4","uuid":"mpath-360000970000197901226533032304147","m":"await"},"value":[1765540800,"NaN"]},
	 {"metric":{"instance":"worker-1","device":"dm-0","uuid":"LVM-x","m":"await"},"value":[1765540800,"3"]}
	]}}`)
	ss, err := ParseNodeLat(v, "ocp-1")
	if err != nil || len(ss) != 2 {
		t.Fatalf("%v %+v", err, ss)
	}
	for _, s := range ss {
		if !s.Time.Equal(time.Unix(1765540800, 0)) {
			t.Errorf("not the source time: %v", s.Time)
		}
	}
}

func TestNodeQueries(t *testing.T) {
	for _, q := range []string{NodePathsQuery(`cluster="a"`), NodeLatQuery(`{cluster="a"}`)} {
		if strings.Count(q, `cluster="a"`) < 2 || strings.Count(q, "(") != strings.Count(q, ")") {
			t.Errorf("query %s", q)
		}
	}
	if !strings.Contains(NodeLatQuery(""), ">= 20") {
		t.Error("no IOPS floor")
	}
}

func TestFenceTaint(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"node.kubernetes.io/out-of-service=nodeshutdown:NoExecute"}, "node.kubernetes.io/out-of-service"},
		{[]string{"offline.vxflexos.storage.dell.com:NoSchedule"}, "offline.vxflexos.storage.dell.com"},
		{[]string{"podmon.dellemc.com/driver:NoSchedule"}, "podmon.dellemc.com/driver"},
		{[]string{"node-role.kubernetes.io/master:NoSchedule", "node.kubernetes.io/unreachable:NoExecute"}, ""},
	} {
		if got := FenceTaint(c.in); got != c.want {
			t.Errorf("%v: %q want %q", c.in, got, c.want)
		}
	}
}

func TestStaleAttach(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	mk := func(at time.Time, podNode string) *Inventory {
		return &Inventory{Collected: at, PVs: []PV{{Name: "pv1", Driver: "d", Handle: "h", Phase: "Bound", Nodes: []string{podNode}}},
			Nodes: []Node{{Name: "a", Attached: []string{AttachKey("d", "h")}}, {Name: "b"}}}
	}
	first := mk(t0, "b")
	staleAttach(first, nil, true)
	if first.StaleAttach["a|pv1"] != t0 {
		t.Fatalf("first: %v", first.StaleAttach)
	}
	second := mk(t0.Add(time.Hour), "b")
	staleAttach(second, first, true)
	if second.StaleAttach["a|pv1"] != t0 {
		t.Errorf("first seen not kept: %v", second.StaleAttach)
	}
	cached := mk(t0.Add(2*time.Hour), "a") // nodes from the cache: carried, not judged
	staleAttach(cached, second, false)
	if cached.StaleAttach["a|pv1"] != t0 {
		t.Errorf("not carried: %v", cached.StaleAttach)
	}
	fine := mk(t0.Add(3*time.Hour), "a")
	staleAttach(fine, cached, true)
	if len(fine.StaleAttach) != 0 {
		t.Errorf("pod on the node: %v", fine.StaleAttach)
	}
}
