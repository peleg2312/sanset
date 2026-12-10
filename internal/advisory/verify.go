package advisory

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/upgrade"
)

// Unpack reads a pack archive (tar.gz or zip) into memory: regular files
// only, safe paths, size capped. Any kind of signed pack (advisories,
// interop) uses it.
func Unpack(archive []byte) (map[string][]byte, error) { return unpack(archive) }

// Verify checks an unpacked signed pack of the given kind: the signature by
// a trusted key, the kind and version in pack.json, every file's sha256 and
// no file pack.json does not list. what names the pack in errors ("advisory
// pack"); hint says where another kind of file goes.
func Verify(files map[string][]byte, keys []ed25519.PublicKey, kind, what, hint string) (Manifest, string, error) {
	var m Manifest
	mb, ok := files[ManifestName]
	if !ok {
		return m, "", fmt.Errorf("not an %s (no %s)", what, ManifestName)
	}
	sb, ok := files[SigName]
	if !ok {
		return m, "", fmt.Errorf("%w: no %s", upgrade.ErrSignature, SigName)
	}
	signer, err := verifySig(mb, sb, keys)
	if err != nil {
		return m, "", err
	}
	if err := json.Unmarshal(mb, &m); err != nil {
		return m, "", fmt.Errorf("%s: %w", ManifestName, err)
	}
	if m.Kind != kind {
		return m, "", fmt.Errorf("%s: kind is %q, not %s (%s)", ManifestName, m.Kind, kind, hint)
	}
	if strings.TrimSpace(m.Version) == "" {
		return m, "", fmt.Errorf("%s: no version", ManifestName)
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
		return m, "", fmt.Errorf("files changed or missing: %s", strings.Join(bad, ", "))
	}
	return m, signer, nil
}
