package interop

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/advisory"
)

// PackKind is the kind in an interop pack's pack.json. The pack is signed
// and checked exactly like an advisory pack (docs/advisories.md): the same
// keys, archive forms and manifest; only the kind and the files differ.
const PackKind = "sanset-interop-pack"

// Files in an interop pack besides pack.json and pack.sig:
//
//	interop.json, interop/*.json   rows in our JSON form (an array of Row)
//	interop/*.csv                  rows in our CSV form (docs/interop.md)
//	vcg/*.csv, vcg/*.json          Broadcom Compatibility Guide IO-device exports (converted)
//	docs.json + docs/*.txt         matrices as text (a PDF turned to text): the model drafts rows, an admin confirms

// FileInfo says what one file of the pack gave.
type FileInfo struct {
	Name     string `json:"name"`
	Format   string `json:"format"`
	Rows     int    `json:"rows"`
	Problems int    `json:"problems"`
}

// Pack is a verified interop pack's content.
type Pack struct {
	Manifest advisory.Manifest `json:"manifest"`
	Signer   string            `json:"signer"`
	Rows     []Row             `json:"rows"`
	Docs     []advisory.Doc    `json:"docs"`
	Files    []FileInfo        `json:"files"`
	// Problems: rows left out (did not parse or validate, or a repeated id), with file and line.
	Problems []string `json:"problems"`
}

// MaxProblems keeps the list of problems short (the count is in Files).
const MaxProblems = 200

// Read checks an interop pack archive against the trusted keys and returns
// its content. Nothing is kept from a pack whose signature or files fail.
func Read(archive []byte, keys []ed25519.PublicKey) (*Pack, error) {
	files, err := advisory.Unpack(archive)
	if err != nil {
		return nil, err
	}
	return FromFiles(files, keys)
}

// FromFiles checks an unpacked interop pack (signature, kind, sha256 of
// every file) and imports its rows. Rows that fail are reported, not fatal;
// a pack with no usable row and no text doc is refused.
func FromFiles(files map[string][]byte, keys []ed25519.PublicKey) (*Pack, error) {
	m, signer, err := advisory.Verify(files, keys, PackKind, "interop pack",
		"an advisory pack is loaded on the Advisories page, an upgrade file under Upgrade")
	if err != nil {
		return nil, err
	}
	pk := &Pack{Manifest: m, Signer: signer, Rows: []Row{}, Docs: []advisory.Doc{}, Files: []FileInfo{}, Problems: []string{}}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	problem := func(s string) {
		if len(pk.Problems) < MaxProblems {
			pk.Problems = append(pk.Problems, s)
		}
	}
	for _, p := range names {
		ours := p == "interop.json" || strings.HasPrefix(p, "interop/") && (strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".csv"))
		vcg := strings.HasPrefix(p, "vcg/") && (strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".csv"))
		switch {
		case ours || vcg:
			res, err := Import(p, files[p])
			if err != nil {
				return nil, err
			}
			if vcg && !strings.HasPrefix(res.Format, "vcg") {
				return nil, fmt.Errorf("%s: under vcg/ but not a Broadcom Compatibility Guide export (no model and release columns)", p)
			}
			fi := FileInfo{Name: p, Format: res.Format, Problems: len(res.Problems)}
			for _, pr := range res.Problems {
				problem(p + ": " + pr)
			}
			for _, r := range res.Rows {
				if seen[r.ID] {
					fi.Problems++
					problem(fmt.Sprintf("%s: row %s is in the pack twice; the first is kept", p, r.ID))
					continue
				}
				seen[r.ID] = true
				if !strings.HasPrefix(r.Origin, "vcg:") && !strings.HasPrefix(r.Origin, "csv:") {
					r.Origin = "pack"
				}
				pk.Rows = append(pk.Rows, r)
				fi.Rows++
			}
			pk.Files = append(pk.Files, fi)
		case p == "docs.json":
			if err := json.Unmarshal(files[p], &pk.Docs); err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
		}
	}
	docSeen := map[string]bool{}
	for i := range pk.Docs {
		d := &pk.Docs[i]
		if d.ID == "" || docSeen[d.ID] {
			return nil, fmt.Errorf("docs.json: doc %q has no id or is there twice", d.Title)
		}
		docSeen[d.ID] = true
		b, ok := files[d.File]
		if !ok {
			return nil, fmt.Errorf("docs.json: %s names %s, not in the pack", d.ID, d.File)
		}
		d.Text = advisory.Clip(string(b), advisory.MaxDocText)
	}
	if len(pk.Rows) == 0 && len(pk.Docs) == 0 {
		msg := "the pack has no usable row and no text doc"
		if len(pk.Problems) > 0 {
			msg += ": " + pk.Problems[0]
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return pk, nil
}

// Build signs the pack folder dir and writes it as a tar.gz to out (the
// rows are imported first, the way SANset will).
func Build(dir string, m advisory.Manifest, priv ed25519.PrivateKey, out io.Writer) (*Pack, error) {
	m.Kind = PackKind
	var pk *Pack
	err := advisory.BuildKind(dir, m, priv, out, func(files map[string][]byte) error {
		var err error
		pk, err = FromFiles(files, []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)})
		return err
	})
	return pk, err
}

// SignFiles signs an in-memory interop pack (the demo's sample and tests).
func SignFiles(files map[string][]byte, m advisory.Manifest, priv ed25519.PrivateKey) error {
	m.Kind = PackKind
	return advisory.SignKind(files, m, priv)
}
