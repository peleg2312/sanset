package probe

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func testSan() *Sanitizer { return NewSanitizer([]byte("fixed test key")) }

func TestSanitizeValues(t *testing.T) {
	s := testSan()
	tests := []struct {
		name string
		path []string
		in   string
		keep bool   // value kept as is
		want string // regexp the result must match (when not kept)
		gone []string
	}{
		{"password", []string{"password"}, "hunter2", false, "^REDACTED$", nil},
		{"aria token", []string{"token"}, "abc", false, "^REDACTED$", nil},
		{"ucs cookie attr", []string{"aaaLogin", "outCookie"}, "1234/abcd", false, "^REDACTED$", nil},
		{"jwt anywhere", []string{"foo"}, "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijk", false, "^REDACTED$", nil},
		{"vm name", []string{"resourceKey", "name"}, "ora-prod-db01", false, "^n-[0-9a-f]{10}$", []string{"ora"}},
		{"host fqdn", []string{"hostname"}, "esx01.corp.local", false, `^n-[0-9a-f]{10}\.dom-[0-9a-f]{8}$`, []string{"esx01", "corp"}},
		{"ip anywhere", []string{"x"}, "10.20.30.40", false, "^ip-[0-9a-f]{10}$", []string{"10.20"}},
		{"ipv6", []string{"x"}, "fe80::1:2", false, "^ip-", nil},
		{"wwpn colon", []string{"wwpn"}, "50:00:09:73:00:12:34:56", false, `^50:00:09:7[0-9a-f](:[0-9a-f]{2}){4}$`, []string{"12:34:56"}},
		{"wwpn ucs", []string{"addr"}, "20:00:00:25:B5:AA:00:0F", false, `^20:00:00:25:B5(:[0-9A-F]{2}){3}$`, []string{"AA:00:0F"}},
		{"wwpn 0x", []string{"pwwn"}, "0x500009730012ab56", false, `^0x5000097[0-9a-f]{9}$`, []string{"12ab56"}},
		{"naa", []string{"naa"}, "naa.60000970000197900123533030314141", false, `^naa\.60000970[0-9a-f]{24}$`, []string{"197900123"}},
		{"naa bare under any key", []string{"effective_wwn"}, "60000970000197900123533030314141", false, `^60000970[0-9a-f]{24}$`, nil},
		{"uuid", []string{"resourceId"}, "1f3a9c2e-0b6d-4e1a-9f7c-2d4e6a8b0c1d", false, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, []string{"1f3a9c2e"}},
		{"serial digits", []string{"symmetrixId"}, "000197900123", false, `^\d{12}$`, []string{"000197900123"}},
		{"serial default key", []string{"x"}, "000197900123", false, `^\d{12}$`, []string{"000197900123"}},
		{"email", []string{"x"}, "gilad@corp.local", false, "^email-", []string{"gilad"}},
		{"user", []string{"user_name"}, "admin", false, "^n-", nil},
		{"url", []string{"href"}, "https://vc07.corp.local:443/sdk", false, `^https://n-[0-9a-f]{10}\.dom-[0-9a-f]{8}:443/sdk$`, []string{"vc07", "corp"}},
		{"ontap path", []string{"path"}, "/vol/vol_ora/lun1", false, `^/vol/n-[0-9a-f]{10}/n-[0-9a-f]{10}$`, []string{"ora"}},
		{"ucs dn", []string{"vnicDn"}, "org-root/ls-ESX01-SP/fc-vHBA-A", false, `^org-root/ls-n-[0-9a-f]{10}/fc-n-[0-9a-f]{10}$`, []string{"ESX01"}},
		{"trident", []string{"internalName"}, "trident_pvc_8f3a2b1c_0d4e_4f5a_9b6c_7d8e9f0a1b2c", false, `^trident_pvc_n-[0-9a-f]{10}$`, []string{"8f3a2b1c"}},
		{"sg name in id", []string{"storageGroupId"}, "SG_ORA_PROD", false, "^n-", []string{"ORA"}},
		{"description words", []string{"description"}, "uplink to esx01 db", false, `^n-\w+ n-\w+ n-\w+ n-\w+$`, []string{"uplink", "esx01"}},
		{"iqn", []string{"x"}, "iqn.1998-01.com.vmware:esx01-4f2a", false, `^iqn\.1998-01\.[0-9a-f]{12}$`, []string{"esx01"}},
		{"unknown word hashed", []string{"x"}, "webserver", false, "^n-", nil},
		{"vm in identifier value", []string{"resourceIdentifiers", "value"}, "myvm", false, "^n-", nil},
		{"short fi letter kept", []string{"switchId"}, "A", true, "", nil},
		{"number kept", []string{"x"}, "36180", true, "", nil},
		{"short id kept", []string{"vsan_id"}, "20", true, "", nil},
		{"timestamp kept", []string{"x"}, "2026-12-08T10:11:12Z", true, "", nil},
		{"cli date kept", []string{"timestamp"}, "Thu Dec  3 10:11:12 2026", true, "", nil},
		{"version kept", []string{"version"}, "T10.1.0.468", true, "", nil},
		{"nxos version kept", []string{"x"}, "9.4(1a)", true, "", nil},
		{"interface kept", []string{"interface"}, "fc1/12", true, "", nil},
		{"fcid kept", []string{"fcid"}, "0x010203", true, "", nil},
		{"director port kept", []string{"x"}, "FA-1D:4", true, "", nil},
		{"enum kept", []string{"x"}, "ONLINE", true, "", nil},
		{"state word kept", []string{"x"}, "trunking", true, "", nil},
		{"state key kept", []string{"oper_port_state"}, "up", true, "", nil},
		{"stat key kept", []string{"statKey", "key"}, "virtualDisk|readLatency_peak", true, "", nil},
		{"stat key naa scrubbed", []string{"statKey", "key"}, "virtualDisk|naa.60000970000197900123533030314141|x", false, `^virtualDisk\|naa\.60000970[0-9a-f]{24}\|x$`, nil},
		{"identifier type kept", []string{"identifierType", "name"}, "VMEntityVCID", true, "", nil},
		{"metric name kept", []string{"metric", "__name__"}, "lun_labels", true, "", nil},
		{"k8s driver kept", []string{"driver"}, "csi.trident.netapp.io", true, "", nil},
		{"unit kept", []string{"x"}, "12.5 ms", true, "", nil},
		{"not found sentinel", []string{"naas"}, "not found", true, "", nil},
		{"error text", []string{"msg"}, "dial tcp 10.1.2.3:443: connection refused by esx01", false, `^dial tcp ip-[0-9a-f]{10}:443: connection refused by n-[0-9a-f]{10}$`, nil},
		{"mds session user", []string{"session"}, "admin@10.1.1.1", false, "^email-", nil},
	}
	for _, tc := range tests {
		got, _ := s.tree(tc.path, tc.in).(string)
		if tc.keep {
			if got != tc.in {
				t.Errorf("%s: %q became %q, want kept", tc.name, tc.in, got)
			}
			continue
		}
		if !regexp.MustCompile(tc.want).MatchString(got) {
			t.Errorf("%s: %q became %q, want /%s/", tc.name, tc.in, got, tc.want)
		}
		for _, g := range tc.gone {
			if strings.Contains(got, g) {
				t.Errorf("%s: %q still holds %q", tc.name, got, g)
			}
		}
	}
}

