package events

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name, host, app, msg            string
		kind, naa, path, port, code, ds string
	}{
		{"queue full", "esx-01", "vmkernel", `cpu3:2097654)NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c2a3b6c8, 2099140) to dev "naa.60000970000197900123533030303141" on path "vmhba2:C0:T1:L5" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE`,
			KQueueFull, "naa.60000970000197900123533030303141", "vmhba2:C0:T1:L5", "", "H:0x0 D:0x28 P:0x0", ""},
		{"busy", "esx-01", "vmkernel", `NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x28 (0x4, 1) to dev "naa.600a098038303053453f463045727a2f" on path "vmhba3:C0:T0:L1" Failed: H:0x0 D:0x8 P:0x0`,
			KQueueFull, "naa.600a098038303053453f463045727a2f", "vmhba3:C0:T0:L1", "", "H:0x0 D:0x8 P:0x0", ""},
		{"unit attention", "esx-01", "vmkernel", `ScsiDeviceIO: 4325: Cmd(0x45d8c) 0x2a, CmdSN 0x1 from world 1 to dev "naa.60000970000197900123533030303141" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0x6 0x29 0x0.`,
			KSense, "naa.60000970000197900123533030303141", "", "", "H:0x0 D:0x2 P:0x0 sense 0x6 0x29 0x0", ""},
		{"abort", "esx-02", "vmkernel", `NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8, 1) to dev "naa.60000970000197900123533030303142" on path "vmhba2:C0:T1:L6" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL`,
			KAbort, "naa.60000970000197900123533030303142", "vmhba2:C0:T1:L6", "", "H:0x5 D:0x0 P:0x0", ""},
		{"reset", "esx-02", "vmkernel", `ScsiDeviceIO: 4325: Cmd(0x45d8c) 0x2a, CmdSN 0x1 from world 1 to dev "naa.60000970000197900123533030303142" failed H:0x8 D:0x0 P:0x0 Cancelled from device layer. Cmd count Active:2 Queued:0`,
			KAbort, "naa.60000970000197900123533030303142", "", "", "H:0x8 D:0x0 P:0x0", ""},
		{"state in doubt", "esx-02", "vmkernel", `WARNING: NMP: nmp_DeviceRequestFastDeviceProbe:237: NMP device "naa.60000970000197900123533030303142" state in doubt; requested fast path state update...`,
			KAbort, "naa.60000970000197900123533030303142", "", "", "", ""},
		{"power-on reset", "esx-02", "vmkernel", `ScsiDeviceIO: 3463: Power-on Reset occurred on naa.60000970000197900123533030303142`,
			KAbort, "naa.60000970000197900123533030303142", "", "", "", ""},
		{"thin soft threshold", "esx-04", "vmkernel", `ScsiDeviceIO: 4325: Cmd(0x45d8c) 0x2a, CmdSN 0x1 from world 1 to dev "naa.60000970000197900123533030303144" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0x6 0x38 0x7.`,
			KThinProv, "naa.60000970000197900123533030303144", "", "", "thin soft threshold H:0x0 D:0x2 P:0x0 sense 0x6 0x38 0x7", ""},
		{"thin atquota vob", "esx-04", "vobd", `[esx.problem.scsi.device.thinprov.atquota] Space utilization on thin-provisioned device naa.60000970000197900123533030303144 exceeded configured threshold. Affected datastores (if any): DS_PROD_04.`,
			KThinProv, "naa.60000970000197900123533030303144", "", "", "thin soft threshold", ""},
		{"thin out of space", "esx-04", "vmkernel", `ScsiDeviceIO: 4325: Cmd(0x45d8c) 0x2a, CmdSN 0x1 from world 1 to dev "naa.60000970000197900123533030303144" failed H:0x0 D:0x2 P:0x8 Valid sense data: 0x7 0x27 0x7.`,
			KThinProv, "naa.60000970000197900123533030303144", "", "", "thin out of space H:0x0 D:0x2 P:0x8 sense 0x7 0x27 0x7", ""},
		{"ats miscompare", "esx-05", "vmkernel", `HBX: 297: ATS Miscompare detected between test and set HB images at offset 3866624 on vol 'DS_PROD_05'.`,
			KVMFSHB, "", "", "", "ATS miscompare", "DS_PROD_05"},
		{"ats miscompare sense", "esx-05", "vmkernel", `ScsiDeviceIO: 4325: Cmd(0x45d8c) 0x89, CmdSN 0x1 from world 1 to dev "naa.60000970000197900123533030303145" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0xe 0x1d 0x0.`,
			KVMFSHB, "naa.60000970000197900123533030303145", "", "", "ATS miscompare H:0x0 D:0x2 P:0x0 sense 0xe 0x1d 0x0", ""},
		{"hb timed out", "esx-05", "vmkernel", `HBX: 3058: 'DS_PROD_05': HB at offset 3866624 - Waiting for timed out HB:`,
			KVMFSHB, "", "", "", "heartbeat timed out", "DS_PROD_05"},
		{"hb recovered", "esx-05", "vobd", `[esx.problem.vmfs.heartbeat.recovered] Successfully restored access to volume 5f1a2b3c-7c3e4d5f-1a2b-001b21aabbcc (DS_PROD_05) following connectivity issues.`,
			KVMFSHB, "", "", "", "heartbeat recovered", "DS_PROD_05"},
		{"reservation conflict", "esx-06", "vmkernel", `NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8, 1) to dev "naa.60000970000197900123533030303146" on path "vmhba3:C0:T0:L7" Failed: H:0x0 D:0x18 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE`,
			KResvConflict, "naa.60000970000197900123533030303146", "vmhba3:C0:T0:L7", "", "H:0x0 D:0x18 P:0x0", ""},
		{"noise 0x85", "esx-02", "vmkernel", `ScsiDeviceIO: 4325: Cmd(0x45d8c) 0x85, CmdSN 0x1 from world 1 to dev "naa.6000" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0x5 0x20 0x0.`,
			"", "", "", "", "", ""},
		{"path dead vobd", "esx-03", "vobd", `[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba3:C0:T0:L12 changed state from on to dead`,
			KPathDead, "", "vmhba3:C0:T0:L12", "", "", ""},
		{"redundancy", "esx-03", "vobd", `[esx.problem.storage.redundancy.degraded] Path redundancy to storage device naa.60000970000197900123533030303143 degraded. Path vmhba3:C0:T0:L12 is down.`,
			KRedundancy, "naa.60000970000197900123533030303143", "vmhba3:C0:T0:L12", "", "", ""},
		{"apd", "esx-03", "vobd", `[esx.problem.storage.apd.start] Device or filesystem with identifier [naa.60000970000197900123533030303143] has entered the All Paths Down state.`,
			KAPD, "naa.60000970000197900123533030303143", "", "", "", ""},
		{"pdl", "esx-03", "vobd", `[esx.problem.scsi.device.state.permanentloss] Device: naa.60000970000197900123533030303143 has been removed or is permanently inaccessible.`,
			KPDL, "naa.60000970000197900123533030303143", "", "", "", ""},
		{"lost access", "esx-03", "vobd", `[esx.problem.vmfs.heartbeat.timedout] Lost access to volume 5f1a2b3c-7c3e4d5f-1a2b-001b21aabbcc (DS_PROD_01) due to connectivity issues.`,
			KLostAccess, "", "", "", "", "DS_PROD_01"},
		{"pmon", "mds-a1", "", `%PMON-SLOT1-3-RISING_THRESHOLD_REACHED: TX Discards has reached the rising threshold (port=fc1/12 [0x100b000], value=212) .`,
			KPMON, "", "", "fc1/12", "PMON-3-RISING_THRESHOLD_REACHED", ""},
		{"errdis pmon", "mds-a1", "", `%PORT-5-IF_DOWN_ERROR_DISABLED: %$VSAN 20%$ Interface fc1/12 is down (Error disabled - port monitor)`,
			KPMON, "", "", "fc1/12", "PORT-5-IF_DOWN_ERROR_DISABLED", ""},
		{"link failure", "mds-b1", "", `%PORT-5-IF_DOWN_LINK_FAILURE: %$VSAN 30%$ Interface fc2/5 is down (Link failure loss of signal)`,
			KLinkFail, "", "", "fc2/5", "PORT-5-IF_DOWN_LINK_FAILURE", ""},
		{"credit loss", "mds-a1", "", `%PORT-5-IF_DOWN_LINK_FAILURE: %$VSAN 20%$ Interface fc1/4 is down (Link failure credit loss B2B)`,
			KCreditLoss, "", "", "fc1/4", "PORT-5-IF_DOWN_LINK_FAILURE", ""},
		{"fpin", "mds-b1", "", `%FPM-4-FPIN_CONGESTION: FPIN congestion notification (credit stall) sent to FCID 0x0a0100 on port fc1/8`,
			KFPIN, "", "", "fc1/8", "FPM-4-FPIN_CONGESTION", ""},
		{"zone", "mds-a1", "", `%ZONE-2-ZS_CHANGE_ACTIVATION: Zoneset activation for zoneset ZS_FAB_A by user admin on vsan 20 completed`,
			KZoneChange, "", "", "", "ZONE-2-ZS_CHANGE_ACTIVATION", ""},
		{"admin down", "mds-a1", "", `%PORT-5-IF_DOWN_ADMIN_DOWN: %$VSAN 20%$ Interface fc1/9 is down (Administratively down)`,
			KPortDown, "", "", "fc1/9", "PORT-5-IF_DOWN_ADMIN_DOWN", ""},
		{"login is not an event", "mds-a1", "", `%AUTHPRIV-6-SYSTEM_MSG: pam_unix(dcos_sshd:session): session opened for user admin`,
			"", "", "", "", "", ""},
		{"fi", "fi-a", "svc_sam_dme", `: [WARN][0xd2000][F0727][sam:dme:SwFcSanPc] fc port fc1/31 on fabric interconnect is down: link failure`,
			KLinkFail, "", "", "fc1/31", "", ""},
		{"sdc", "pflex-gw", "mdm", `MDM: SDC disconnected: SDC esx-r07-15 (ID 7f3a) lost connection to MDM`,
			KSDCDisconn, "", "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, ok := Parse(Line{Host: c.host, App: c.app, Msg: c.msg})
			if c.kind == "" {
				if ok {
					t.Fatalf("parsed as %s, want nothing", e.Kind)
				}
				return
			}
			if !ok || e.Kind != c.kind || e.NAA != c.naa || e.Path != c.path || e.Port != c.port || e.Code != c.code || e.Datastore != c.ds {
				t.Fatalf("got ok=%v %+v", ok, e)
			}
		})
	}
}

