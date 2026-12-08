package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// MaxFileBytes bounds what an upgrade file may unpack to (k3s images are the
// biggest part, about 255 MB compressed).
var MaxFileBytes int64 = 8 << 30

// Extract unpacks an upgrade file (tar or tar.gz) into dest. The archive may
// hold one top folder (sanset-bundle-<v>/...), which is stripped. Only
// regular files and folders are accepted; absolute paths, .. and links are
// refused. dest must be empty or missing.
func Extract(file, dest string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	head := make([]byte, 2)
	if _, err := io.ReadFull(f, head); err != nil {
		return fmt.Errorf("%s: too short to be an upgrade file", file)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if head[0] == 0x1f && head[1] == 0x8b {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		r = gz
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if ents, _ := os.ReadDir(dest); len(ents) > 0 {
		return fmt.Errorf("%s is not empty", dest)
	}
	tr := tar.NewReader(r)
	var total int64
	prefix := ""
	first := true
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." {
			continue
		}
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("%s: unsafe path %q", file, h.Name)
		}
		if first {
			first = false
			if h.Typeflag == tar.TypeDir && !strings.Contains(name, "/") {
				prefix = name + "/"
				continue
			}
		}
		if prefix != "" {
			if !strings.HasPrefix(name+"/", prefix) {
				return fmt.Errorf("%s: %q is outside the top folder", file, h.Name)
			}
			name = strings.TrimPrefix(name, prefix)
			if name == "" {
				continue
			}
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > MaxFileBytes {
				return fmt.Errorf("%s unpacks to more than %d bytes", file, MaxFileBytes)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, cerr := io.CopyN(out, tr, h.Size)
			if err := out.Close(); cerr == nil {
				cerr = err
			}
			if cerr != nil {
				return cerr
			}
		default:
			return fmt.Errorf("%s: %q is not a regular file or folder", file, h.Name)
		}
	}
	return nil
}

// Open unpacks an upgrade file into dest and verifies it. On any error dest
// is removed, so nothing unverified is left behind.
func Open(file, dest string, keys []ed25519.PublicKey) (*Release, error) {
	if err := Extract(file, dest); err != nil {
		os.RemoveAll(dest)
		return nil, err
	}
	rel, err := Verify(dest, keys)
	if err != nil {
		os.RemoveAll(dest)
		return nil, err
	}
	return rel, nil
}
