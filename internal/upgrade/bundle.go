package upgrade

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// MaxFileBytes bounds what an upgrade file may unpack to (k3s images are the
// biggest part, about 255 MB compressed).
var MaxFileBytes int64 = 8 << 30

// Extract unpacks an upgrade file (tar or tar.gz) into dest. The archive may
// hold one top folder (sanset-bundle-<v>/...), which is stripped. Only
// regular files and folders are accepted; absolute paths, .. and links are
// refused. dest must be empty or missing. Nothing is verified: Open reads
// the signature first.
func Extract(file, dest string) error { return extract(file, dest, false, nil, nil, nil) }

// errStop ends walkArchive early without an error.
var errStop = errors.New("stop")

// manifestMax bounds release.json and release.sig read from an unverified file.
const manifestMax = 4 << 20

// walkArchive calls fn for every folder and regular file of an upgrade file,
// with its path inside the release folder (top folder stripped). It refuses
// unsafe paths, links and special files, and more than MaxFileBytes in all,
// before fn sees them. fn returning errStop ends the walk with no error.
func walkArchive(file string, fn func(name string, h *tar.Header, r io.Reader) error) error {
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
	tr := tar.NewReader(r)
	var total int64
	prefix := ""
	first := true
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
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
			// A bundle packed again by hand or by a transfer tool may
			// list its files without the top folder's own entry
			// (sanset-bundle-<v>/release.json first): same top folder.
			if top, _, ok := strings.Cut(name, "/"); ok && strings.HasPrefix(top, "sanset-") {
				prefix = top + "/"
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
		switch h.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			total += h.Size
			if total > MaxFileBytes {
				return fmt.Errorf("%s unpacks to more than %d bytes", file, MaxFileBytes)
			}
		default:
			return fmt.Errorf("%s: %q is not a regular file or folder", file, h.Name)
		}
		if err := fn(name, h, tr); err != nil {
			if errors.Is(err, errStop) {
				return nil
			}
			return err
		}
	}
}

// readArchiveManifest reads release.json and release.sig out of an upgrade file
// without writing anything. The bundle puts them first (deploy/bundle/build.sh),
// so this reads a few kilobytes; an older bundle with them further in is read
// through once, still without writing.
func readArchiveManifest(file string) (manifest, sig []byte, err error) {
	err = walkArchive(file, func(name string, h *tar.Header, r io.Reader) error {
		if h.Typeflag != tar.TypeReg || (name != ManifestName && name != SigName) {
			return nil
		}
		if h.Size > manifestMax {
			return fmt.Errorf("%s is too big", name)
		}
		if (name == ManifestName && manifest != nil) || (name == SigName && sig != nil) {
			return fmt.Errorf("%s twice", name)
		}
		b, err := io.ReadAll(io.LimitReader(r, manifestMax))
		if err != nil {
			return err
		}
		if name == ManifestName {
			manifest = b
		} else {
			sig = b
		}
		if manifest != nil && sig != nil {
			return errStop
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if manifest == nil {
		return nil, nil, fmt.Errorf("not a sanset upgrade (no %s)", ManifestName)
	}
	if sig == nil {
		return nil, nil, fmt.Errorf("%w: no %s", ErrSignature, SigName)
	}
	return manifest, sig, nil
}

// extract is Extract; with guard it stops before the disk under dest gets
// too full (the agent, on a k3s node: diskGuard). With rel (verified), only
// the files release.json lists are written, each checked against its
// sha256 while it is written, and release.json/release.sig must be the
// bytes that were verified.
func extract(file, dest string, guard bool, rel *Release, manifest, sig []byte) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if ents, _ := os.ReadDir(dest); len(ents) > 0 {
		return fmt.Errorf("%s is not empty", dest)
	}
	var dg *diskGuard
	if guard {
		var err error
		if dg, err = newDiskGuard(nil, dest); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	err := walkArchive(file, func(name string, h *tar.Header, r io.Reader) error {
		target := filepath.Join(dest, filepath.FromSlash(name))
		if h.Typeflag == tar.TypeDir {
			return os.MkdirAll(target, 0o755)
		}
		want := ""
		if rel != nil {
			var ok bool
			switch name {
			case ManifestName:
				want, ok = sha256Hex(manifest), true
			case SigName:
				want, ok = sha256Hex(sig), true
			default:
				want, ok = rel.Files[name]
			}
			if !ok {
				return fmt.Errorf("%s is not in the signed %s", name, ManifestName)
			}
			seen[name] = true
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
		var to io.Writer = out
		if dg != nil {
			dg.w, to = out, dg
		}
		sum := sha256.New()
		_, cerr := io.CopyN(io.MultiWriter(to, sum), r, h.Size)
		if err := out.Close(); cerr == nil {
			cerr = err
		}
		if cerr != nil {
			return cerr
		}
		if rel != nil && hex.EncodeToString(sum.Sum(nil)) != want {
			return fmt.Errorf("%s does not match the signed %s", name, ManifestName)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if rel != nil {
		var missing []string
		for p := range rel.Files {
			if !seen[p] {
				missing = append(missing, p)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return fmt.Errorf("files missing: %s", strings.Join(missing, ", "))
		}
	}
	return nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Open verifies an upgrade file and unpacks it into dest. The signature of
// release.json is checked first, read straight from the file, before anything
// is written; then only the files it lists are unpacked, each checked against
// its sha256 as it is written. On any error dest is removed, so nothing
// unverified is left behind.
func Open(file, dest string, keys []ed25519.PublicKey) (*Release, error) {
	return open(file, dest, keys, false)
}

func open(file, dest string, keys []ed25519.PublicKey, guard bool) (*Release, error) {
	manifest, sig, err := readArchiveManifest(file)
	if err != nil {
		return nil, err
	}
	signed, _, err := verifyManifestBytes(manifest, sig, keys)
	if err != nil {
		return nil, err
	}
	if err := extract(file, dest, guard, signed, manifest, sig); err != nil {
		os.RemoveAll(dest)
		return nil, err
	}
	// Again from disk: what is placed is what was signed.
	rel, err := Verify(dest, keys)
	if err != nil {
		os.RemoveAll(dest)
		return nil, err
	}
	return rel, nil
}
