package kuparashit

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCutDownloadNeverWritten: an answer cut anywhere (a dropped connection,
// a proxy limit) fails to parse as a cut answer (so a GET is tried again),
// and a sync with it writes nothing: the good files stay as they were.
func TestCutDownloadNeverWritten(t *testing.T) {
	api := estate("vc-1", "vc-2", "vc-3")
	dir := t.TempDir()
	s := &Syncer{Dir: dir, Instance: "t"}
	if _, err := s.Sync(context.Background(), fakeAPI(api, ""), nil); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	m, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range m {
		b, _ := os.ReadFile(f)
		before[f] = string(b)
	}
	vm := strings.ReplaceAll(api[KindVM], "vm-", "vm-new-") // a changed answer
	for _, kind := range Kinds {
		full := api[kind]
		if kind == KindVM {
			full = vm
		}
		for n := 1; n < len(full); n++ {
			cut := full[:n]
			_, err := ParseDownload(kind, strings.NewReader(cut))
			if err == nil {
				t.Fatalf("%s cut at %d of %d parsed: %q", kind, n, len(full), cut)
			}
			bodies := map[string]string{KindESX: api[KindESX], KindVM: vm, KindDS: api[KindDS]}
			bodies[kind] = cut
			if kind == KindDS {
				// A ds that fails or is cut does not stop hosts and VMs:
				// TestSyncKeepsLastDatastoresWhenDSFails.
				continue
			}
			if _, err := s.Sync(context.Background(), fakeAPI(bodies, ""), nil); err == nil {
				t.Fatalf("%s cut at %d: sync succeeded", kind, n)
			}
		}
		// A cut after the opening bracket reads as a cut, not as bad data.
		if _, err := ParseDownload(kind, strings.NewReader(full[:len(full)-1])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s cut before its last bracket: %v, want unexpected EOF", kind, err)
		}
	}
	for f, b := range before {
		if got, _ := os.ReadFile(f); string(got) != b {
			t.Errorf("%s changed by a cut download", f)
		}
	}
	if ex, _ := (&Loader{}).Load(dir); len(ex) != 3 || len(ex[0].VMs) != 1 || strings.Contains(strings.Join(keys(ex[0].VMs), ""), "new") {
		t.Errorf("files after cut downloads: %+v", ex)
	}
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestLoaderSkipsUnchangedFiles: the topology job loads the folder every
// 30 s; a file that did not change is not read and parsed again (at site
// size that is hundreds of MB and over ten seconds of CPU per tick), and a
// rewritten one is.
func TestLoaderSkipsUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	s := &Syncer{Dir: dir, Instance: "t"}
	if _, err := s.Sync(context.Background(), fakeAPI(estate("vc-1", "vc-2"), ""), nil); err != nil {
		t.Fatal(err)
	}
	l := &Loader{}
	f1, f2 := filepath.Join(dir, FileName("vc-1")), filepath.Join(dir, FileName("vc-2"))
	parse := func() (*Export, *Export) { return l.parsed[f1].e, l.parsed[f2].e }
	a, err := l.Load(dir)
	if err != nil || len(a) != 2 {
		t.Fatal(err, a)
	}
	p1, p2 := parse()
	a[0].ESX["added-by-caller"] = Host{} // a caller's change stays its own
	b, _ := l.Load(dir)
	if q1, q2 := parse(); q1 != p1 || q2 != p2 {
		t.Fatal("unchanged files were parsed again")
	}
	if len(b[0].ESX) != 1 {
		t.Fatalf("a caller's change reached the cache: %v", keys(b[0].ESX))
	}
	// vc-2 rewritten (rename over it, as the Syncer does) with one more host.
	api := estate("vc-1", "vc-2")
	api[KindESX] = strings.Replace(api[KindESX], `"esx-vc-2":{"cluster":"c"}`, `"esx-vc-2":{"cluster":"c"},"esx-b":{"cluster":"c"}`, 1)
	time.Sleep(10 * time.Millisecond)
	if _, err := s.Sync(context.Background(), fakeAPI(api, ""), nil); err != nil {
		t.Fatal(err)
	}
	c, _ := l.Load(dir)
	if q1, q2 := parse(); q1 != p1 || q2 == p2 || len(c[1].ESX) != 2 {
		t.Fatalf("after rewrite: same vc-1 %v, same vc-2 %v, vc-2 hosts %d", q1 == p1, q2 == p2, len(c[1].ESX))
	}
	p1, _ = parse()
	// Written in place with the same size (another tool): read again.
	old, _ := os.ReadFile(f1)
	time.Sleep(10 * time.Millisecond)
	os.WriteFile(f1, []byte(strings.Replace(string(old), `"c"`, `"d"`, 1)), 0o644)
	d, _ := l.Load(dir)
	if q1, _ := parse(); q1 == p1 || d[0].ESX["esx-vc-1"].Cluster != "d" {
		t.Fatalf("file changed in place was not read again: %+v", d[0].ESX)
	}
}

// TestSyncUnchangedDownloads: 304 to all three leaves the folder alone;
// 304 to one while another changed asks for that one again in full (no
// items are kept between syncs), and the files hold both.
func TestSyncUnchangedDownloads(t *testing.T) {
	dir := t.TempDir()
	s := &Syncer{Dir: dir, Instance: "t"}
	api := estate("vc-1", "vc-2")
	if _, err := s.Sync(context.Background(), fakeAPI(api, ""), nil); err != nil {
		t.Fatal(err)
	}
	notModified := func(changed map[string]string, fulls *[]string) Fetch {
		return func(ctx context.Context, kind string) (*Download, error) {
			if IsFullFetch(ctx) {
				*fulls = append(*fulls, kind)
			} else if _, ok := changed[kind]; !ok {
				return &Download{Kind: kind, Unchanged: true}, nil
			}
			body := api[kind]
			if b, ok := changed[kind]; ok {
				body = b
			}
			return ParseDownload(kind, strings.NewReader(body))
		}
	}
	var fulls []string
	res, err := s.Sync(context.Background(), notModified(nil, &fulls), nil)
	if err != nil || !res.Unchanged || res.Changed() || len(fulls) != 0 || res.Objects() != 6 {
		t.Fatalf("all 304: %v %+v fulls %v", err, res, fulls)
	}
	vm := strings.ReplaceAll(api[KindVM], `"hostname"`, `"datastore":"ds-x","hostname"`)
	res, err = s.Sync(context.Background(), notModified(map[string]string{KindVM: vm}, &fulls), nil)
	if err != nil || res.Unchanged || len(res.Written) != 2 || strings.Join(fulls, " ") != "esx ds" {
		t.Fatalf("vm changed: %v written %v fulls %v", err, res.Written, fulls)
	}
	ex, _ := (&Loader{}).Load(dir)
	if len(ex) != 2 || len(ex[0].ESX) != 1 || len(ex[0].DS) != 1 || ex[0].VMs["vm-vc-1"].Datastore != "ds-x" {
		t.Fatalf("files: %+v", ex[0])
	}
	// A file removed behind the Syncer's back: 304 is not enough.
	os.Remove(filepath.Join(dir, FileName("vc-2")))
	fulls = nil
	res, err = s.Sync(context.Background(), notModified(nil, &fulls), nil)
	if err != nil || res.Unchanged || len(fulls) != 3 || dirFiles(t, dir) != "vc-1 vc-2" {
		t.Fatalf("missing file: %v %+v fulls %v files %s", err, res, fulls, dirFiles(t, dir))
	}
}
