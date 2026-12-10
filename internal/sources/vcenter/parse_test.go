package vcenter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestParsePathName(t *testing.T) {
	for _, c := range []struct{ in, naa, hba, tgt string }{
		{"fc.20000025b5a0000f:20000025b5aa000f-fc.50000973f00c4c00:50000973f00c4c09-naa.60000970000197800123533030304141",
			"naa.60000970000197800123533030304141", "20:00:00:25:b5:aa:00:0f", "50:00:09:73:f0:0c:4c:09"},
		{"fc.2000f4e9d4561234:2100f4e9d4561234-fc.500a098088866d7d:500a098198866d7d-naa.600a098038303053453f463045727a41",
			"naa.600a098038303053453f463045727a41", "21:00:f4:e9:d4:56:12:34", "50:0a:09:81:98:86:6d:7d"},
		{"iqn.1998-01.com.vmware:esx01-1234-00023d000001,iqn.1992-08.com.netapp:sn.1,t,1-naa.600a0980383030535",
			"naa.600a0980383030535", "", ""},
		{"vmhba32:C0:T0:L0", "", "", ""}, // no device in the name
		{"sas.5001438012345678-sas.1221000000000000-eui.0123456789abcdef", "eui.0123456789abcdef", "", ""},
	} {
		n, h, tg := ParsePathName(c.in)
		if n != c.naa || h != c.hba || tg != c.tgt {
			t.Errorf("%s: got %q %q %q, want %q %q %q", c.in, n, h, tg, c.naa, c.hba, c.tgt)
		}
	}
}