func TestDrainGroupsAndMatches(t *testing.T) {
	d := NewDrain()
	for i := 0; i < 5; i++ {
		d.Add("session opened for user admin"+strings.Repeat("", i)+" from 10.1.1."+string(rune('1'+i)), 1, "")
		d.Add("Interface fc1/"+string(rune('1'+i))+" is up in mode F", 2, "")
	}
	if len(d.Clusters) != 2 {
		for _, c := range d.Clusters {
			t.Log(c.Template())
		}
		t.Fatalf("clusters = %d, want 2", len(d.Clusters))
	}
	if c := d.Match("Interface fc2/9 is up in mode E"); c == nil || c.Hits != 10 {
		t.Fatalf("match: %+v", c)
	}
	if c := d.Match("Path redundancy to storage device naa.6000 degraded"); c != nil {
		t.Fatalf("unrelated line matched %q", c.Template())
	}
}

func sampleEstate() SampleEstate {
	return SampleEstate{
		Hosts: []SampleHost{
			{Name: "esx-qf.corp.local", Devices: []string{"naa.60000970000197900123533030303141"}, HBAs: []string{"vmhba2", "vmhba3"}},
			{Name: "esx-dead", Devices: []string{"naa.60000970000197900123533030303142", "naa.60000970000197900123533030303143"}},
			{Name: "esx-03"}, {Name: "esx-04"}, {Name: "esx-05"},
		},
		Switches: []string{"mds-a1", "mds-b1"},
		Ports:    []string{"fc1/12", "fc1/2", "fc1/3", "fc1/4", "fc1/5", "fc1/6", "fc1/7", "fc1/8"},
		FIs:      []string{"fi-a"}, PowerFlex: []string{"pflex-01"},
	}
}

