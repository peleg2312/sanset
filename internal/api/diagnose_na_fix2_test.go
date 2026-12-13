package api

import (
	"strings"
	"testing"
)

// A full volume with the LUN taken offline: the verdict names the volume,
// says the LUN went offline, and the fix runs space, lun online, rescan
// from vCenter; the dead paths in the ESXi log are the effect.
func TestNAEMSVolumeFullLUNOffline(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	ev := func(name, cat, note string) DiagItem {
		return DiagItem{Name: name, Sub: "c1:vol_a, its volume (lun1)", Link: "#ems-" + cat,
			Checks: []Check{{Label: "Event", Unit: "text", State: "bad", Note: note}}}
	}
	lun := DiagItem{Name: "lun1", Sub: "NetApp c1, SVM svm1, volume vol_a",
		Checks: []Check{{Label: "Write latency", Unit: "ms", Now: f(24), Normal: f(0.6), State: "bad"}}}
	logHop := DiagHop{Key: "log", Layer: "ESXi log (syslog)", Items: []DiagItem{
		{Name: "path vmhba2:C0:T0:L4", Checks: []Check{{Label: "Paths dead or lost (last hour)", Now: f(1), State: "bad"}}},
		{Name: "path vmhba3:C0:T0:L4", Checks: []Check{{Label: "Paths dead or lost (last hour)", Now: f(1), State: "bad"}}},
		{Name: "device naa.x", Checks: []Check{{Label: "All paths down, device lost or volume lost (24 h)", Now: f(1), State: "bad"}}},
	}}
	for _, c := range []struct {
		name     string
		events   []DiagItem
		code     string
		title    []string
		next     []string
		noOnline bool
	}{
		{"full and offline, offline listed first", []DiagItem{ev("LUN.offline", "lun", "raised 22:43, still active"), ev("wafl.vol.full", "space", "raised 22:38, still active")},
			"na-ems-space", []string{"vol_a is full", "took LUN lun1 offline"}, []string{"volume modify -vserver svm1 -volume vol_a -size", "lun online -vserver svm1 -path /vol/vol_a/lun1", "vSphere Client", "volume autosize"}, false},
		{"full, LUN still online", []DiagItem{ev("wafl.vol.full", "space", "raised 22:38, still active")},
			"na-ems-space", []string{"vol_a is full"}, []string{"volume snapshot delete", "volume autosize"}, true},
		{"offline alone", []DiagItem{ev("LUN.offline", "lun", "raised 22:43, still active")},
			"na-ems-lun", []string{"took LUN lun1 offline"}, []string{"lun online -vserver svm1", "PowerCLI"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Diagnosis{Hops: []DiagHop{logHop, {Key: "na-lun", Items: []DiagItem{lun}}, {Key: "na-events", Items: c.events}}}
			var code, title, detail string
			var next []string
			set := func(key, cd, ti, de string, nx ...string) {
				if code == "" {
					code, title, detail, next = cd, ti, de, nx
				}
			}
			first := &d.Hops[2].Items[0]
			naEMSVerdict(d, &lun, &lun.Checks[0], first, &first.Checks[0], set)
			if code != c.code {
				t.Fatalf("code %s, want %s", code, c.code)
			}
			for _, w := range c.title {
				if !strings.Contains(title, w) {
					t.Errorf("title %q lacks %q", title, w)
				}
			}
			all := strings.Join(next, " | ")
			for _, w := range c.next {
				if !strings.Contains(all, w) {
					t.Errorf("next %q lacks %q", all, w)
				}
			}
			if c.noOnline && strings.Contains(all, "lun online") {
				t.Errorf("lun online without an offline event: %q", all)
			}
			if strings.Contains(all, "esxcli") {
				t.Errorf("esxcli in the fix: %q", all)
			}
			if !strings.Contains(detail, "The 2 dead paths and the lost device in the ESXi log are the effect") {
				t.Errorf("dead paths not explained as the effect: %q", detail)
			}
		})
	}
}

