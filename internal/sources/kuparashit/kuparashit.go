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
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/sources"
)

// Host is one ESXi host.
type Host struct {
	PWWNs   strList `json:"pwwns"`   // HBA WWPNs, normalised aa:bb:...; one string or a list
	LUNs    strList `json:"luns"`    // every NAA the host sees, normalised; one string or a list
	Cluster string  `json:"cluster"` // compute cluster
	FI      string  `json:"fi"`      // fabric interconnect
	URL     string  `json:"url"`
	VC      string  `json:"vc"`
	// MP is each LUN's multipathing on this host, aligned with LUNs; nil
	// when the export has none (multipath.go). HBAs are HBA details when the
	// export gives them. MPForms are the key forms seen, for the probe.
	MP      []PathInfo `json:"-"`
	HBAs    []HBAInfo  `json:"-"`
	MPForms []string   `json:"-"`
	mpRaw   map[string]PathInfo
	// Build and HBADriver are optional (not every export has them): the
	// ESXi version/build ("8.0.3-24022510" or "ESXi 8.0U3c") and the FC HBA
	// driver ("lpfc 14.4.0.12"). They feed the version history and the
	// Rollouts page. Field names are a guess: docs/rollouts.md.
	Build     string `json:"build,omitempty"`
	HBADriver string `json:"hba_driver,omitempty"`
}

// VM is one virtual machine. Its datastore keys are read in vmds.go.
type VM struct {
	Hostname  string  `json:"hostname"`  // ESXi host name in the same vCenter
	Datastore string  `json:"datastore"` // home datastore name in the same vCenter
	NAAs      strList `json:"naas"`      // RDM NAAs; "not found" means none
	URL       string  `json:"url"`
	// Datastores is every datastore the export names for the VM, home
	// first; nil when it names only Datastore. See AllDatastores.
	Datastores []string `json:"-"`
	// DSForms are the datastore key forms this record used (DSForm*).
	DSForms []string `json:"-"`
}

// Datastore is one datastore. Its naa may be one device, a list (a VMFS
// spanning several extents, head first) or no device at all (NFS, vSAN,
// vVols): see vmds.go.
type Datastore struct {
	NAA     string `json:"naa"`     // its (head) device; "" when none
	Cluster string `json:"cluster"` // DATASTORE cluster, not compute
	Size    num    `json:"size"`    // bytes; read from a number or "1.65TB" (ParseSize)
	URL     string `json:"url"`
	// BadSize is the size as given when ParseSize could not read it (Size
	// is then 0). One bad size no longer fails the whole vCenter.
	BadSize string `json:"-"`
	// Extents is every device of a datastore on several, head first; nil
	// for one. See Devices.
	Extents []string `json:"-"`
	// NotSAN is what the export gave instead of a device (an NFS export,
	// a vSAN id), when it gave something; such a datastore has no LUN.
	NotSAN string `json:"-"`
}

// Export is one vCenter's snapshot.
type Export struct {
	VC   string               `json:"vc"`
	ESX  map[string]Host      `json:"esx"`
	VMs  map[string]VM        `json:"vms"`
	DS   map[string]Datastore `json:"ds"`
	Hash string               `json:"-"` // sha256 of the file, to skip unchanged snapshots
	File string               `json:"-"`
	// Problems found while reading: duplicate names, or why the last good
	// parse is served instead of this file. Also counted in
	// sanset_source_problems_total{source="kuparashit"}.
	Problems []string `json:"-"`
	// Unread: the file did not parse and there is no good copy of it. The
	// export is empty; the topology records the vCenter as unread so that
	// no LUN it might use is called safe to remove.
	Unread bool `json:"-"`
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
		var raw []json.RawMessage
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
		l := make([]string, 0, len(raw))
		for _, r := range raw {
			v, err := strItem(r)
			if err != nil {
				return err
			}
			if v != "" {
				l = append(l, v)
			}
		}
		*s = l
		return nil
	}
	one, err := strItem(b)
	if err != nil {
		return err
	}
	*s = []string{one}
	return nil
}

