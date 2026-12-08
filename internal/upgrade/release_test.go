package upgrade

import (
	"archive/tar"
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
