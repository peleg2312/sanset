package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func keys(t *testing.T) (pubs []byte, priv []byte) {
	t.Helper()
	p, s, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return []byte(p), []byte(s)
}

func writeRelease(t *testing.T, dir string, privLine []byte, v string) {
	t.Helper()
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "sanset-1.0.0.tgz"), []byte("chart"), 0o644)
	os.WriteFile(filepath.Join(dir, "images.tar"), []byte("images"), 0o644)
	os.WriteFile(filepath.Join(dir, "bin", "sanset"), []byte("bin"), 0o755)
	priv, err := ParsePrivateKey(privLine)
	if err != nil {
		t.Fatal(err)
	}
	if err := Sign(dir, Release{Version: v, Chart: "sanset-1.0.0.tgz", Images: "images.tar", Binary: "bin/sanset"}, priv); err != nil {
		t.Fatal(err)
	}
}

func TestSignVerify(t *testing.T) {
	pub, priv := keys(t)
	ks, err := ParsePublicKeys(pub)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeRelease(t, dir, priv, "v1.2.0")
	rel, err := Verify(dir, ks)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "v1.2.0" || rel.Files["bin/sanset"] == "" {
		t.Fatalf("release %+v", rel)
	}

	// Another key: refused.
	pub2, _ := keys(t)
	ks2, _ := ParsePublicKeys(pub2)
	if _, err := Verify(dir, ks2); !errors.Is(err, ErrSignature) {
		t.Fatalf("other key: %v", err)
	}
	// Both keys trusted (key change): accepted.
	both, _ := ParsePublicKeys(append(append(pub2, '#', 'x', '\n'), pub...))
	if _, err := Verify(dir, both); err != nil {
		t.Fatalf("two keys: %v", err)
	}
	// A changed file, an added file, a changed manifest: refused.
	os.WriteFile(filepath.Join(dir, "images.tar"), []byte("evil"), 0o644)
	if _, err := Verify(dir, ks); err == nil || !strings.Contains(err.Error(), "images.tar") {
		t.Fatalf("changed file: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "images.tar"), []byte("images"), 0o644)
	os.WriteFile(filepath.Join(dir, "extra.sh"), []byte("x"), 0o755)
	if _, err := Verify(dir, ks); err == nil || !strings.Contains(err.Error(), "extra.sh") {
		t.Fatalf("added file: %v", err)
	}
	os.Remove(filepath.Join(dir, "extra.sh"))
	b, _ := os.ReadFile(filepath.Join(dir, ManifestName))
	os.WriteFile(filepath.Join(dir, ManifestName), []byte(strings.Replace(string(b), "v1.2.0", "v9.9.9", 1)), 0o644)
	if _, err := Verify(dir, ks); !errors.Is(err, ErrSignature) {
		t.Fatalf("edited manifest: %v", err)
	}
}

func tarGz(t *testing.T, src, out, top string, extra func(*tar.Writer)) {
	t.Helper()
	f, _ := os.Create(out)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(src, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{Name: top + "/" + rel + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		}
		b, _ := os.ReadFile(p)
		info, _ := d.Info()
		tw.WriteHeader(&tar.Header{Name: top + "/" + rel, Typeflag: tar.TypeReg, Mode: int64(info.Mode().Perm()), Size: int64(len(b))})
		tw.Write(b)
		return nil
	})
	if extra != nil {
		extra(tw)
	}
	tw.Close()
	gz.Close()
	f.Close()
}

func TestOpen(t *testing.T) {
	pub, priv := keys(t)
	ks, _ := ParsePublicKeys(pub)
	src := t.TempDir()
	writeRelease(t, src, priv, "v1.3.0")
	file := filepath.Join(t.TempDir(), "sanset-v1.3.0.upgrade")
	tarGz(t, src, file, "sanset-bundle-v1.3.0", nil)
	dest := filepath.Join(t.TempDir(), "v1.3.0")
	rel, err := Open(file, dest, ks)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "v1.3.0" {
		t.Fatal(rel.Version)
	}
	if st, err := os.Stat(filepath.Join(dest, "bin", "sanset")); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary not executable: %v", err)
	}

	for name, ex := range map[string]func(*tar.Writer){
		"link": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "sanset-bundle-v1.3.0/x", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		},
		"dotdot": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "sanset-bundle-v1.3.0/../../evil", Typeflag: tar.TypeReg, Size: 0})
		},
	} {
		bad := filepath.Join(t.TempDir(), name+".upgrade")
		tarGz(t, src, bad, "sanset-bundle-v1.3.0", ex)
		d := filepath.Join(t.TempDir(), "out")
		if _, err := Open(bad, d, ks); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("%s: left %s behind", name, d)
		}
	}
}

