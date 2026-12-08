package advisory

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/upgrade"
)

// The pack's signed manifest and its signature, at the top of the archive.
// Signing uses the same ed25519 keys as upgrade files (docs/upgrades.md).
const (
	ManifestName = "pack.json"
	SigName      = "pack.sig"
	PackKind     = "sanset-advisory-pack"
	// MaxPackBytes caps an uploaded pack (compressed) and the files in it.
	MaxPackBytes = 32 << 20
	maxFiles     = 5000
)

// Manifest is pack.json: what the pack is and the sha256 of every other file.
type Manifest struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`    // "Storage advisories"
	Version string `json:"version"` // "2026-12-01": newer packs replace older ones
	Built   string `json:"built,omitempty"`
	BuiltBy string `json:"built_by,omitempty"`
	Notes   string `json:"notes,omitempty"`
	// Files maps every other file (slash separated) to its sha256.
	Files map[string]string `json:"files"`
}

// Pack is a verified pack's content.
type Pack struct {
	Manifest Manifest `json:"manifest"`
	Signer   string   `json:"signer"` // id of the key that signed it
	Rules    []Rule   `json:"rules"`
	EOS      []EOS    `json:"eos"`
	Docs     []Doc    `json:"docs"`
}

// Files in a pack besides the manifest: rules.json and rules/*.json (arrays
// of Rule), eos.json and eos/*.json (arrays of EOS), docs.json (array of Doc)
// with the text files it names (docs/*.txt).

// Read checks a pack archive (tar.gz or zip) against the trusted keys and
// returns its content. Nothing is kept from a pack that fails.
func Read(archive []byte, keys []ed25519.PublicKey) (*Pack, error) {
	files, err := unpack(archive)
	if err != nil {
		return nil, err
	}
	return FromFiles(files, keys)
}

// FromFiles checks an unpacked pack: signature, every file's sha256, no
// unlisted file, then parses and validates the rules.
func FromFiles(files map[string][]byte, keys []ed25519.PublicKey) (*Pack, error) {
	mb, ok := files[ManifestName]
	if !ok {
		return nil, fmt.Errorf("not an advisory pack (no %s)", ManifestName)
	}
	sb, ok := files[SigName]
	if !ok {
		return nil, fmt.Errorf("%w: no %s", upgrade.ErrSignature, SigName)
	}
	signer, err := verifySig(mb, sb, keys)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestName, err)
	}
	if m.Kind != PackKind {
		return nil, fmt.Errorf("%s: kind is %q, not %s (an upgrade file is uploaded under Upgrade)", ManifestName, m.Kind, PackKind)
	}
	if strings.TrimSpace(m.Version) == "" {
		return nil, fmt.Errorf("%s: no version", ManifestName)
	}
	var bad []string
	for p, want := range m.Files {
		b, ok := files[p]
		if !ok || sum(b) != want {
			bad = append(bad, p)
		}
	}
	for p := range files {
		if _, ok := m.Files[p]; !ok && p != ManifestName && p != SigName {
			bad = append(bad, p+" (not in pack.json)")
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return nil, fmt.Errorf("files changed or missing: %s", strings.Join(bad, ", "))
	}
	pk := &Pack{Manifest: m, Signer: signer, Rules: []Rule{}, EOS: []EOS{}, Docs: []Doc{}}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		b := files[p]
		switch {
		case p == "rules.json" || strings.HasPrefix(p, "rules/") && strings.HasSuffix(p, ".json"):
			var rs []Rule
			if err := json.Unmarshal(b, &rs); err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			pk.Rules = append(pk.Rules, rs...)
		case p == "eos.json" || strings.HasPrefix(p, "eos/") && strings.HasSuffix(p, ".json"):
			var es []EOS
			if err := json.Unmarshal(b, &es); err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			pk.EOS = append(pk.EOS, es...)
		case p == "docs.json":
			if err := json.Unmarshal(b, &pk.Docs); err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
		}
	}
	seen := map[string]bool{}
	for i := range pk.Rules {
		r := &pk.Rules[i]
		if err := r.Validate(); err != nil {
			return nil, err
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("rule %s is in the pack twice", r.ID)
		}
		seen[r.ID] = true
		r.Source = "pack"
	}
	for i := range pk.EOS {
		if err := pk.EOS[i].Validate(); err != nil {
			return nil, err
		}
	}
	for i := range pk.Docs {
		d := &pk.Docs[i]
		if d.ID == "" || seen["doc:"+d.ID] {
			return nil, fmt.Errorf("docs.json: doc %q has no id or is there twice", d.Title)
		}
		seen["doc:"+d.ID] = true
		b, ok := files[d.File]
		if !ok {
			return nil, fmt.Errorf("docs.json: %s names %s, not in the pack", d.ID, d.File)
		}
		d.Text = Clip(string(b), MaxDocText)
	}
	return pk, nil
}

// Clip cuts s to at most n bytes on a rune boundary.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func verifySig(manifest, sigFile []byte, keys []ed25519.PublicKey) (string, error) {
	f := strings.Fields(string(sigFile))
	if len(f) != 2 {
		return "", fmt.Errorf("%w: bad %s", upgrade.ErrSignature, SigName)
	}
	sig, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return "", fmt.Errorf("%w: bad %s", upgrade.ErrSignature, SigName)
	}
	for _, k := range keys {
		if ed25519.Verify(k, manifest, sig) {
			return upgrade.KeyID(k), nil
		}
	}
	return "", fmt.Errorf("%w (signed by key %s)", upgrade.ErrSignature, f[0])
}

// unpack reads a tar.gz or zip into memory: regular files only, safe paths,
// at most MaxPackBytes in all. A single top folder (pack-2026-12/) is dropped.
func unpack(b []byte) (map[string][]byte, error) {
	if len(b) > MaxPackBytes {
		return nil, fmt.Errorf("the pack is larger than %d MiB", MaxPackBytes>>20)
	}
	files := map[string][]byte{}
	total := 0
	add := func(name string, r io.Reader) error {
		name = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, "\\", "/")), "/")
		if name == "" || name == "." || strings.HasPrefix(name, "..") {
			return fmt.Errorf("unsafe path %q in the pack", name)
		}
		if len(files) >= maxFiles {
			return fmt.Errorf("more than %d files in the pack", maxFiles)
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(MaxPackBytes-total+1)))
		if err != nil {
			return err
		}
		total += len(data)
		if total > MaxPackBytes {
			return fmt.Errorf("the pack unpacks to more than %d MiB", MaxPackBytes>>20)
		}
		files[name] = data
		return nil
	}
	switch {
	case len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b:
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("pack: %w", err)
			}
			switch h.Typeflag {
			case tar.TypeReg:
				if err := add(h.Name, tr); err != nil {
					return nil, err
				}
			case tar.TypeDir, tar.TypeXGlobalHeader:
			default:
				return nil, fmt.Errorf("%s: not a regular file", h.Name)
			}
		}
	case len(b) > 2 && b[0] == 'P' && b[1] == 'K':
		zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return nil, fmt.Errorf("pack: %w", err)
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if !f.Mode().IsRegular() {
				return nil, fmt.Errorf("%s: not a regular file", f.Name)
			}
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			err = add(f.Name, rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("not a .tar.gz or .zip file")
	}
	return stripTop(files), nil
}

// stripTop drops one folder that holds every file (an archive of a folder).
func stripTop(files map[string][]byte) map[string][]byte {
	if _, ok := files[ManifestName]; ok {
		return files
	}
	top := ""
	for p := range files {
		i := strings.Index(p, "/")
		if i < 0 || top != "" && p[:i] != top {
			return files
		}
		top = p[:i]
	}
	out := map[string][]byte{}
	for p, b := range files {
		out[strings.TrimPrefix(p, top+"/")] = b
	}
	return out
}

// Build signs the pack folder dir (rules.json, eos.json, docs.json, docs/...)
// and writes it as a tar.gz to out. It writes pack.json and pack.sig into dir.
func Build(dir string, m Manifest, priv ed25519.PrivateKey, out io.Writer) error {
	m.Kind = PackKind
	if m.Built == "" {
		m.Built = time.Now().UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(m.Version) == "" {
		return errors.New("version is needed (e.g. 2026-12-01)")
	}
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() || rel == ManifestName || rel == SigName {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", rel)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = b
		return nil
	})
	if err != nil {
		return err
	}
	m.Files = map[string]string{}
	for p, b := range files {
		m.Files[p] = sum(b)
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	mb = append(mb, '\n')
	sig := upgrade.KeyID(priv.Public().(ed25519.PublicKey)) + " " + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, mb)) + "\n"
	files[ManifestName], files[SigName] = mb, []byte(sig)
	// Check the result the way SANset will, before anyone carries it in.
	if _, err := FromFiles(files, []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), mb, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, SigName), []byte(sig), 0o644); err != nil {
		return err
	}
	return WriteTarGz(files, out)
}

// WriteTarGz writes files as a tar.gz, manifest first, in name order.
func WriteTarGz(files map[string][]byte, out io.Writer) error {
	names := make([]string, 0, len(files))
	for p := range files {
		if p != ManifestName && p != SigName {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	names = append([]string{ManifestName, SigName}, names...)
	zw := gzip.NewWriter(out)
	tw := tar.NewWriter(zw)
	for _, p := range names {
		b, ok := files[p]
		if !ok {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}); err != nil {
			return err
		}
		if _, err := tw.Write(b); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

// SignFiles signs an in-memory pack (the demo's sample and tests): it adds
// pack.json and pack.sig to files.
func SignFiles(files map[string][]byte, m Manifest, priv ed25519.PrivateKey) error {
	m.Kind = PackKind
	m.Files = map[string]string{}
	for p, b := range files {
		if p != ManifestName && p != SigName {
			m.Files[p] = sum(b)
		}
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	mb = append(mb, '\n')
	files[ManifestName] = mb
	files[SigName] = []byte(upgrade.KeyID(priv.Public().(ed25519.PublicKey)) + " " + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, mb)) + "\n")
	return nil
}