func TestSanitizeConsistent(t *testing.T) {
	s := testSan()
	// The same name gets the same hash in every place, so links survive.
	a := s.identity("vol_ora")
	if b := s.identity("/vol/vol_ora/lun1"); !strings.Contains(b, a) {
		t.Errorf("path %q does not hold volume hash %q", b, a)
	}
	if b := s.identity("esx01.corp.local"); !strings.HasPrefix(b, s.identity("esx01")+".") {
		t.Errorf("fqdn %q does not start with short-name hash %q", b, s.identity("esx01"))
	}
	w1 := s.identity("50:00:09:73:00:12:34:56")
	w2 := s.identity("5000097300123456")
	if strings.ReplaceAll(w1, ":", "") != w2 {
		t.Errorf("wwpn forms differ: %q %q", w1, w2)
	}
	// A different key gives different hashes: nobody can check a guess.
	if NewSanitizer([]byte("other")).identity("esx01") == s.identity("esx01") {
		t.Error("hash does not depend on the run key")
	}
	if NewSanitizer(nil).identity("esx01") == NewSanitizer(nil).identity("esx01") {
		t.Error("random keys collide")
	}
}

func TestSanitizeTreeKeepsKeys(t *testing.T) {
	s := testSan()
	in := `{"esx":{"esx01.corp.local":{"pwwns":["50:00:09:73:00:12:34:56"],"cluster":"PROD-CL1","luns":["naa.60000970000197900123533030314141"]}},
	"vms":{"ghost":{"url":"https://vc-a/ghost"},"web01":{"hostname":"esx01.corp.local","datastore":"DS_ORA_01","naas":"not found"}},
	"Volume":{"4cd2a1e400000001":{"userDataReadBwc":{"numOccured":1,"numSeconds":5,"totalWeightInKb":8},"userDataWriteBwc":{},"userDataSdcReadLatency":{},"userDataSdcWriteLatency":{}},
	          "4cd2a1e400000002":{},"4cd2a1e400000003":{},"4cd2a1e400000004":{}},
	"metric":{"__name__":"lun_labels","svm":"svm_ora","volume":"vol_ora","path":"/vol/vol_ora/lun1","serial_hex":"4f3a2b1c","type":"rw"},
	"password":"x","count":5,"symmetrixId":"000197900123"}`
	tree, kind, ok := ParseBody([]byte(in))
	if !ok || kind != KindJSON {
		t.Fatal("parse")
	}
	out := string(marshal(s.Tree(tree)))
	for _, leak := range []string{"esx01", "corp", "web01", "ghost", "vc-a", "DS_ORA", "PROD-CL1", "svm_ora", "vol_ora", "12:34:56", "197900123", "4f3a2b1c", "4cd2a1e4000000"} {
		if strings.Contains(out, leak) {
			t.Errorf("leak %q in\n%s", leak, out)
		}
	}
	for _, kept := range []string{`"pwwns"`, `"cluster"`, `"luns"`, `"hostname"`, `"datastore"`, `"naas": "not found"`, `"userDataReadBwc"`,
		`"numOccured": 1`, `"__name__": "lun_labels"`, `"serial_hex"`, `"type": "rw"`, `"password": "REDACTED"`, `"count": 5`, `"symmetrixId"`} {
		if !strings.Contains(out, kept) {
			t.Errorf("lost %s in\n%s", kept, out)
		}
	}
	// The VM's hostname and the esx map key hash the same.
	var back map[string]map[string]map[string]any
	_ = json.Unmarshal([]byte(out), &back)
	var key string
	for k := range back["esx"] {
		key = k
	}
	for _, vm := range back["vms"] {
		if vm["hostname"] != nil && vm["hostname"] != key {
			t.Errorf("vm hostname %v != esx key %v", vm["hostname"], key)
		}
	}
}