func TestVersions(t *testing.T) {
	order := []string{"v0.9.9", "v1.0.0-rc.1", "v1.0.0-rc.2", "v1.0.0", "1.0.1", "v1.2.0", "v1.10.0", "v2.0.0"}
	for i := range order {
		for j := range order {
			a, err := ParseVersion(order[i])
			if err != nil {
				t.Fatal(err)
			}
			b, _ := ParseVersion(order[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := a.Compare(b); got != want {
				t.Errorf("%s vs %s = %d, want %d", order[i], order[j], got, want)
			}
		}
	}
	for _, bad := range []string{"", "dev", "v1.2", "v1.02.0", "v1.2.3-", "7b40fc8"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestCheckPath(t *testing.T) {
	rel := &Release{Version: "v1.5.0", MinUpgradeFrom: "v1.2.0"}
	cases := []struct {
		from             string
		downgrade, force bool
		ok               bool
	}{
		{"", false, false, true},
		{"v1.2.0", false, false, true}, // skip 1.3, 1.4
		{"v1.4.9", false, false, true},
		{"v1.5.0", false, false, true},  // re-apply
		{"v1.1.0", false, false, false}, // too old
		{"v1.1.0", false, true, true},
		{"v1.6.0", false, false, false}, // downgrade
		{"v1.6.0", true, false, true},
		{"7b40fc8", false, false, false},
		{"7b40fc8", false, true, true},
	}
	for _, c := range cases {
		err := CheckPath(c.from, rel, c.downgrade, c.force)
		if (err == nil) != c.ok {
			t.Errorf("%s -> v1.5.0 (downgrade=%v force=%v): %v", c.from, c.downgrade, c.force, err)
		}
	}
}

// The signature is checked before anything is written: a file signed by
// another key, or with files the signed release.json does not list or with
// other contents, never gets past the first changed byte.
func TestOpenVerifiesBeforeUnpacking(t *testing.T) {
	pub, priv := keys(t)
	ks, _ := ParsePublicKeys(pub)
	src := t.TempDir()
	writeRelease(t, src, priv, "v1.4.0")
	top := "sanset-bundle-v1.4.0"

	// Another key: the disk is never even looked at (extract not started).
	_, priv2 := keys(t)
	other := t.TempDir()
	writeRelease(t, other, priv2, "v1.4.0")
	file := filepath.Join(t.TempDir(), "other.tgz")
	tarGz(t, other, file, top, nil)
	calls := 0
	fakeDisk(t, func() int64 { calls++; return 100 << 30 })
	dest := filepath.Join(t.TempDir(), "out")
	if _, err := open(file, dest, ks, true); !errors.Is(err, ErrSignature) {
		t.Fatalf("other key: %v", err)
	}
	if calls != 0 {
		t.Error("other key: unpacking started before the signature was checked")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("other key: dest created")
	}

	reg := func(name, body string) func(*tar.Writer) {
		return func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: top + "/" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
			tw.Write([]byte(body))
		}
	}
	for name, c := range map[string]struct {
		src  string
		ex   func(*tar.Writer)
		edit func(dir string)
		want string
	}{
		"unlisted file": {ex: reg("evil.sh", "x"), want: "evil.sh is not in the signed release.json"},
		"changed file":  {edit: func(d string) { os.WriteFile(filepath.Join(d, "images.tar"), []byte("evil"), 0o644) }, want: "images.tar does not match"},
		"missing file":  {edit: func(d string) { os.Remove(filepath.Join(d, "images.tar")) }, want: "files missing: images.tar"},
		"no signature":  {edit: func(d string) { os.Remove(filepath.Join(d, SigName)) }, want: "no release.sig"},
		"no manifest":   {edit: func(d string) { os.Remove(filepath.Join(d, ManifestName)) }, want: "not a sanset upgrade"},
		"second sig":    {ex: reg(SigName, "x y"), want: "release.sig"}, // found first, then refused while unpacking
	} {
		d := t.TempDir()
		writeRelease(t, d, priv, "v1.4.0")
		if c.edit != nil {
			c.edit(d)
		}
		f := filepath.Join(t.TempDir(), "bad.tgz")
		tarGz(t, d, f, top, c.ex)
		out := filepath.Join(t.TempDir(), "out")
		if _, err := Open(f, out, ks); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("%s: left %s behind", name, out)
		}
	}

	// release.json and release.sig first (as build.sh packs them): read
	// without going through the rest of the file.
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	for _, n := range []string{ManifestName, SigName} {
		body, _ := os.ReadFile(filepath.Join(src, n))
		tw.WriteHeader(&tar.Header{Name: top + "/" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		tw.Write(body)
	}
	tw.Flush()
	b.WriteString("not a tar header, the rest of a big file")
	first := filepath.Join(t.TempDir(), "first.tar")
	os.WriteFile(first, b.Bytes(), 0o600)
	m, s, err := readArchiveManifest(first)
	if err != nil || len(m) == 0 || len(s) == 0 {
		t.Fatalf("manifest first: %v", err)
	}
	if _, _, err := verifyManifestBytes(m, s, ks); err != nil {
		t.Fatal(err)
	}
}