// strItem reads one list item: a string, or a number kept digit for digit
// (a WWPN written as a 64-bit integer does not fit a float). null is "".
func strItem(b json.RawMessage) (string, error) {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0 || string(b) == "null":
		return "", nil
	case b[0] == '"':
		var v string
		err := json.Unmarshal(b, &v)
		return v, err
	case b[0] == '-' || b[0] >= '0' && b[0] <= '9':
		var n json.Number
		err := json.Unmarshal(b, &n)
		return n.String(), err
	}
	return "", fmt.Errorf("list item %.20s is not a string", b)
}

// num is a size in bytes. It accepts a JSON number, a numeric string, or a
// size with a unit ("1.65TB", "800 GB", "2TiB", "1,5 TB"): see ParseSize.
// A size it cannot read becomes 0 instead of failing the whole file.
type num int64

func (n *num) UnmarshalJSON(b []byte) error {
	v, _ := ParseSize(b)
	*n = num(v)
	return nil
}

// sizeUnits are the multipliers of the units a size may carry. KB, MB, GB,
// TB and PB are taken as binary (1024), like vSphere, which shows a 2 TiB
// datastore as "2 TB"; the IEC forms (KiB...) are binary by name.
var sizeUnits = map[string]float64{
	"": 1, "b": 1, "byte": 1, "bytes": 1,
	"k": 1 << 10, "kb": 1 << 10, "kib": 1 << 10,
	"m": 1 << 20, "mb": 1 << 20, "mib": 1 << 20,
	"g": 1 << 30, "gb": 1 << 30, "gib": 1 << 30,
	"t": 1 << 40, "tb": 1 << 40, "tib": 1 << 40,
	"p": 1 << 50, "pb": 1 << 50, "pib": 1 << 50,
}

var thousands = regexp.MustCompile(`^\d{1,3}(,\d{3})+(\.\d+)?$`)

// ParseSize reads a size in bytes from a raw JSON value: a number, a numeric
// string (bytes), or a string with a unit, with or without a space, any case,
// a decimal point or a decimal comma ("1,65TB"), thousands commas
// ("1,234,567"). null and "" are 0 with no error. Anything else is 0 and an
// error naming what was given.
func ParseSize(b []byte) (int64, error) {
	b = bytes.TrimSpace(b)
	s := string(b)
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return 0, fmt.Errorf("size %s: not a string", b)
		}
	}
	raw := s
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return 0, nil
	}
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' || s[i] == ',' || s[i] == '+' || s[i] == '-' || s[i] == 'e' && i > 0 && i+1 < len(s) && (s[i+1] >= '0' && s[i+1] <= '9' || s[i+1] == '+' || s[i+1] == '-')) {
		i++
	}
	number, unit := s[:i], strings.ToLower(strings.TrimSpace(s[i:]))
	mul, ok := sizeUnits[unit]
	if !ok || number == "" {
		return 0, fmt.Errorf("size %q not understood", raw)
	}
	switch {
	case thousands.MatchString(number):
		number = strings.ReplaceAll(number, ",", "")
	case strings.Count(number, ",") == 1 && !strings.Contains(number, "."):
		number = strings.Replace(number, ",", ".", 1)
	}
	f, err := strconv.ParseFloat(number, 64)
	if err != nil || f < 0 || math.IsInf(f, 0) || math.IsNaN(f) || f*mul > math.MaxInt64/2 {
		return 0, fmt.Errorf("size %q not understood", raw)
	}
	return int64(math.Round(f * mul)), nil
}

