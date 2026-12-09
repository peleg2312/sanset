package probe

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

func level(cs []Check, prefix string) string {
	for _, c := range cs {
		if strings.HasPrefix(c.Name, prefix) {
			return c.Level
		}
	}
	return ""
}

func TestSiteDayChecks(t *testing.T) {
	tests := []struct {
		name   string
		r      Report
		prefix string
		want   string
	}{
		{"aria key without samples", Report{Source: "aria", Notes: map[string]string{"samples_per_key": "a=10, virtualDisk|readLatency_peak=0"}}, "A1", Warn},
		{"aria all keys", Report{Source: "aria", Notes: map[string]string{"samples_per_key": "a=10, b=3"}}, "A1", OK},
		{"aria raw timestamps", Report{Source: "aria", Notes: map[string]string{"timestamps_on_5min_boundary": "10 of 12"}}, "A2", Warn},
		{"aria rolled up", Report{Source: "aria", Notes: map[string]string{"timestamps_on_5min_boundary": "12 of 12"}}, "A2", OK},
		{"aria vcenter far behind", Report{Source: "aria", Notes: map[string]string{"lag_per_vcenter": "vc1.x=5m0s, vc2.x=1h2m0s"}}, "A3", Warn},
		{"aria vcenters close", Report{Source: "aria", Notes: map[string]string{"lag_per_vcenter": "vc1.x=5m0s, vc2.x=6m0s"}}, "A3", OK},
		{"unisphere classic masking", Report{Source: "unisphere", Notes: map[string]string{"0001 masking": "3 views, 1 port groups, 2 initiator groups, classic true"}}, "U4", Info},
		{"unisphere no masking", Report{Source: "unisphere", Notes: map[string]string{"0001 masking": "0 views, 0 port groups, 0 initiator groups, classic false"}}, "U4", Warn},
		{"unisphere masking call failed (busy)", Report{Source: "unisphere", Notes: map[string]string{"0001 masking": "0 views, 0 port groups, 0 initiator groups, classic false"}, Steps: []Step{{Name: "0001 masking views, port groups, hosts", Err: "HTTP 503"}}}, "U4", ""},
		{"unisphere empty sgs left out of perf", Report{Source: "unisphere", Steps: []Step{{Name: "0001 storage-groups (ids)", Objects: 59}, {Name: "0001 perf StorageGroup", Objects: 50}}}, "U5", Warn},
		{"mds switch wwn unread", Report{Source: "mds", Notes: map[string]string{"switch wwn": "not read (show wwn switch refused?)"}}, "M2", Warn},
		{"mds alias not in database", Report{Source: "mds", Notes: map[string]string{"zone members": "pwwn 10, device-alias 4 (3 in the alias database), interface 0 (0 on this switch), fcid 0 (0 logged in here), unknown form 0"}}, "M4", Warn},
		{"mds members fine", Report{Source: "mds", Notes: map[string]string{"zone members": "pwwn 10, device-alias 4 (4 in the alias database), interface 2 (2 on this switch), fcid 1 (1 logged in here), unknown form 0"}}, "M4", OK},
		{"mds credit loss counted twice", Report{Source: "mds", Notes: map[string]string{"sanset_mds_port_credit_loss_total": "credit_loss | credit_loss_recovery"}}, "M6 credit_loss", Warn},
		{"mds txwait missing", Report{Source: "mds", Notes: map[string]string{"sanset_mds_port_txwait_total": "no matching key (check the counter commands on this release)"}}, "M6 txwait", Warn},
		{"ucs adminState missing", Report{Source: "ucs", Fields: []FieldResult{{Field: "fcPIo: fcPIo.adminState", Status: Missing}}}, "C2", Warn},
		{"powerflex no Esx sdc", Report{Source: "powerflex", Notes: map[string]string{"sdcs": "3", "sdc os types": "Linux 3"}}, "P4", Warn},
		{"powerflex pool names repeat", Report{Source: "powerflex", Notes: map[string]string{"pool names in several protection domains": "pool1 (2)"}}, "P5", Warn},
		{"openshift failed pvs", Report{Source: "openshift", Notes: map[string]string{"failed pvs": "2"}}, "O4", Warn},
		{"openshift economy", Report{Source: "openshift", Notes: map[string]string{"trident backend types": "ontap-san 4 PVs, ontap-san-economy 3 PVs"}}, "O5", Warn},
		{"openshift static fc without wwid", Report{Source: "openshift", Notes: map[string]string{"driver fc (static)": "3 PVs, 1 with a WWID (the others give targetWWNs + lun: no device)"}}, "O6", Warn},
		{"harvest no source_cluster", Report{Source: "harvest", Harvest: []MetricCoverage{{Name: "snapmirror_labels", Series: 3, Missing: []string{"source_cluster"}}}}, "H4", Warn},
		{"harvest no fc lif template", Report{Source: "harvest", Harvest: []MetricCoverage{{Name: "fc_lif_labels"}}}, "H5", Warn},
		{"harvest plain names", Report{Source: "harvest", Harvest: []MetricCoverage{{Name: "lun_labels", Series: 1}}}, "H2", OK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := level(SiteDayChecks(&tc.r), tc.prefix); got != tc.want {
				t.Errorf("%s = %q, want %q: %+v", tc.prefix, got, tc.want, SiteDayChecks(&tc.r))
			}
		})
	}
}

