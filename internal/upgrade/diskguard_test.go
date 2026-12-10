package upgrade

import (
	"archive/tar"
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The agent tests must not depend on the machine's own free space.
func TestMain(m *testing.M) {
	diskSpace = func(string) (int64, int64, error) { return 100 << 30, 200 << 30, nil }
	os.Exit(m.Run())
}

func fakeDisk(t *testing.T, free func() int64) {
	t.Helper()
	old := diskSpace
	diskSpace = func(string) (int64, int64, error) { return free(), 200 << 30, nil }
	t.Cleanup(func() { diskSpace = old })
}

// An upload that would leave the node's disk too full is stopped, with
// nothing left behind and nothing run.
func TestUploadStopsBeforeDiskFull(t *testing.T) {
	h := newHarness(t)
	fakeDisk(t, func() int64 { return 12 << 30 }) // under a tenth of 200 GiB
	_, err := h.upload("node-1", h.bundle("v1.2.0", bundleOpts{}), UploadOptions{})
	var ae *AgentError
	if !errors.As(err, &ae) || ae.Code != http.StatusInsufficientStorage || !strings.Contains(ae.Msg, "GB free") {
		t.Fatalf("got %v", err)
	}
	for _, d := range []string{"incoming", "releases"} {
		if ents, _ := os.ReadDir(filepath.Join(h.cfgs["node-1"].StateDir, d)); len(ents) != 0 {
			t.Errorf("%s left behind: %v", d, ents)
		}
	}
	if st := h.c.status(t); st.State != StateIdle {
		t.Errorf("status changed: %+v", st)
	}
}

func tarOf(t *testing.T, hdrs ...tar.Header) string {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, h := range hdrs {
		body := strings.Repeat("x", int(h.Size))
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	p := filepath.Join(t.TempDir(), "up.tar")
	os.WriteFile(p, b.Bytes(), 0o600)
	return p
}

// Extract runs before the signature is checked, on any uploaded file:
// nothing may land outside dest, and a disk running low stops it midway.
func TestExtractRefusesUnsafe(t *testing.T) {
	reg := func(name string, size int64) tar.Header {
		return tar.Header{Name: name, Typeflag: tar.TypeReg, Size: size, Mode: 0o644}
	}
	for name, c := range map[string]struct {
		hdrs []tar.Header
		want string
	}{
		"dot-dot":        {[]tar.Header{reg("../evil", 1)}, "unsafe path"},
		"dot-dot inside": {[]tar.Header{reg("a/../../evil", 1)}, "unsafe path"},
		"absolute":       {[]tar.Header{reg("/etc/evil", 1)}, "unsafe path"},
		"out of top":     {[]tar.Header{{Name: "top/", Typeflag: tar.TypeDir, Mode: 0o755}, reg("top/../evil", 1)}, "outside the top folder"},
		"symlink":        {[]tar.Header{{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc"}}, "not a regular file"},
		"hard link":      {[]tar.Header{{Name: "l", Typeflag: tar.TypeLink, Linkname: "/etc/shadow"}}, "not a regular file"},
		"same name":      {[]tar.Header{reg("a", 1), reg("a", 1)}, "exists"},
	} {
		dest := filepath.Join(t.TempDir(), "out")
		err := Extract(tarOf(t, c.hdrs...), dest)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dest), "evil")); err == nil {
			t.Errorf("%s: wrote outside dest", name)
		}
	}
	// Disk check while unpacking: fine at first, then low.
	calls := 0
	fakeDisk(t, func() int64 {
		calls++
		if calls > 1 {
			return 1 << 30
		}
		return 100 << 30
	})
	big := tarOf(t, reg("big", guardEvery+1))
	if err := Extract(big, filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatalf("Extract (CLI, CI) has no disk guard: %v", err)
	}
	calls = 0
	err := extract(big, filepath.Join(t.TempDir(), "out"), true, nil, nil, nil)
	var full *DiskFullError
	if !errors.As(err, &full) {
		t.Fatalf("low disk while unpacking: %v", err)
	}
}

// The check before an upload gives the reasons an upload would get.
func TestUploadCheck(t *testing.T) {
	h := newHarness(t)
	get := func(size int64) int {
		return h.httpGet(t, h.client("node-1").BaseURL+"/v1/upload/check?size="+strconv.FormatInt(size, 10), testToken)
	}
	if c := get(400 << 20); c != http.StatusOK {
		t.Fatalf("room: %d", c)
	}
	fakeDisk(t, func() int64 { return 22 << 30 }) // 20 GiB + 2 GiB kept: no room for 2x 400 MiB
	if c := get(400 << 20); c != http.StatusInsufficientStorage {
		t.Fatalf("disk: %d", c)
	}
	if c := get(MaxFileBytes + 1); c != http.StatusRequestEntityTooLarge {
		t.Fatalf("too big: %d", c)
	}
	if c := h.httpGet(t, h.client("node-1").BaseURL+"/v1/upload/check?size=1", ""); c != http.StatusUnauthorized && c != http.StatusForbidden {
		t.Fatalf("no token: %d", c)
	}
}
