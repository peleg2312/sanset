// Package kuparashit reads the kuparashit vCenter exports: one JSON document
// per vCenter with three maps keyed by object name (esx, vms, ds). It is the
// only source of VMware topology (SANset has no direct vCenter access).
//
// Assumed transport: one *.json file per vCenter in a directory. Assumed
// layout: {"vc": "...", "esx": {name: {...}}, "vms": {...}, "ds": {...}}.
// Both are unconfirmed; see docs/probe-results.md.
package kuparashit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Host is one ESXi host.
type Host struct {
	PWWNs   []string `json:"pwwns"`   // HBA WWPNs, normalised aa:bb:...
	LUNs    []string `json:"luns"`    // every NAA the host sees, normalised
	Cluster string   `json:"cluster"` // compute cluster
	FI      string   `json:"fi"`      // fabric interconnect
	URL     string   `json:"url"`
	VC      string   `json:"vc"`
}

// VM is one virtual machine.
type VM struct {
	Hostname  string  `json:"hostname"`  // ESXi host name in the same vCenter
	Datastore string  `json:"datastore"` // datastore name in the same vCenter
	NAAs      strList `json:"naas"`      // RDM NAAs; "not found" means none
	URL       string  `json:"url"`
}

// Datastore is one VMFS datastore.
type Datastore struct {
	NAA     string `json:"naa"`
	Cluster string `json:"cluster"` // DATASTORE cluster, not compute
	Size    num    `json:"size"`    // assumed bytes
	URL     string `json:"url"`
}

// Export is one vCenter's snapshot.
type Export struct {
	VC   string               `json:"vc"`
	ESX  map[string]Host      `json:"esx"`
	VMs  map[string]VM        `json:"vms"`
	DS   map[string]Datastore `json:"ds"`
	Hash string               `json:"-"` // sha256 of the file, to skip unchanged snapshots
	File string               `json:"-"`
}

// strList accepts a list of strings, a single string, null, or the
// sentinel "not found" (no RDM).
type strList []string

func (s *strList) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*s = nil
		return nil
	}
	if b[0] == '[' {
		var l []string
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		*s = l
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*s = []string{one}
	return nil
}

// num accepts a JSON number or a numeric string.
type num int64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(b)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("size %q: %w", s, err)
	}
	*n = num(f)
	return nil
}

// Parse decodes one export and normalises every identifier.
func Parse(b []byte, fallbackVC string) (*Export, error) {
	var e Export
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	e.Hash = hex.EncodeToString(sum[:])
	if e.VC == "" {
		for _, h := range e.ESX { // every host carries its vCenter
			if h.VC != "" {
				e.VC = h.VC
				break
			}
		}
	}
	if e.VC == "" {
		e.VC = fallbackVC
	}
	for name, h := range e.ESX {
		h.PWWNs = normAll(h.PWWNs, NormWWPN)
		h.LUNs = normAll(h.LUNs, NormNAA)
		if h.VC == "" {
			h.VC = e.VC
		}
		e.ESX[name] = h
	}
	for name, v := range e.VMs {
		var naas []string
		for _, n := range v.NAAs {
			if isNone(n) {
				continue
			}
			naas = append(naas, NormNAA(n))
		}
		v.NAAs = dedupe(naas)
		e.VMs[name] = v
	}
	for name, d := range e.DS {
		d.NAA = NormNAA(d.NAA)
		e.DS[name] = d
	}
	return &e, nil
}

// LoadDir reads every *.json in dir. The file name (without .json) is the
// vCenter name when the document does not say.
func LoadDir(dir string) ([]*Export, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Export
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		e, err := Parse(b, strings.TrimSuffix(filepath.Base(f), ".json"))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		e.File = f
		out = append(out, e)
	}
	return out, nil
}

func isNone(s string) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	return s == "" || s == "not found"
}

// NormNAA lower-cases and adds the "naa." prefix: "60000970...", "NAA.6000..." -> "naa.6000...".
func NormNAA(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || strings.Contains(s, ".") {
		return s
	}
	return "naa." + s
}

// NormWWPN gives lower-case colon form: "500143802426BAF4" or "50-01-..." -> "50:01:43:80:24:26:ba:f4".
func NormWWPN(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "0x")
	hexOnly := strings.NewReplacer(":", "", "-", "", " ", "").Replace(s)
	if len(hexOnly) != 16 {
		return s // leave anything unexpected as-is rather than mangle it
	}
	var b strings.Builder
	for i := 0; i < 16; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(hexOnly[i : i+2])
	}
	return b.String()
}

func normAll(in []string, f func(string) string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if n := f(s); n != "" {
			out = append(out, n)
		}
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	if len(in) < 2 {
		return in
	}
	sort.Strings(in)
	out := in[:1]
	for _, s := range in[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}