func TestForms(t *testing.T) {
	for in, want := range map[string]string{
		"20:00:00:25:b5:aa:00:01":              "colons",
		"20-00-00-25-B5-AA-00-01":              "dashes",
		"20000025b5aa0001":                     "plain hex",
		"0x20000025b5aa0001":                   "0x hex",
		"2305843169237975041":                  "integer",
		"fc.20000025b5aa0000:20000025b5aa0001": "fc.node:port",
		"20 00 00 25 b5 aa 00 01":              "spaces",
		"vmhba1":                               "unknown",
	} {
		if got := WWPNForm(in); got != want {
			t.Errorf("WWPNForm(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"":                             "none (NFS)",
		"naa.600009700001":             "naa.",
		"eui.8c40194f563e090f2902b2d6": "eui.",
		"vsan:527b2f7c3a00000001":      "vSAN/vVol id",
		"10.1.2.3:/vol/x":              "NFS export",
		"600009700001":                 "bare hex",
		"lun-7":                        "unknown",
	} {
		var vs []string
		if in != "" {
			vs = []string{in}
		}
		if got := DeviceForm(vs); got != want {
			t.Errorf("DeviceForm(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKupFormChecks(t *testing.T) {
	parse := func(kind, body string) *kuparashit.Download {
		d, err := kuparashit.ParseDownload(kind, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	dl := map[string]*kuparashit.Download{
		kuparashit.KindESX: parse(kuparashit.KindESX, `{"vc1":{"esx1":{"pwwns":["20:00:00:25:b5:aa:00:01","vmhba2"],"luns":["naa.6000","eui.8c40194f563e090f0000000000000011"]},"esx2":{"luns":["naa.6000"]}}}`),
		kuparashit.KindVM:  parse(kuparashit.KindVM, `{"VC1":{"web%2f01":{"hostname":"esx1","datastore":"ds1"},"tmpl":{"datastore":"pod1"}}}`),
		kuparashit.KindDS:  parse(kuparashit.KindDS, `{"vc1":{"ds1":{"naa":"eui.8c40194f563e090f0000000000000011"},"nfs1":{"naa":""}}}`),
	}
	r := &Report{}
	KupFormChecks(r, dl)
	for prefix, want := range map[string]string{
		"K4": Warn, "K10": Warn, "K6": Info, "K5": OK, "K7": Info, "K8": Warn,
		"K9 VMs without": Info, "K9 VM datastores": Warn,
	} {
		if got := level(r.Checks, prefix); got != want {
			t.Errorf("%s = %q, want %q", prefix, got, want)
		}
	}
	if r.Notes["eui prefixes"] != "8c40194f563e090f" {
		t.Errorf("eui prefixes = %q", r.Notes["eui prefixes"])
	}
}

func TestCrossChecks(t *testing.T) {
	u1 := &Report{Source: "unisphere", Instance: "u1", Notes: map[string]string{"local arrays": "A B", "remote arrays skipped": "C"},
		Checks: []Check{{Name: "remote arrays", Level: Warn, Detail: "C: not local"}}}
	u2 := &Report{Source: "unisphere", Instance: "u2", Notes: map[string]string{"local arrays": "C B"}}
	a1 := &Report{Source: "aria", Instance: "a1", Notes: map[string]string{"lag_per_vcenter": "vc1.corp=5m0s, vc9.corp=5m0s"}}
	a2 := &Report{Source: "aria", Instance: "a2", Notes: map[string]string{"lag_per_vcenter": "vc1.corp=5m0s"}}
	k := &Report{Source: "kuparashit", Instance: "k", Notes: map[string]string{"vCenter vc1": "esx 1", "eui prefixes": "8c40194f563e090f ffff000000000000"}}
	p := &Report{Source: "powerflex", Instance: "p", Notes: map[string]string{"system id": "8C40194F563E090F"}}
	CrossChecks([]*Report{u1, u2, a1, a2, k, p})
	for _, tc := range []struct {
		r            *Report
		prefix, want string
	}{
		{u1, "U2", OK}, {u1, "U3", Warn}, {u2, "U3", Warn},
		{a1, "A5", Warn}, {a2, "A5", Warn}, {a1, "A8", Warn}, {a2, "A8", OK},
		{k, "P6", Warn},
	} {
		if got := level(tc.r.Checks, tc.prefix); got != tc.want {
			t.Errorf("%s %s = %q, want %q: %+v", tc.r.Instance, tc.prefix, got, tc.want, tc.r.Checks)
		}
	}
	// U2 with nobody holding the array local.
	u1 = &Report{Source: "unisphere", Instance: "u1", Notes: map[string]string{"local arrays": "A", "remote arrays skipped": "Z"},
		Checks: []Check{{Name: "remote arrays", Level: Warn}}}
	CrossChecks([]*Report{u1, u2})
	if got := level(u1.Checks, "U2"); got != Warn {
		t.Errorf("orphan remote array: U2 = %q, want WARN", got)
	}
}

func TestSummarizeAndIDs(t *testing.T) {
	ok := &Report{Source: "aria", Instance: "a", Checks: []Check{{Name: "auth header", Level: OK}}}
	chk := &Report{Source: "mds", Instance: "m", Checks: []Check{{Name: "nx-os version", Level: Warn, Detail: "7.3"}}}
	miss := &Report{Source: "ucs", Instance: "u", Fields: []FieldResult{{Field: "fcPIo.ifRole", Status: Missing}}}
	failed := &Report{Source: "aria", Instance: "b", Err: "login: 401"}
	Finalize([]*Report{ok, chk, miss, failed})
	for _, tc := range []struct {
		r          *Report
		status, in string
	}{
		{ok, StatusOK, ""}, {chk, StatusCheck, "M1 nx-os version: 7.3"}, {miss, StatusCheck, "C2 fcPIo.ifRole"}, {failed, StatusFailed, "401"},
	} {
		if tc.r.Status != tc.status || !strings.Contains(tc.r.Why, tc.in) {
			t.Errorf("%s: %s %q, want %s with %q", tc.r.Instance, tc.r.Status, tc.r.Why, tc.status, tc.in)
		}
	}
	if ok.Checks[0].Name != "A6 auth header" {
		t.Errorf("id not assigned: %q", ok.Checks[0].Name)
	}
	var b bytes.Buffer
	WriteSummary(&b, []*Report{ok, chk})
	if !strings.Contains(b.String(), "1 OK, 1 CHECK, 0 FAILED") || !strings.Contains(b.String(), "CHECK  mds") {
		t.Errorf("summary:\n%s", b.String())
	}
}

// The probe's transport refuses anything but GET, HEAD and POST, and the
// R1 line counts what was sent.
func TestReadOnlyTransport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	k := NewClock()
	rt := k.Wrap("aria/a", http.DefaultTransport)
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, _ := http.NewRequest(m, srv.URL+"/q", nil)
		resp, err := rt.RoundTrip(req)
		if write := m == http.MethodPut || m == http.MethodDelete || m == http.MethodPatch; write != (err != nil) {
			t.Errorf("%s: err %v", m, err)
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	c := k.Checks("aria", "a")[0]
	if c.Name != "read-only" || c.Detail != "2 calls: 1 GET, POST (queries and login only) /q x1; no PUT, PATCH or DELETE" {
		t.Errorf("R1 = %+v", c)
	}
}

func TestSummarizeOptionalAndBusy(t *testing.T) {
	r := &Report{Fields: []FieldResult{{Field: "x", Doc: "reclaim (planned)", Status: Missing}, {Field: "y", Doc: "docs/mds.md (empty = no locks)", Status: Missing}}}
	Summarize(r)
	if r.Status != StatusOK {
		t.Errorf("optional fields: %s %q", r.Status, r.Why)
	}
	r = &Report{Err: "aria login: POST /x: HTTP 503: busy"}
	Summarize(r)
	if r.Status != StatusFailed || !strings.Contains(r.Why, "T5") {
		t.Errorf("busy: %s %q", r.Status, r.Why)
	}
}

// Every site-day id the probe prints has its line in docs/site-day.md.
func TestSiteDayDocCoversIDs(t *testing.T) {
	src, err := os.ReadFile("siteday.go")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../docs/site-day.md")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:idc\("|, "|why, ")([A-Z]\d+)[" ]`).FindAllStringSubmatch(string(src), -1) {
		ids[m[1]] = true
	}
	for _, c := range checkIDs {
		ids[c.id] = true
	}
	if len(ids) < 40 {
		t.Fatalf("only %d ids found", len(ids))
	}
	for id := range ids {
		if !strings.Contains(string(doc), "| "+id+" |") {
			t.Errorf("docs/site-day.md has no line for %s", id)
		}
	}
}

func TestFixedCheckName(t *testing.T) {
	for name, want := range map[string]bool{
		"H8 search.maxQueryDuration": true, "K4 pwwn forms": true, "A1 samples per stat key": true, "K1 esx download size": true,
		"K7 vCenter vc01.corp": false, "O3 csi csi-powermax.dellemc.com": false, "esx-01 something": false,
	} {
		if got := FixedCheckName(name); got != want {
			t.Errorf("FixedCheckName(%q) = %v", name, got)
		}
	}
}

// Every kind of failure a site can show ends in a line that says what to do.
func TestFailedLineSaysWhatToDo(t *testing.T) {
	tests := []struct{ err, want string }{
		{`Post "https://10.0.0.1:443/x": dial tcp 10.0.0.1:443: connect: connection refused`, "nothing listens"},
		{`Get "https://vc.local/x": dial tcp: lookup vc.local: no such host`, "does not resolve"},
		{`Get "https://a/x": tls: failed to verify certificate: x509: certificate signed by unknown authority`, "ca_file"},
		{`Get "https://10.1.1.1/x": tls: failed to verify certificate: x509: cannot validate certificate for 10.1.1.1 because it doesn't contain any IP SANs`, "host name from the certificate"},
		{`Post "https://a/x": http: server gave HTTP response to HTTPS client`, "plain HTTP"},
		{`aria login: POST /suite-api/api/auth/token/acquire: HTTP 401: nope`, "password was refused"},
		{`GET /x: HTTP 403: forbidden`, "read-only or monitor role"},
		{`GET /x: HTTP 404: 404 page not found`, "wrong URL"},
		{`Get "https://a/x": net/http: timeout awaiting response headers`, "never answered"},
		{`Post "https://a/x": net/http: TLS handshake timeout`, "never completes TLS"},
		{`Post "https://a/x": dial tcp 1.2.3.4:443: i/o timeout`, "firewall"},
		{`context deadline exceeded`, "deadline"},
		{`POST /x: decode: invalid character '<' looking for beginning of value`, "web page"},
		{`POST /x: decode: EOF`, "empty"},
		{`source a: env SIM_PW is not set`, "environment or a file"},
		{`GET /x: HTTP 503: busy`, "T5"},
		{`context deadline exceeded (the source's last answer: GET /x: HTTP 503: busy)`, "busy"},
	}
	for _, tc := range tests {
		r := &Report{Err: tc.err}
		Summarize(r)
		if r.Status != StatusFailed || !strings.Contains(r.Why, tc.want) || !strings.Contains(r.Why, " -> ") {
			t.Errorf("%q: Why = %q, want a hint with %q", tc.err, r.Why, tc.want)
		}
	}
	// Long query strings stay out of the summary line; unknown text gets no invented hint.
	r := &Report{Err: `Get "http://vm:8428/api/v1/query?query=count%28last_over_time%28x%5B2h%5D%29%29&time=1": weird`}
	Summarize(r)
	if strings.Contains(r.Why, "last_over_time") || strings.Contains(r.Why, "->") {
		t.Errorf("Why = %q", r.Why)
	}
}