func TestSanitizeText(t *testing.T) {
	s := testSan()
	s.identity("SG_ORA_PROD") // learned from an answer
	s.identity("000197900123")
	got := s.Text("000197900123 replication: SG_ORA_PROD rdfg 12 SYNCHRONOUS [Synchronized], lookup unisphere01.corp.local: no such host, 1.2 MiB in 5m0s, fc1/4")
	for _, leak := range []string{"197900123", "ORA", "unisphere01", "corp"} {
		if strings.Contains(got, leak) {
			t.Errorf("leak %q: %s", leak, got)
		}
	}
	for _, kept := range []string{"replication:", "rdfg 12 SYNCHRONOUS [Synchronized]", "no such host", "1.2 MiB in 5m0s", "fc1/4"} {
		if !strings.Contains(got, kept) {
			t.Errorf("lost %q: %s", kept, got)
		}
	}
}

func TestParseBodyTolerant(t *testing.T) {
	tests := []struct {
		in       string
		kind     string
		complete bool
		want     string
	}{
		{`{"a":[1,2,{"b":"c"}]}`, KindJSON, true, `{"a":[1,2,{"b":"c"}]}`},
		{`{"a":[1,2,{"b":"c"`, KindJSON, false, `{"a":[1,2,{"b":"c"}]}`},
		{`{"a":[1,2],"x`, KindJSON, false, `{"a":[1,2]}`},
		{`"tok"`, KindJSON, true, `"tok"`},
		{`<configResolveClass classId="vnicFc"><outConfigs><vnicFc dn="a" addr="b"/><vnicFc dn="c"/></outConfigs></configResolveClass>`, KindXML, true,
			`{"configResolveClass":{"classId":"vnicFc","outConfigs":{"vnicFc":[{"addr":"b","dn":"a"},{"dn":"c"}]}}}`},
		{`<ins_api><outputs><output><body><x>1</x></body><code>200</code></output></outputs>`, KindXML, false,
			`{"ins_api":{"outputs":{"output":{"body":{"x":"1"},"code":"200"}}}}`},
		{`plain text`, KindText, true, `"plain text"`},
	}
	for _, tc := range tests {
		tree, kind, complete := ParseBody([]byte(tc.in))
		b, _ := json.Marshal(tree)
		if kind != tc.kind || complete != tc.complete || string(b) != tc.want {
			t.Errorf("%s: %s %v %s, want %s %v %s", tc.in, kind, complete, b, tc.kind, tc.complete, tc.want)
		}
	}
}