func TestWWN(t *testing.T) {
	for in, want := range map[string]string{
		"2305843171175301121":  "20:00:00:25:b5:aa:00:01",
		"-8070450532247928832": "90:00:00:00:00:00:00:00", // a long above 2^63 comes negative
		"0":                    "",
		"":                     "",
	} {
		if got := WWN(in); got != want {
			t.Errorf("WWN(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestRDMNAA(t *testing.T) {
	for _, c := range []struct{ dev, uuid, want string }{
		{"/vmfs/devices/disks/naa.60000970000197800123533030304141", "", "naa.60000970000197800123533030304141"},
		{"/vmfs/devices/disks/vml.02000000006000097000019780012353303030414153594d4d4554", "", "naa.60000970000197800123533030304141"},
		{"", "02000000006000097000019780012353303030414153594d4d4554", "naa.60000970000197800123533030304141"},
	} {
		if got := rdmNAA(c.dev, c.uuid); got != c.want {
			t.Errorf("rdmNAA(%q,%q) = %q, want %q", c.dev, c.uuid, got, c.want)
		}
	}
}

// Recorded answers (sanitized): a fault, a property page with a token, a
// CSV performance answer.
const faultNotAuth = `<?xml version="1.0" encoding="UTF-8"?>
<soapenv:Envelope xmlns:soapenc="http://schemas.xmlsoap.org/soap/encoding/" xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<soapenv:Body>
<soapenv:Fault><faultcode>ServerFaultCode</faultcode><faultstring>The session is not authenticated.</faultstring><detail><NotAuthenticatedFault xmlns="urn:vim25" xsi:type="NotAuthenticated"><object type="Folder">group-d1</object><privilegeId>System.View</privilegeId></NotAuthenticatedFault></detail></soapenv:Fault>
</soapenv:Body>
</soapenv:Envelope>`

func TestParseFault(t *testing.T) {
	f := parseFault("RetrievePropertiesEx", []byte(faultNotAuth))
	if f == nil || f.Kind != "NotAuthenticated" || !strings.Contains(f.String, "not authenticated") {
		t.Fatalf("fault = %+v", f)
	}
	if !IsFault(f, "NotAuthenticated") {
		t.Fatal("IsFault")
	}
	if parseFault("x", []byte(`<Envelope><Body><okResponse/></Body></Envelope>`)) != nil {
		t.Fatal("not a fault")
	}
}

const hostPage1 = `<?xml version="1.0" encoding="UTF-8"?>
<soapenv:Envelope xmlns:soapenc="http://schemas.xmlsoap.org/soap/encoding/" xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<soapenv:Body>
<RetrievePropertiesExResponse xmlns="urn:vim25"><returnval><token>1</token><objects><obj type="HostSystem">host-10</obj>
<propSet><name>config.multipathState</name><val xsi:type="HostMultipathStateInfo"><path><name>fc.20000025b5a0000f:20000025b5aa000f-fc.50000973f00c4c00:50000973f00c4c09-naa.60000970000197800123533030304141</name><pathState>active</pathState></path><path><name>fc.20000025b5b0000f:20000025b5bb000f-fc.50000973f00c4c00:50000973f00c4c49-naa.60000970000197800123533030304141</name><pathState>dead</pathState></path></val></propSet>
<propSet><name>name</name><val xsi:type="xsd:string">esx-r01-01.corp.local</val></propSet>
<propSet><name>parent</name><val type="ClusterComputeResource" xsi:type="ManagedObjectReference">domain-c7</val></propSet>
<propSet><name>runtime.connectionState</name><val xsi:type="HostSystemConnectionState">connected</val></propSet>
<propSet><name>summary.config.product.version</name><val xsi:type="xsd:string">7.0.3</val></propSet>
</objects></returnval></RetrievePropertiesExResponse>
</soapenv:Body></soapenv:Envelope>`

const hostPage2 = `<?xml version="1.0" encoding="UTF-8"?>
<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<soapenv:Body><ContinueRetrievePropertiesExResponse xmlns="urn:vim25"><returnval><objects><obj type="HostSystem">host-11</obj>
<propSet><name>name</name><val xsi:type="xsd:string">esx-r01-02.corp.local</val></propSet>
<propSet><name>runtime.connectionState</name><val xsi:type="HostSystemConnectionState">notResponding</val></propSet>
</objects></returnval></ContinueRetrievePropertiesExResponse></soapenv:Body></soapenv:Envelope>`

const perfCSV = `<?xml version="1.0" encoding="UTF-8"?>
<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<soapenv:Body><QueryPerfResponse xmlns="urn:vim25"><returnval xsi:type="PerfEntityMetricCSV"><entity type="VirtualMachine">vm-42</entity>
<sampleInfoCSV>20,2026-12-10T10:04:40Z,20,2026-12-10T10:05:00Z,20,2026-12-10T10:05:20Z</sampleInfoCSV>
<value><id><counterId>171</counterId><instance>scsi0:0</instance></id><value>100,300,50</value></value>
<value><id><counterId>171</counterId><instance>scsi0:1</instance></id><value>100,100,-1</value></value>
<value><id><counterId>175</counterId><instance>scsi0:0</instance></id><value>2,4,1</value></value>
<value><id><counterId>175</counterId><instance>scsi0:1</instance></id><value>10,20,-1</value></value>
<value><id><counterId>405</counterId><instance></instance></id><value>150,250,100</value></value>
</returnval></QueryPerfResponse></soapenv:Body></soapenv:Envelope>`

type fixtureRT struct{ answers map[string]string }

func (f fixtureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	b := make([]byte, 1<<16)
	n, _ := r.Body.Read(b)
	body := string(b[:n])
	for op, a := range f.answers {
		if strings.Contains(body, "<"+op+" ") {
			if strings.Contains(a, "Fault") {
				w.WriteHeader(500)
			}
			w.WriteString(a)
			return w.Result(), nil
		}
	}
	w.WriteHeader(500)
	w.WriteString(`<Envelope><Body><Fault><faultstring>no fixture</faultstring></Fault></Body></Envelope>`)
	return w.Result(), nil
}

func fixtureClient(t *testing.T, answers map[string]string) *Client {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: vc01, type: vcenter, url: \"https://vc01\", username: ro, password_file: " + pw + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(cfg.Sources[0], fixtureRT{answers})
	if err != nil {
		t.Fatal(err)
	}
	c.sc = &ServiceContent{PropertyCollector: Ref{"PropertyCollector", "propertyCollector"}, RootFolder: Ref{"Folder", "group-d1"},
		PerfManager: Ref{"PerformanceManager", "PerfMgr"}, SessionManager: Ref{"SessionManager", "SessionManager"}}
	c.loggedIn, c.view = true, Ref{"ContainerView", "session[x]1"}
	return c
}

func TestRetrievePagesAndHosts(t *testing.T) {
	c := fixtureClient(t, map[string]string{"RetrievePropertiesEx": hostPage1, "ContinueRetrievePropertiesEx": hostPage2})
	var hosts []*Host
	err := c.Retrieve(context.Background(), "HostSystem", hostPaths, 1, func(objs []Object) error {
		for i := range objs {
			hosts = append(hosts, parseHost(&objs[i], nil))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 {
		t.Fatalf("%d hosts, want 2 (two pages)", len(hosts))
	}
	h := hosts[0]
	if h.Name != "esx-r01-01.corp.local" || h.Parent != "domain-c7" || h.State != "connected" || h.Version != "7.0.3" {
		t.Fatalf("host = %+v", h)
	}
	ps := h.Paths["naa.60000970000197800123533030304141"]
	if len(ps) != 2 || ps[0].State != "active" || ps[1].State != "dead" || ps[1].HBA != "20:00:00:25:b5:bb:00:0f" || ps[1].Target != "50:00:09:73:f0:0c:4c:49" {
		t.Fatalf("paths = %+v", ps)
	}
	if hosts[1].State != "notresponding" && hosts[1].State != "notResponding" {
		t.Fatalf("second host state %q", hosts[1].State)
	}
}

func TestQueryPerfCSVAndVMAggregate(t *testing.T) {
	c := fixtureClient(t, map[string]string{"QueryPerf": perfCSV})
	ems, err := c.QueryPerf(context.Background(), []Spec{{Entity: Ref{"VirtualMachine", "vm-42"}}}, time.Now().Add(-time.Hour), time.Now(), 20)
	if err != nil || len(ems) != 1 {
		t.Fatalf("%v %d", err, len(ems))
	}
	em := ems[0]
	if len(em.Times) != 3 || len(em.Series) != 5 || em.Series[1].Values[2] != -1 {
		t.Fatalf("parsed %+v", em)
	}
	byKey := map[int]string{171: "virtualDisk.numberReadAveraged.average", 175: "virtualDisk.totalReadLatency.average", 405: "cpu.readiness.average"}
	s := vmSamples(&em, byKey, 2)
	// sample 0: IOPS 200, latency (2*100 + 10*100)/200 = 6
	if s.rIOPS[0] != 200 || s.rLat[0] != 6 || s.ready[0] != 1.5 {
		t.Fatalf("sample 0: iops %v lat %v ready %v", s.rIOPS[0], s.rLat[0], s.ready[0])
	}
	// 10:05:00 closes the 10:05 bucket (10:04:40 and 10:05:00); 10:05:20 starts
	// the 10:10 bucket, which is not complete yet.
	pts := points(em.Times, s.rLat, 5*time.Minute, time.Time{})
	b := time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC)
	if len(pts) != 1 || pts[b].n != 2 || pts[b].max != (4*300+20*100)/400.0 {
		t.Fatalf("points %+v", pts)
	}
}
