package sim

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestKupFaultModesChangeAnswer: each kuparashit fault mode changes the
// fake API's answer in the way it names.
func TestKupFaultModesChangeAnswer(t *testing.T) {
	e := New(Small, 1)
	get := func(faults, path string) (string, string) {
		if err := e.SetFaults(faults); err != nil {
			t.Fatal(err)
		}
		h, err := e.KuparashitAPI("a", "tok")
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String(), w.Header().Get("Content-Type")
	}
	for _, c := range []struct {
		mode, path, want string
	}{
		{FaultKupOddTypes, "/esx", `"pwwns":[{"state":"online","wwpn":`},
		{FaultKupOddTypes, "/vm", `"naas":[{"mode":"physical","naa":`},
		{FaultKupOddTypes, "/ds", `"cluster":{"name":`},
		{FaultKupPlaceholders, "/esx", KupVMLocalDisk},
		{FaultKupPlaceholders, "/vm", `"naas":"N/A"`},
		{FaultKupPlaceholders, "/vm", `"vml.0200000000`},
		{FaultKupNameDrift, "/vm", `"VC01.corp.local":`},
		{FaultKupHTML, "/vm", `<title>Proxy Error</title>`},
	} {
		clean, _ := get("", c.path)
		got, _ := get(c.mode, c.path)
		if strings.Contains(clean, c.want) || !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %q not added", c.mode, c.path, c.want)
		}
	}
	clean, _ := get("", "/vm")
	got, ct := get(FaultKupGzipRaw, "/vm")
	zr, err := gzip.NewReader(bytes.NewReader([]byte(got)))
	if err != nil || ct == "application/json" {
		t.Fatalf("kup-gzip-raw: %v %s", err, ct)
	}
	if b, _ := io.ReadAll(zr); string(b) != clean {
		t.Error("kup-gzip-raw: not the vm answer gzipped")
	}
}