// Parse decodes one export and normalises every identifier.
func Parse(b []byte, fallbackVC string) (*Export, error) {
	b = CleanText(b) // a BOM or UTF-16 from a Windows tool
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
	// Hosts of one cluster list the same NAAs: one string per NAA, not one
	// per host and NAA (at site size millions of copies, hundreds of MB).
	in := map[string]string{}
	intern := func(s string) string {
		if x, ok := in[s]; ok {
			return x
		}
		in[s] = s
		return s
	}
	naa := func(s string) string { return intern(NormNAA(s)) }
	for name, h := range e.ESX {
		h.PWWNs = normAll(h.PWWNs, NormWWPN)
		h.LUNs = normAll(h.LUNs, naa)
		h.alignMP()
		if len(h.PWWNs) == 0 {
			h.PWWNs = nil
		}
		if len(h.LUNs) == 0 {
			h.LUNs = nil
		}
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
			naas = append(naas, naa(n))
		}
		v.NAAs = dedupe(naas)
		e.VMs[name] = v
	}
	var badSize []string
	for name, d := range e.DS {
		if d.BadSize != "" {
			badSize = append(badSize, fmt.Sprintf("%s=%q", name, d.BadSize))
		}
		e.DS[name] = d.normDevices()
	}
	if len(badSize) > 0 {
		sort.Strings(badSize)
		e.Problems = append(e.Problems, fmt.Sprintf("%d datastore sizes not understood (size left empty): %s", len(badSize), preview(badSize)))
	}
	for sec, names := range duplicateKeys(b) {
		e.Problems = append(e.Problems, fmt.Sprintf("%d duplicate %s names in one export (last one kept): %s", len(names), sec, preview(names)))
	}
	sort.Strings(e.Problems)
	return &e, nil
}