func TestSampleEventsAndPatterns(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	st := &Sample{E: sampleEstate(), Now: func() time.Time { return now }}
	ctx := context.Background()
	lines, _ := st.Events(ctx, now.Add(-24*time.Hour), now, 20000)
	set := Build(lines, now.Add(-24*time.Hour), now, 20000)
	tot := Totals(set.Events)
	if tot[KQueueFull] != 75 || tot[KPathDead] != 2 || tot[KPMON] != 10 || tot[KZoneChange] != 1 || tot[KFPIN] != 8 || tot[KCreditLoss] != 1 {
		t.Fatalf("totals %v", tot)
	}
	devs := Devices(set.Events)
	// The dead path sorts before the louder QUEUE FULL rows: the page keeps the first rows only.
	if devs[0].Host != "esx-dead" || devs[0].Counts[KPathDead] == 0 {
		t.Fatalf("top device %+v", devs[0])
	}
	if i := slices.IndexFunc(devs, func(d DeviceRow) bool { return StallCount(d.Counts) == 0 }); i < 0 || devs[i].Host != "esx-qf.corp.local" || devs[i].Counts[KQueueFull] == 0 {
		t.Fatalf("top device without stalls: %d %+v", i, devs)
	}
	if got := set.Pick(Filter{Host: "ESX-QF", Kinds: []string{KQueueFull}}); len(got) != 75 {
		t.Fatalf("host filter: %d", len(got))
	}
	ports := Ports(set.Events)
	if StallCount(ports[0].Counts) == 0 {
		t.Fatalf("top port without a stall: %+v", ports[0])
	}
	if i := slices.IndexFunc(ports, func(p PortRow) bool { return StallCount(p.Counts) == 0 }); i < 0 || ports[i].Switch != "mds-a1" || ports[i].Port != "fc1/12" {
		t.Fatalf("top port without stalls: %d %+v", i, ports)
	}

	recent, _ := st.Templates(ctx, now.Add(-24*time.Hour), now, 5000)
	before, _ := st.Templates(ctx, now.Add(-8*24*time.Hour), now.Add(-24*time.Hour), 5000)
	ps := NewPatterns(recent, before, 7, 20)
	var kinds []string
	var qf, abort bool
	for _, p := range ps {
		kinds = append(kinds, p.Kind+" "+p.Src+": "+p.Template)
		if p.Kind == "new" && strings.Contains(p.Template, "D:0x28") && strings.Contains(p.Samples[0], "D:0x28") {
			qf = true
		}
		if p.Kind == "spike" && strings.Contains(p.Samples[0], "H:0x5") {
			abort = true
		}
		if strings.Contains(p.Template, "session opened") {
			t.Errorf("everyday noise listed: %s", p.Template)
		}
	}
	for _, k := range kinds {
		t.Log(k)
	}
	if !qf || !abort {
		t.Fatalf("want new QUEUE FULL and spiking aborts, got\n%s", strings.Join(kinds, "\n"))
	}
}