func TestFit(t *testing.T) {
	items := make([]any, 1000)
	for i := range items {
		items[i] = map[string]any{"id": json.Number("1"), "name": "n-0123456789"}
	}
	tree := map[string]any{"list": items}
	b, cut := Fit(tree, 4096)
	if !cut || len(b) > 4096 {
		t.Fatalf("len %d cut %v", len(b), cut)
	}
	var back map[string][]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	last, _ := back["list"][len(back["list"])-1].(string)
	if !strings.Contains(last, "more items not kept") {
		t.Errorf("no cut marker: %v", last)
	}
	if b, cut := Fit(map[string]any{"a": "b"}, 4096); cut || !strings.Contains(string(b), `"a": "b"`) {
		t.Errorf("small tree changed: %s", b)
	}
}

func TestKeyClass(t *testing.T) {
	tests := []struct {
		path []string
		want class
	}{
		{[]string{"resourceKindKey"}, classSafe},
		{[]string{"volumeType"}, classSafe},
		{[]string{"volumeRdfTypes"}, classSafe},
		{[]string{"statusName"}, classIdentity},
		{[]string{"storagePoolId"}, classIdentity},
		{[]string{"inPassword"}, classSecret},
		{[]string{"authSource"}, classSecret},
		{[]string{"rr_reason"}, classText},
		{[]string{"rx_invalid_crc"}, classDefault},
		{[]string{"session"}, classIdentity},
	}
	for _, tc := range tests {
		if got := keyClass(tc.path); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestSanitizeMore(t *testing.T) {
	s := testSan()
	tests := []struct {
		name string
		in   any
		path []string
		want string // regexp on the JSON of the result
		gone []string
	}{
		{"serial as number", json.Number("1979001234"), []string{"serialNumber"}, `^"?\d{10}"?$`, []string{"1979001234"}},
		{"small number under id kept", json.Number("42"), []string{"id"}, `^42$`, nil},
		{"bool under secret", true, []string{"password"}, `^"REDACTED"$`, nil},
		{"opaque token any key", "dGhpcyBpcyBhIHNlY3JldCB0b2tlbiB2YWx1ZSBmb3IgdGVzdHM9PQ", []string{"x"}, `^"REDACTED"$`, nil},
		{"url query values", "https://10.1.1.1/api?name=vm01&limit=5", []string{"href"}, `^"https://ip-[0-9a-f]{10}/api\?name=n-[0-9a-f]{10}&limit=5"$`, []string{"vm01"}},
		{"mac", "00:50:56:aa:bb:cc", []string{"x"}, `^"00:50:56`, []string{"aa:bb:cc"}},
		{"json in a string", `{"values":[{"port":"fc1/1","initiator_id":"0x010203","vm":"web01"}]}`, []string{"body"}, `fc1/1.*0x010203|0x010203.*fc1/1`, []string{"web01"}},
		{"cli text", "Uplink port fc1/1 to esx01.corp.local\nVendor CISCO-FINISAR serial FNS12345AB", []string{"body"}, `fc1/1`, []string{"esx01", "corp", "FNS12345AB"}},
		{"long string cut", strings.Repeat("a b ", 2000), []string{"x"}, `\.\.\.\[cut\]"$`, nil},
		{"nested labels", map[string]any{"labels": map[string]any{"app": "billing", "kubernetes.io/hostname": "worker-03"}}, nil, `"kubernetes.io/hostname"`, []string{"billing", "worker-03"}},
		{"annotation key with site domain", map[string]any{"ops.corp.local/owner": "x"}, nil, `n-[0-9a-f]{10}\.dom-[0-9a-f]{8}/owner`, []string{"corp"}},
	}
	for _, tc := range tests {
		got := strings.TrimSpace(string(marshal(s.tree(tc.path, tc.in))))
		if !regexp.MustCompile(tc.want).MatchString(got) {
			t.Errorf("%s: %s, want /%s/", tc.name, got, tc.want)
		}
		for _, g := range tc.gone {
			if strings.Contains(got, g) {
				t.Errorf("%s: %s still holds %q", tc.name, got, g)
			}
		}
	}
}