// duplicateKeys finds names that appear twice in the esx, vms or ds map of
// one export. encoding/json silently keeps the last one; this tells.
func duplicateKeys(b []byte) map[string][]string {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	out := map[string][]string{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return out
		}
		key, _ := t.(string)
		if key != "esx" && key != "vms" && key != "ds" {
			if skipValue(d) != nil {
				return out
			}
			continue
		}
		t, err = d.Token()
		if err != nil {
			return out
		}
		if t != json.Delim('{') {
			if dl, ok := t.(json.Delim); ok && dl == '[' {
				if skipRest(d) != nil {
					return out
				}
			}
			continue
		}
		seen := map[string]int{}
		for d.More() {
			t, err := d.Token()
			if err != nil {
				return out
			}
			name, _ := t.(string)
			if seen[name]++; seen[name] == 2 {
				out[key] = append(out[key], name)
			}
			if skipValue(d) != nil {
				return out
			}
		}
		if _, err := d.Token(); err != nil { // closing }
			return out
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// skipValue reads one whole value without keeping it. Decode, not Token by
// Token: a host lists thousands of NAAs and Token allocates per element.
func skipValue(d *json.Decoder) error {
	var raw json.RawMessage
	return d.Decode(&raw)
}

// skipRest reads to the end of the object or array just opened.
func skipRest(d *json.Decoder) error {
	for depth := 1; depth > 0; {
		t, err := d.Token()
		if err != nil {
			return err
		}
		if dl, ok := t.(json.Delim); ok {
			switch dl {
			case '{', '[':
				depth++
			default:
				depth--
			}
		}
	}
	return nil
}

func preview(names []string) string {
	if len(names) > 5 {
		return strings.Join(names[:5], ", ") + ", ..."
	}
	return strings.Join(names, ", ")
}

// ShrinkHold is how long a much smaller export (0 hosts, or half the hosts
// or VMs gone) must last before it replaces the last good one.
const ShrinkHold = time.Hour

// Loader reads the export folder and keeps each file's last good parse, so
// one truncated, half-written or suddenly thin export never blocks or thins
// the topology. The zero value is ready to use.
type Loader struct {
	mu          sync.Mutex
	good        map[string]*Export   // file path -> last good parse
	parsed      map[string]parsed    // file path -> last parse and the file it came from
	shrinkSince map[string]time.Time // file path -> first shrunk read
	now         func() time.Time
	// KeepDir, when set, holds a copy of each file's last good version
	// (kuparashit-<file>), so a restart while a file is broken still has it.
	KeepDir string
}

// SetKeepDir sets where the process-wide Loader keeps last good copies.
func SetKeepDir(dir string) {
	defaultLoader.mu.Lock()
	defaultLoader.KeepDir = dir
	defaultLoader.mu.Unlock()
}

func (l *Loader) keepPath(f string) string {
	if l.KeepDir == "" {
		return ""
	}
	return filepath.Join(l.KeepDir, "kuparashit-"+filepath.Base(f))
}

// keep copies a good file to KeepDir (write then rename).
func (l *Loader) keep(f string) {
	kp := l.keepPath(f)
	if kp == "" {
		return
	}
	b, err := os.ReadFile(f)
	if err == nil {
		tmp := kp + ".tmp"
		if err = os.WriteFile(tmp, b, 0o644); err == nil {
			err = os.Rename(tmp, kp)
		}
	}
	if err != nil {
		slog.Warn("kuparashit: cannot keep a copy of the last good export", "file", f, "err", err)
	}
}

// parsed is a file's last parse with the file's identity, so a file that did
// not change (same inode, size and modification time) is not read again.
// The topology job loads the folder every 30 s; at site size a full read is
// hundreds of MB of JSON and over ten seconds of CPU.
type parsed struct {
	fi os.FileInfo
	e  *Export
}

var defaultLoader Loader

// LoadDir reads every *.json in dir with the process-wide Loader. The file
// name (without .json) is the vCenter name when the document does not say.
// A file that does not parse is skipped (its last good parse is used when
// there is one); only a folder that cannot be listed is an error.
func LoadDir(dir string) ([]*Export, error) { return defaultLoader.Load(dir) }

// Load reads every *.json in dir; see LoadDir.
func (l *Loader) Load(dir string) ([]*Export, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.good == nil {
		l.good, l.shrinkSince = map[string]*Export{}, map[string]time.Time{}
	}
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	present := map[string]bool{}
	var out []*Export
	for _, f := range files {
		present[f] = true
		vc := strings.TrimSuffix(filepath.Base(f), ".json")
		prev := l.good[f]
		e, err := l.read(f, vc)
		if err != nil {
			sources.Problem("kuparashit", vc, "bad_file", fmt.Sprintf("%s: %v", filepath.Base(f), err))
			if prev == nil {
				if kp := l.keepPath(f); kp != "" {
					if k, kerr := readExport(kp, vc); kerr == nil {
						k.File = f
						prev = k
						l.good[f] = k
					}
				}
			}
			if prev != nil {
				out = append(out, withProblem(prev, fmt.Sprintf("%s did not parse (%v); last good export kept", filepath.Base(f), err)))
			} else {
				out = append(out, &Export{VC: vc, File: f, Unread: true,
					Problems: []string{fmt.Sprintf("%s did not parse (%v) and there is no good copy: its hosts and VMs are unknown", filepath.Base(f), err)}})
			}
			continue
		}
		for _, p := range e.Problems {
			sources.Problem("kuparashit", e.VC, "duplicate_names", p)
		}
		if prev != nil && prev.Hash != e.Hash && (sources.Shrunk(len(prev.ESX), len(e.ESX)) || sources.Shrunk(len(prev.VMs), len(e.VMs))) {
			since, ok := l.shrinkSince[f]
			if !ok {
				since = now
				l.shrinkSince[f] = now
			}
			if now.Sub(since) < ShrinkHold {
				msg := fmt.Sprintf("%s shrank (hosts %d -> %d, VMs %d -> %d); last good export kept until it lasts %s",
					filepath.Base(f), len(prev.ESX), len(e.ESX), len(prev.VMs), len(e.VMs), ShrinkHold)
				sources.Problem("kuparashit", e.VC, "shrink_kept_last_good", msg)
				out = append(out, withProblem(prev, msg))
				continue
			}
			sources.Problem("kuparashit", e.VC, "shrink_accepted", fmt.Sprintf("%s: hosts %d, VMs %d", filepath.Base(f), len(e.ESX), len(e.VMs)))
		}
		delete(l.shrinkSince, f)
		if prev == nil || prev.Hash != e.Hash {
			l.keep(f)
		}
		l.good[f] = e
		out = append(out, e)
	}
	for f := range l.good { // a removed file is a removed vCenter
		if !present[f] {
			delete(l.good, f)
			delete(l.shrinkSince, f)
		}
	}
	for f := range l.parsed {
		if !present[f] {
			delete(l.parsed, f)
		}
	}
	return out, nil
}

// read parses f, or returns its last parse when the file is the same one.
func (l *Loader) read(f, vc string) (*Export, error) {
	fi, err := os.Stat(f)
	if err != nil {
		return nil, err
	}
	if p, ok := l.parsed[f]; ok && os.SameFile(p.fi, fi) && p.fi.Size() == fi.Size() && p.fi.ModTime().Equal(fi.ModTime()) {
		return p.e.clone(), nil
	}
	e, err := readExport(f, vc)
	if err != nil {
		delete(l.parsed, f)
		return nil, err
	}
	if l.parsed == nil {
		l.parsed = map[string]parsed{}
	}
	l.parsed[f] = parsed{fi: fi, e: e}
	return e.clone(), nil
}

// clone copies e's maps (not the items' lists), so a caller that changes the
// maps it got does not change the Loader's cached parse.
func (e *Export) clone() *Export {
	c := *e
	c.ESX, c.VMs, c.DS = maps.Clone(e.ESX), maps.Clone(e.VMs), maps.Clone(e.DS)
	c.Problems = slices.Clone(e.Problems)
	return &c
}

func readExport(f, vc string) (*Export, error) {
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, err
	}
	e, err := Parse(b, vc)
	if err != nil {
		return nil, err
	}
	e.File = f
	return e, nil
}

// withProblem returns a shallow copy of e with one more problem noted.
func withProblem(e *Export, p string) *Export {
	c := *e
	c.Problems = append(append([]string{}, e.Problems...), p)
	return &c
}

func isNone(s string) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	return s == "" || s == "not found"
}