// naAfterExplain: the ESXi log's dead paths are tagged as the effect of a
// takeover; a finding under its limit leaves Evidence and is tagged in
// Also; a warning past its own limit is not called "under its limit".
func TestNAAfterExplain(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	link := Check{Label: "FC port link errors (worst minute, last hour)", Unit: "count", Now: f(2), Warn: 1, Bad: 5, State: "warn"}
	b2b := Check{Label: "Back-to-back consistency points", Unit: "%", Now: f(49), Warn: 2, Bad: 10, State: "bad"}
	inside := DiagHop{Key: "na-inside", Layer: "Inside the NetApp node", Items: []DiagItem{{Name: "n1", Checks: []Check{b2b, link}}}}
	tport := DiagHop{Key: "tport", Layer: "Array target ports", Why: "lif_b2: Link errors 2", Items: []DiagItem{{Name: "lif_b2", Checks: []Check{{Label: "Link errors", Now: f(2), Warn: 1, Bad: 5, State: "warn"}}}}}
	head := DiagHop{Key: "na-node", Layer: "NetApp node", Why: "n1: headroom 128%", Items: []DiagItem{{Name: "n1", Checks: []Check{{Label: "Node CPU headroom used", Unit: "%", Now: f(128), Warn: 85, Bad: 100, State: "warn"}}}}}
	logH := DiagHop{Key: "log", Layer: "ESXi log (syslog)", Why: "path x: Paths dead 1"}
	d := &Diagnosis{Hops: []DiagHop{logH, tport, head, inside}}
	v := Verdict{State: "cause", Case: "na-takeover", Layer: "na-inside",
		Evidence: []string{"The VM: write latency 26 ms", evidenceLine(inside.Items[0], b2b), evidenceLine(inside.Items[0], link)},
		Also:     []string{"ESXi log (syslog): path x: Paths dead 1", "Array target ports: lif_b2: Link errors 2", "NetApp node: n1: headroom 128%"}}
	naAfterExplain(d, &v)
	if len(v.Evidence) != 2 || strings.Contains(strings.Join(v.Evidence, "|"), "link errors") {
		t.Errorf("evidence %q: the link errors under their limit should go", v.Evidence)
	}
	want := []string{"effect of the takeover", "Link errors 2 (under its limit: not the cause)", "headroom 128%"}
	for i, w := range want {
		if !strings.Contains(v.Also[i], w) {
			t.Errorf("also[%d] %q lacks %q", i, v.Also[i], w)
		}
	}
	if strings.Contains(v.Also[2], "under its limit") {
		t.Errorf("a warning past its limit tagged under it: %q", v.Also[2])
	}
	if last := v.Also[len(v.Also)-1]; !strings.Contains(last, "FC port link errors") || !strings.Contains(last, "not the cause") {
		t.Errorf("moved evidence not in Also: %q", v.Also)
	}
}

// The aggregate page names a disk far busier than its peers, as the VM
// page's na-slow-disk does; disks busy together are not one slow disk.
func TestNADiskLagLine(t *testing.T) {
	if l := naDiskLagLine(map[string]float64{"1.1.5": 93, "1.1.1": 27, "1.1.2": 26, "1.1.3": 28}); l == nil || !strings.Contains(l.Text, "Disk 1.1.5 is 93% busy while its peers average 27%") || l.Tone != "crit" {
		t.Errorf("slow disk: %+v", l)
	}
	if l := naDiskLagLine(map[string]float64{"1.1.5": 88, "1.1.1": 84, "1.1.2": 86}); l != nil {
		t.Errorf("busy together named as one disk: %+v", l)
	}
}

// A RAID reconstruction on the aggregate is named beside the disks-busy
// verdict: steady work beside a culprit, the likely reason without one.
func TestNAReconText(t *testing.T) {
	d := &Diagnosis{Hops: []DiagHop{{Key: "na-ha", Items: []DiagItem{{Name: "aggr1_02",
		Checks: []Check{{Label: "RAID reconstruction", Unit: "text", State: "ok", Note: "rebuilding onto disk 1.0.11"}}}}}}}
	if s := naReconText(d, "aggr1_02", true); !strings.Contains(s, "rebuilding onto disk 1.0.11") || !strings.Contains(s, "does not explain the rise") {
		t.Errorf("with culprit: %q", s)
	}
	if s := naReconText(d, "aggr1_02", false); !strings.Contains(s, "likely reason") {
		t.Errorf("without culprit: %q", s)
	}
	if s := naReconText(d, "aggr1_01", false); s != "" {
		t.Errorf("other aggregate: %q", s)
	}
}
