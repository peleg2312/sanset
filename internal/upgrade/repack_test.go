package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenRepackedWithoutTopFolderEntry: a bundle packed again (by hand, a
// transfer tool or 7-Zip) may list sanset-bundle-<v>/release.json first,
// with no entry for the folder itself. It is the same signed release.
func TestOpenRepackedWithoutTopFolderEntry(t *testing.T) {
	pub, priv := keys(t)
	ks, _ := ParsePublicKeys(pub)
	src := t.TempDir()
	writeRelease(t, src, priv, "v1.3.1")
	file := filepath.Join(t.TempDir(), "repacked.tar.gz")
	f, _ := os.Create(file)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, rel := range []string{ManifestName, SigName, "sanset-1.0.0.tgz", "images.tar", "bin/sanset"} {
		b, err := os.ReadFile(filepath.Join(src, rel))
		if err != nil {
			t.Fatal(err)
		}
		tw.WriteHeader(&tar.Header{Name: "sanset-bundle-v1.3.1/" + rel, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(b))})
		tw.Write(b)
	}
	tw.Close()
	gz.Close()
	f.Close()
	rel, err := Open(file, filepath.Join(t.TempDir(), "out"), ks)
	if err != nil || rel.Version != "v1.3.1" {
		t.Fatalf("%v %+v", err, rel)
	}
}

// TestPublicKeysBOM: release.pub saved by Windows Notepad starts with a BOM.
func TestPublicKeysBOM(t *testing.T) {
	pub, _ := keys(t)
	for _, b := range [][]byte{append([]byte("\ufeff"), pub...), []byte("\ufeff# release key\r\n" + string(pub[:len(pub)-1]) + "\r\n")} {
		if ks, err := ParsePublicKeys(b); err != nil || len(ks) != 1 {
			t.Errorf("%q: %v", b[:12], err)
		}
	}
}