func TestLogsQLClient(t *testing.T) {
	var gotQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/select/logsql/query" {
			http.NotFound(w, r)
			return
		}
		r.ParseForm()
		gotQ = r.Form.Get("query")
		io.WriteString(w, `{"_time":"2026-12-08T07:00:00Z","_msg":"Interface fc1/1 is down (Link failure)","hostname":"mds-a1","app_name":""}`+"\n")
		io.WriteString(w, "not json\n")
		io.WriteString(w, `{"_msg":"Interface fc<N>/<N> is down","hits":"42","sample":"Interface fc1/1 is down"}`+"\n")
	}))
	defer srv.Close()
	c, err := NewLogsQL(Read{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ls, err := c.Events(context.Background(), time.Now().Add(-time.Hour), time.Now(), 10)
	if err != nil || len(ls) != 2 || ls[0].Host != "mds-a1" || ls[0].Time.IsZero() || ls[1].Hits != 42 || ls[1].Sample == "" {
		t.Fatalf("%v %+v", err, ls)
	}
	if !strings.HasPrefix(gotQ, `~"(?i)QUEUE FULL|`) || !strings.Contains(gotQ, "| fields _time") {
		t.Fatalf("query %s", gotQ)
	}
	if _, err := c.Templates(context.Background(), time.Now().Add(-time.Hour), time.Now(), 10); err != nil || !strings.Contains(gotQ, "collapse_nums") {
		t.Fatalf("templates query %v %s", err, gotQ)
	}
}

func TestFakeRoundTrip(t *testing.T) {
	now := time.Now()
	st := &Sample{E: sampleEstate()}
	srv := httptest.NewServer(&FakeLogsQL{Store: st})
	defer srv.Close()
	c, _ := NewLogsQL(Read{URL: srv.URL})
	ctx := context.Background()
	got, err := c.Events(ctx, now.Add(-24*time.Hour), now, 20000)
	want, _ := st.Events(ctx, now.Add(-24*time.Hour), now, 20000)
	if err != nil || len(got) != len(want) || len(got) == 0 {
		t.Fatalf("events %v: %d vs %d", err, len(got), len(want))
	}
	if Totals(Build(got, now, now, 0).Events)[KQueueFull] != 75 {
		t.Fatal("queue full lost on the way")
	}
	tg, err := c.Templates(ctx, now.Add(-24*time.Hour), now, 100)
	if err != nil || len(tg) == 0 || tg[0].Hits == 0 || tg[0].Sample == "" {
		t.Fatalf("templates %v %+v", err, tg)
	}
}

// A dead-path line with no device joins the row of the device on that path.
func TestDevicesPathOnlyLineJoinsItsDevice(t *testing.T) {
	at := time.Date(2026, 12, 8, 21, 48, 0, 0, time.UTC)
	naa := "naa.60000970000120000001533030303032"
	for _, tc := range []struct {
		name string
		evs  []Event
		rows int
	}{
		{"one device on the path", []Event{
			{Src: SrcESXi, Host: "esx2.corp.local", Kind: KPathDead, NAA: naa, Path: "vmhba3:C0:T0:L12", Time: at},
			{Src: SrcESXi, Host: "esx2.corp.local", Kind: KPathDead, Path: "vmhba3:C0:T0:L12", Time: at},
		}, 1},
		{"two devices on the runtime name: left apart", []Event{
			{Src: SrcESXi, Host: "esx2.corp.local", Kind: KPathDead, NAA: naa, Path: "vmhba3:C0:T0:L12", Time: at},
			{Src: SrcESXi, Host: "esx2.corp.local", Kind: KPathDead, NAA: naa + "x", Path: "vmhba3:C0:T0:L12", Time: at},
			{Src: SrcESXi, Host: "esx2.corp.local", Kind: KPathDead, Path: "vmhba3:C0:T0:L12", Time: at},
		}, 3},
		{"other host's path not borrowed", []Event{
			{Src: SrcESXi, Host: "esx1.corp.local", Kind: KPathDead, NAA: naa, Path: "vmhba3:C0:T0:L12", Time: at},
			{Src: SrcESXi, Host: "esx2.corp.local", Kind: KPathDead, Path: "vmhba3:C0:T0:L12", Time: at},
		}, 2},
	} {
		rows := Devices(tc.evs)
		if len(rows) != tc.rows {
			t.Errorf("%s: %d rows %+v", tc.name, len(rows), rows)
		}
		if tc.rows == 1 && (rows[0].NAA != naa || rows[0].Total != 2) {
			t.Errorf("%s: %+v", tc.name, rows[0])
		}
	}
}
