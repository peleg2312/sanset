package sim

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// TestKupLinkModesChangeAnswer: each mode changes the fake API's answer in
// every shape the way it names.
func TestKupLinkModesChangeAnswer(t *testing.T) {
	e := New(Small, 1)
	for _, shape := range KupShapes {
		get := func(faults, path string) string {
			if err := e.SetFaults(faults); err != nil {
				t.Fatal(err)
			}
			h, err := e.KuparashitAPI(shape, "tok")
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("Authorization", "Bearer tok")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w.Body.String()
		}
		for _, c := range []struct{ mode, path, want string }{
			{FaultKupJoinedIDs, "/vm", `"naas":"naa.`},
			{FaultKupJoinedIDs, "/esx", `"luns":"`},
			{FaultKupDeviceForms, "/ds", `:1"`},
			{FaultKupDeviceForms, "/ds", `/vmfs/devices/disks/naa.`},
			{FaultKupDeviceForms, "/ds", `Fibre Channel Disk (naa.`},
			{FaultKupLeftOut, "/ds", `"unreadable"`},
			{FaultKupLeftOut, "/ds", `ERROR: device lookup timed out`},
			{FaultKupBootLUN, "/esx", KupBootLUN(0)},
		} {
			clean, got := get("", c.path), get(c.mode, c.path)
			if strings.Contains(clean, c.want) || !strings.Contains(got, c.want) {
				t.Errorf("shape %s %s %s: %q not added", shape, c.mode, c.path, c.want)
			}
		}
	}
}

// TestKupLinkModesParse: through the real download parser, the modes give
// the same LUN kinds as the clean answer (joined ids, device forms), and
// kup-left-out marks the vCenter as read in part.
func TestKupLinkModesParse(t *testing.T) {
	e := New(Small, 1)
	read := func(faults string) map[string]*kuparashit.Export {
		if err := e.SetFaults(faults); err != nil {
			t.Fatal(err)
		}
		h, err := e.KuparashitAPI("b", "tok")
		if err != nil {
			t.Fatal(err)
		}
		dl := map[string]*kuparashit.Download{}
		for _, kind := range []string{"esx", "vm", "ds"} {
			r := httptest.NewRequest("GET", "/"+kind, nil)
			r.Header.Set("Authorization", "Bearer tok")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			d, err := kuparashit.ParseDownload(kind, w.Body)
			if err != nil {
				t.Fatal(err)
			}
			dl[kind] = d
		}
		out := map[string]*kuparashit.Export{}
		for vc, b := range kuparashit.Split(dl) {
			x, err := kuparashit.Parse(b, vc)
			if err != nil {
				t.Fatal(err)
			}
			out[vc] = x
		}
		return out
	}
	kinds := func(m map[string]*kuparashit.Export) map[string]string {
		var l []*kuparashit.Export
		for _, x := range m {
			l = append(l, x)
		}
		out := map[string]string{}
		for n, x := range kuparashit.Classify(l) {
			out[n] = x.Kind
		}
		return out
	}
	clean := kinds(read(""))
	for _, mode := range []string{FaultKupJoinedIDs, FaultKupDeviceForms} {
		got := kinds(read(mode))
		if len(got) != len(clean) {
			t.Errorf("%s: %d LUNs, clean %d", mode, len(got), len(clean))
		}
		for n, k := range clean {
			if got[n] != k {
				t.Errorf("%s: %s is %q, clean %q", mode, n, got[n], k)
				break
			}
		}
	}
	partial := 0
	for _, x := range read(FaultKupLeftOut) {
		if x.LeftOutText() != "" {
			partial++
		}
	}
	if partial == 0 {
		t.Error("kup-left-out: no vCenter read in part")
	}
	boot := kinds(read(FaultKupBootLUN))
	if boot[KupBootLUN(0)] != kuparashit.KindUnused {
		t.Errorf("kup-boot-lun: %q", boot[KupBootLUN(0)])
	}
}
