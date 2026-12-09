// Package upgrade is SANset's air-gapped upgrade: signed release files,
// version rules, and the per-node agent that applies them (docs/upgrades.md).
package upgrade

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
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
)

// ManifestName and SigName are the signed manifest and its signature at the
// top of every release folder (inside the upgrade file).
const (
	ManifestName = "release.json"
	SigName      = "release.sig"
	Product      = "sanset"
)

// Release is release.json: what the upgrade file holds and what it needs.
type Release struct {
	Product string `json:"product"`
	Version string `json:"version"`
	Built   string `json:"built,omitempty"`
	// MinUpgradeFrom is the oldest installed version that may upgrade straight
	// to this one. Versions in between can be skipped.
	MinUpgradeFrom string `json:"min_upgrade_from,omitempty"`
	// Chart is the Helm chart file, Images the image archive and ImageList
	// the image names inside it. Binary is the static sanset binary.
	Chart     string   `json:"chart"`
	Images    string   `json:"images"`
	ImageList []string `json:"image_list,omitempty"`
	Binary    string   `json:"binary,omitempty"`
	Helm      string   `json:"helm,omitempty"`
	// K3s is the bundled k3s version, empty when the file carries none.
	K3s            string `json:"k3s,omitempty"`
	TopologySchema int    `json:"topology_schema,omitempty"`
	Notes          string `json:"notes,omitempty"`
	// Files maps every other file's path (slash separated) to its sha256.
	Files map[string]string `json:"files"`
}

// KeyID names a public key: the first 8 bytes of its sha256, hex.
func KeyID(pub ed25519.PublicKey) string {
	s := sha256.Sum256(pub)
	return hex.EncodeToString(s[:8])
}

const keyPrefix = "sanset-release-key ed25519 "
const privPrefix = "sanset-release-private-key ed25519 "

// GenerateKey makes a signing key pair, written in SANset's one-line format.
func GenerateKey() (pubLine, privLine string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return keyPrefix + base64.StdEncoding.EncodeToString(pub) + "\n",
		privPrefix + base64.StdEncoding.EncodeToString(priv.Seed()) + "\n", nil
}

// ParsePublicKeys reads a trust file: one key per line, # comments allowed.
// Several lines allow a key change: the old and the new key both trusted.
func ParsePublicKeys(b []byte) ([]ed25519.PublicKey, error) {
	var out []ed25519.PublicKey
	// A file saved by Windows Notepad starts with a byte order mark.
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, keyPrefix) {
			return nil, fmt.Errorf("line %d: not a sanset release public key", i+1)
		}
		k, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, keyPrefix))
		if err != nil || len(k) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("line %d: bad key", i+1)
		}
		out = append(out, ed25519.PublicKey(k))
	}
	if len(out) == 0 {
		return nil, errors.New("no public key")
	}
	return out, nil
}

// ParsePrivateKey reads a private key line.
func ParsePrivateKey(b []byte) (ed25519.PrivateKey, error) {
	s := strings.TrimSpace(string(b))
	if !strings.HasPrefix(s, privPrefix) {
		return nil, errors.New("not a sanset release private key")
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, privPrefix))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("bad private key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// Sign writes release.json (with the sha256 of every file in dir) and
// release.sig into dir. rel.Files is filled here.
func Sign(dir string, rel Release, priv ed25519.PrivateKey) error {
	rel.Product = Product
	if rel.Built == "" {
		rel.Built = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := ParseVersion(rel.Version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if rel.MinUpgradeFrom != "" {
		if _, err := ParseVersion(rel.MinUpgradeFrom); err != nil {
			return fmt.Errorf("min_upgrade_from: %w", err)
		}
	}
	files, err := hashTree(dir)
	if err != nil {
		return err
	}
	rel.Files = files
	for _, f := range []string{rel.Chart, rel.Images, rel.Binary, rel.Helm} {
		if f != "" && files[f] == "" {
			return fmt.Errorf("%s named in the release is not in %s", f, dir)
		}
	}
	b, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(dir, ManifestName), b, 0o644); err != nil {
		return err
	}
	sig := ed25519.Sign(priv, b)
	line := KeyID(priv.Public().(ed25519.PublicKey)) + " " + base64.StdEncoding.EncodeToString(sig) + "\n"
	return os.WriteFile(filepath.Join(dir, SigName), []byte(line), 0o644)
}

// ErrSignature is returned when no trusted key signed the release.
var ErrSignature = errors.New("release is not signed by a trusted key")

// Verify checks release.sig against the trusted keys, then every file's
// sha256, and that no unlisted file is present. It returns the release.
func Verify(dir string, keys []ed25519.PublicKey) (*Release, error) {
	rel, _, err := VerifyManifest(dir, keys)
	if err != nil {
		return nil, err
	}
	got, err := hashTree(dir)
	if err != nil {
		return nil, err
	}
	var bad []string
	for p, want := range rel.Files {
		if got[p] != want {
			bad = append(bad, p)
		}
	}
	for p := range got {
		if _, ok := rel.Files[p]; !ok {
			bad = append(bad, p+" (not in release)")
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return nil, fmt.Errorf("files changed or missing: %s", strings.Join(bad, ", "))
	}
	return rel, nil
}

// VerifyManifest checks only release.json against release.sig and returns
// the release and the id of the key that signed it. The files are not
// checked: use it before fetching them, then Verify.
func VerifyManifest(dir string, keys []ed25519.PublicKey) (*Release, string, error) {
	b, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, "", fmt.Errorf("not a sanset upgrade (no %s): %w", ManifestName, err)
	}
	sb, err := os.ReadFile(filepath.Join(dir, SigName))
	if err != nil {
		return nil, "", fmt.Errorf("%w: no %s", ErrSignature, SigName)
	}
	return verifyManifestBytes(b, sb, keys)
}

// verifyManifestBytes is VerifyManifest on release.json (b) and release.sig (sb).
func verifyManifestBytes(b, sb []byte, keys []ed25519.PublicKey) (*Release, string, error) {
	f := strings.Fields(string(sb))
	if len(f) != 2 {
		return nil, "", fmt.Errorf("%w: bad %s", ErrSignature, SigName)
	}
	sig, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, "", fmt.Errorf("%w: bad %s", ErrSignature, SigName)
	}
	signer := ""
	for _, k := range keys {
		if ed25519.Verify(k, b, sig) {
			signer = KeyID(k)
			break
		}
	}
	if signer == "" {
		return nil, "", fmt.Errorf("%w (signed by key %s)", ErrSignature, f[0])
	}
	var rel Release
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&rel); err != nil {
		return nil, "", fmt.Errorf("release.json: %w", err)
	}
	if rel.Product != Product {
		return nil, "", fmt.Errorf("release is for %q, not %s", rel.Product, Product)
	}
	if _, err := ParseVersion(rel.Version); err != nil {
		return nil, "", fmt.Errorf("release version: %w", err)
	}
	for p := range rel.Files {
		if !safeRelPath(p) {
			return nil, "", fmt.Errorf("release.json: unsafe path %q", p)
		}
	}
	return &rel, signer, nil
}

// safeRelPath accepts a clean, relative, slash-separated path inside the
// release folder.
func safeRelPath(p string) bool {
	return p != "" && p != "." && !strings.HasPrefix(p, "/") && path.Clean(p) == p &&
		p != ".." && !strings.HasPrefix(p, "../") && !strings.Contains(p, "\\")
}

// hashTree hashes every regular file under dir except the manifest and
// signature. Links and other special files are refused.
func hashTree(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", rel)
		}
		if rel == ManifestName || rel == SigName {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		out[rel] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return out, err
}