// NormNAA lower-cases and adds the "naa." prefix: "60000970...", "NAA.6000..." -> "naa.6000...".
// Separators inside the hex id ("60:00:09:70...", "6000-0970...") and a "0x"
// prefix are dropped, as tools differ in how they print a WWN.
func NormNAA(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return s
	}
	pre, id := "naa.", s
	if i := strings.IndexByte(s, '.'); i >= 0 {
		pre, id = s[:i+1], s[i+1:]
	}
	id = strings.TrimPrefix(id, "0x")
	if bare := wwnSeps.Replace(id); bare != id && isHex(bare) {
		id = bare
	}
	return pre + id
}

var wwnSeps = strings.NewReplacer(":", "", "-", "", " ", "")

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// NormWWPN gives lower-case colon form: "500143802426BAF4" or "50-01-..." -> "50:01:43:80:24:26:ba:f4".
// It also reads the forms vSphere tools print: the ESXi adapter id
// "fc.<node wwn>:<port wwn>" (esxcli, PowerCLI's Get-VMHostHba Key) gives its
// port WWN, and a decimal number (pyVmomi and PowerCLI give PortWorldWideName
// as a 64-bit integer) is turned into hex.
func NormWWPN(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if rest, ok := strings.CutPrefix(s, "fc."); ok {
		if _, port, ok := strings.Cut(rest, ":"); ok && len(port) == 16 && isHex(port) {
			s = port
		}
	}
	s = strings.TrimPrefix(s, "0x")
	if len(s) >= 19 && len(s) <= 20 && isDigits(s) {
		// 19-20 decimal digits: a WWPN as an integer (every NAA 1, 2, 5
		// and 6 WWPN is at least 0x1000000000000000, 19 digits). A
		// 16-digit string stays hex.
		if n, err := strconv.ParseUint(s, 10, 64); err == nil {
			s = fmt.Sprintf("%016x", n)
		}
	}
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

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

func normAll(in []string, f func(string) string) []string {
	out := make([]string, 0, len(in))
	// One string may hold several ids ("a, b" from a joined list).
	var parts []string
	for _, s := range in {
		parts = append(parts, strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' })...)
	}
	for _, s := range parts {
		if isNone(s) {
			continue
		}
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
