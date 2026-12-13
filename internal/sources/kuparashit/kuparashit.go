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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/atomicfile"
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
	MP   []PathInfo `json:"-"`
	HBAs []HBAInfo  `json:"-"`
	// ITs are the host's FC paths by HBA and array port (fc_paths), which
	// PathInfo.IT indexes; nil when the export has none (only a direct
	// vCenter source writes them: itpaths.go).
	ITs     []ITNexus `json:"-"`
	MPForms []string  `json:"-"`
	mpRaw   map[string]PathInfo
	// Build and HBADriver are optional (not every export has them): the
	// ESXi version/build ("8.0.3-24022510" or "ESXi 8.0U3c") and the FC HBA
	// driver ("lpfc 14.4.0.12"). They feed the version history and the
	// Rollouts page. Field names are a guess: docs/rollouts.md.
	Build     string `json:"build,omitempty"`
	HBADriver string `json:"hba_driver,omitempty"`
	// Down is why the host is out of service ("maintenance", "disconnected", "notResponding"): its
	// HBAs are expected to be logged out, so the HBA and fabric checks skip it. Empty = in service.
	Down string `json:"down,omitempty"`
	// NVMe: the NVMe-oF controllers the host is connected to and their
	// namespaces (nvme.go); nil when the export has none.
	NVMe []NVMeCtrl `json:"-"`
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
	// VDisks: each virtual disk with its RVTools-style facts (vsphere.go);
	// nil when the export has none (a direct vCenter source writes them).
	VDisks []VDisk `json:"-"`
}

// Datastore is one datastore. Its naa may be one device, a list (a VMFS
// spanning several extents, head first) or no device at all (NFS, vSAN,
// vVols): see vmds.go.
type Datastore struct {
	NAA     string `json:"naa"`     // its (head) device; "" when none
	Cluster string `json:"cluster"` // DATASTORE cluster, not compute
	Size    num    `json:"size"`    // bytes; read from a number or "1.65TB" (ParseSize)
	URL     string `json:"url"`
	// SizeUnit is the unit a plain number was read in when it was too
	// small to be bytes ("GB" or "MB"); "" otherwise.
	SizeUnit string `json:"-"`
	// BadSize is the size as given when ParseSize could not read it (Size
	// is then 0). One bad size no longer fails the whole vCenter.
	BadSize string `json:"-"`
	// Extents is every device of a datastore on several, head first; nil
	// for one. See Devices.
	Extents []string `json:"-"`
	// NotSAN is what the export gave instead of a device (an NFS export,
	// a vSAN id), when it gave something; such a datastore has no LUN.
	NotSAN string `json:"-"`
	// BadDevice is what the export gave as the device when it is neither a
	// device id nor an NFS, vSAN or vVol id: the device is unknown.
	BadDevice string `json:"-"`
	// Space and VMFS facts as vSphere sees them (vsphere.go); nil / "" when
	// the export has none.
	DSFacts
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
	// LeftOut counts what this export holds that SANset could not read, per
	// section ("esx", "vms", "ds"; -1 = the whole section) and "ds devices"
	// (datastores whose device id is unreadable). A LUN a left-out item may
	// use looks unused, so the topology never calls one in such a vCenter
	// free to unmask (docs/kuparashit.md).
	LeftOut map[string]int `json:"-"`
}

// LeftOutText says what LeftOut counts: "1 host, every VM, 2 datastores".
// "" when nothing was left out.
func (e *Export) LeftOutText() string {
	var out []string
	for _, k := range []struct{ key, one, many, all string }{
		{"esx", "host", "hosts", "every host"},
		{"vms", "VM", "VMs", "every VM"},
		{"ds", "datastore", "datastores", "every datastore"},
		{"ds devices", "datastore device id", "datastore device ids", ""},
	} {
		switch n := e.LeftOut[k.key]; {
		case n < 0:
			out = append(out, k.all)
		case n == 1:
			out = append(out, "1 "+k.one)
		case n > 1:
			out = append(out, fmt.Sprintf("%d %s", n, k.many))
		}
	}
	return strings.Join(out, ", ")
}

// strList accepts a list of strings, a single string (several ids in one
// string are split later, normAll), null, or the sentinel "not found" (no
// RDM). It never fails: a list item that is an object ({"naa": ...}) gives
// its id (objStrKeys), a bool or nested list is left out, and a map
// {"vmhba1": "50:01:..."} gives its values. Before, one such item failed
// the whole vCenter's file.
type strList []string

func (s *strList) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*s = nil
		return nil
	}
	var raw []json.RawMessage
	switch b[0] {
	case '[':
		var fast []string // the usual form: a list of strings
		if json.Unmarshal(b, &fast) == nil {
			l := fast[:0]
			for _, v := range fast {
				if v != "" {
					l = append(l, v)
				}
			}
			*s = l
			return nil
		}
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
	case '{':
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
		if one := looseStr(b); one != "" && objHasID(m) { // {"naa": "..."}: one id
			*s = []string{one}
			return nil
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if hasIDPrefix(strings.ToLower(strings.TrimSpace(k))) {
				// {"naa.X": "physical"}: the key is the device, the value
				// its RDM mode. Before, the mode was read as the id and
				// the RDM was lost (its LUN looked unused).
				kb, _ := json.Marshal(k)
				raw = append(raw, kb)
				continue
			}
			raw = append(raw, m[k])
		}
	default:
		raw = []json.RawMessage{b}
	}
	l := make([]string, 0, len(raw))
	for _, r := range raw {
		if v := strItem(r); v != "" {
			l = append(l, v)
		}
	}
	*s = l
	return nil
}

func objHasID(m map[string]json.RawMessage) bool {
	for _, k := range objStrKeys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

// strItem reads one list item: a string, a number kept digit for digit (a
// WWPN written as a 64-bit integer does not fit a float), or an object's id
// (objStrKeys). Anything else is "".
func strItem(b json.RawMessage) string {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0 || string(b) == "null":
		return ""
	case b[0] == '"':
		var v string
		json.Unmarshal(b, &v)
		return v
	case b[0] == '-' || b[0] >= '0' && b[0] <= '9':
		var n json.Number
		if json.Unmarshal(b, &n) != nil {
			return ""
		}
		return n.String()
	case b[0] == '{':
		return looseStr(b)
	}
	return ""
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

// Parse decodes one export and normalises every identifier. One item SANset
// cannot read (a host whose pwwns is an object, a VM whose hostname is a
// list) is left out and counted in Problems: before, it failed the whole
// vCenter's file. Only a document that is not JSON fails.
func Parse(b []byte, fallbackVC string) (*Export, error) {
	b = CleanText(b) // a BOM or UTF-16 from a Windows tool
	nan := 0
	if bytes.Contains(b, []byte("NaN")) || bytes.Contains(b, []byte("Infinity")) {
		nr := NaNReader(bytes.NewReader(b))
		if fixed, err := io.ReadAll(nr); err == nil && nr.Fixed() > 0 {
			b, nan = fixed, nr.Fixed()
		}
	}
	e, bad, err := decodeExport(b)
	if err != nil {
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
	// Ids in luns or naas that are no SAN device: a local disk (mpx.*), a
	// placeholder ("N/A", "-"). Before, each became a LUN of its own: a
	// local boot disk was an "unused" LUN (a reclaim candidate), and every
	// VM with naas "N/A" shared one fake RDM "naa.n/a".
	notDev := map[string]int{}
	device := func(s string) string {
		n := naa(s)
		if _, ok := deviceID(n); !ok {
			notDev[n]++
			return ""
		}
		return n
	}
	for name, h := range e.ESX {
		h.PWWNs = normAll(splitWWPNs(h.PWWNs), NormWWPN)
		h.LUNs = normAll(append(h.LUNs, nvmeDevices(h.NVMe)...), device)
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
	hosts, dss := nameIndex(e.ESX, true), nameIndex(e.DS, false)
	for name, v := range e.VMs {
		// One string may hold several ids ("a, b"): each is an RDM.
		// Before, such a VM's RDMs were dropped and looked unused.
		v.NAAs = normAll(v.NAAs, device)
		if len(v.NAAs) == 0 {
			v.NAAs = nil
		}
		// The VM's host and datastores, spelled as the hosts and
		// datastores are keyed ("ESX01" for "esx01.corp", "ds1 " for "ds1").
		if h, ok := hosts.find(v.Hostname); ok {
			v.Hostname = h
		}
		if len(v.Datastores) > 0 {
			l := make([]string, 0, len(v.Datastores))
			for _, d := range v.Datastores {
				if x, ok := dss.find(dsName(d)); ok {
					d = x
				}
				l = append(l, d)
			}
			v.Datastores = dedupeKeep(l)
			v.Datastore = v.Datastores[0]
			if len(v.Datastores) == 1 {
				v.Datastores = nil
			}
		} else if d, ok := dss.find(dsName(v.Datastore)); ok {
			v.Datastore = d
		}
		e.VMs[name] = v
	}
	var badSize, badDev []string
	guessed := map[string][]string{}
	for name, d := range e.DS {
		if d.BadSize != "" {
			badSize = append(badSize, fmt.Sprintf("%s=%q", name, d.BadSize))
		}
		if d.SizeUnit != "" {
			guessed[d.SizeUnit] = append(guessed[d.SizeUnit], name)
		}
		d = d.normDevices()
		if d.BadDevice != "" {
			badDev = append(badDev, fmt.Sprintf("%s=%q", name, d.BadDevice))
		}
		e.DS[name] = d
	}
	e.LeftOut = map[string]int{}
	if len(badDev) > 0 {
		sort.Strings(badDev)
		e.LeftOut["ds devices"] = len(badDev)
		e.Problems = append(e.Problems, fmt.Sprintf("%d datastores whose device SANset cannot read (no naa., eui. or t10. id; not NFS, vSAN or vVols): their LUNs are unknown, so no LUN of this vCenter is called free to unmask: %s", len(badDev), preview(badDev)))
	}
	if len(badSize) > 0 {
		sort.Strings(badSize)
		e.Problems = append(e.Problems, fmt.Sprintf("%d datastore sizes not understood (size left empty): %s", len(badSize), preview(badSize)))
	}
	for _, u := range slices.Sorted(maps.Keys(guessed)) {
		l := guessed[u]
		sort.Strings(l)
		e.Problems = append(e.Problems, fmt.Sprintf("%d datastore sizes are plain numbers too small to be bytes: read as %s (check on site): %s", len(l), u, preview(l)))
	}
	if len(notDev) > 0 {
		ids, n := make([]string, 0, len(notDev)), 0
		for id, c := range notDev {
			ids = append(ids, id)
			n += c
		}
		sort.Strings(ids)
		e.Problems = append(e.Problems, fmt.Sprintf("%d device ids in luns or naas that are not SAN devices (local mpx.* disks, placeholders): left out: %s", n, preview(ids)))
	}
	for _, sec := range []string{"esx", "vms", "ds"} {
		if l := bad[sec]; len(l) > 0 {
			e.LeftOut[sec] = len(l)
			sort.Strings(l)
			e.Problems = append(e.Problems, fmt.Sprintf("%d %s items SANset cannot read: left out: %s", len(l), sec, preview(l)))
		}
	}
	for _, sec := range bad[wholeSection] {
		e.LeftOut[sec] = -1
	}
	if len(e.LeftOut) == 0 {
		e.LeftOut = nil
	}
	if l := bad[""]; len(l) > 0 {
		sort.Strings(l)
		e.Problems = append(e.Problems, l...)
	}
	if nan > 0 {
		e.Problems = append(e.Problems, fmt.Sprintf("%d bare NaN/Infinity values (not JSON): read as empty", nan))
	}
	for sec, names := range duplicateKeys(b) {
		e.Problems = append(e.Problems, fmt.Sprintf("%d duplicate %s names in one export (last one kept): %s", len(names), sec, preview(names)))
	}
	sort.Strings(e.Problems)
	return &e, nil
}

// decodeExport streams one export document item by item. bad: section ->
// "name (why)" of the items left out; bad[""] are whole sections left out.
func decodeExport(b []byte) (e Export, bad map[string][]string, err error) {
	e.ESX, e.VMs, e.DS = map[string]Host{}, map[string]VM{}, map[string]Datastore{}
	bad = map[string][]string{}
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil {
		return e, nil, err
	}
	if t != json.Delim('{') {
		return e, nil, fmt.Errorf("export is not a JSON object")
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return e, nil, err
		}
		key, _ := t.(string)
		key = strings.ToLower(key) // "VMs", "ESX": as encoding/json matched them
		switch key {
		case "vc":
			var raw json.RawMessage
			if err := d.Decode(&raw); err != nil {
				return e, nil, err
			}
			e.VC = looseStr(raw)
			continue
		case "esx", "vms", "ds":
		default:
			if err := skipValue(d); err != nil {
				return e, nil, err
			}
			continue
		}
		err = eachItem(d, func(name string, item json.RawMessage) error {
			switch key {
			case "esx":
				var h Host
				if err := json.Unmarshal(item, &h); err != nil {
					return err
				}
				e.ESX[name] = h
			case "vms":
				var v VM
				if err := json.Unmarshal(item, &v); err != nil {
					return err
				}
				e.VMs[name] = v
			case "ds":
				var x Datastore
				if err := json.Unmarshal(item, &x); err != nil {
					return err
				}
				e.DS[name] = x
			}
			return nil
		}, func(name string, err error) {
			bad[key] = append(bad[key], fmt.Sprintf("%s (%s)", name, shortErr(err)))
		})
		var what notMap
		if errors.As(err, &what) {
			bad[""] = append(bad[""], fmt.Sprintf("%s is %s, not a map of items: left out", key, string(what)))
			bad[wholeSection] = append(bad[wholeSection], key)
		} else if err != nil {
			return e, nil, err
		}
	}
	if _, err := d.Token(); err != nil {
		return e, nil, err
	}
	if d.More() {
		// A second document or junk after the first (a retry appended to
		// the file, a shell prompt). Only the first is read: say so.
		bad[""] = append(bad[""], "text after the end of the JSON document: ignored (only the first document is read)")
	}
	return e, bad, nil
}

// wholeSection is decodeExport's bad key listing the sections left out whole.
const wholeSection = "\x00whole"

// notMap: a section that is not a map of items (what it is instead).
type notMap string

func (n notMap) Error() string { return string(n) }

// eachItem reads one section from d, item by item ({name: {...}}), and
// calls ok for each. An item that is not an object, or that ok refuses,
// goes to fail. An empty list ([] is how PHP and some tools write an empty
// map) and null are no items; anything else is a notMap error. Other
// errors are the document's (cut, not JSON).
func eachItem(d *json.Decoder, ok func(string, json.RawMessage) error, fail func(string, error)) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	switch t {
	case nil:
		return nil
	case json.Delim('['):
		n := 0
		for d.More() {
			if err := skipValue(d); err != nil {
				return err
			}
			n++
		}
		if _, err := d.Token(); err != nil {
			return err
		}
		if n > 0 {
			return notMap(fmt.Sprintf("a list of %d", n))
		}
		return nil
	case json.Delim('{'):
	default:
		return notMap(fmt.Sprintf("%.20v", t))
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return err
		}
		name, _ := t.(string)
		var item json.RawMessage
		if err := d.Decode(&item); err != nil {
			return err
		}
		if len(item) == 0 || item[0] != '{' {
			fail(name, fmt.Errorf("not an object: %.20s", item))
			continue
		}
		if err := ok(name, item); err != nil {
			fail(name, err)
		}
	}
	_, err = d.Token()
	return err
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return s
}

// looseStr reads a field that should be a string: a string, a number or
// bool as written, the first non-empty item of a list, or an object's
// name/value/id. null and anything else are "".
func looseStr(b json.RawMessage) string {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return ""
	}
	switch b[0] {
	case '"':
		var s string
		if json.Unmarshal(b, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	case '[':
		var l []json.RawMessage
		if json.Unmarshal(b, &l) == nil {
			for _, x := range l {
				if s := looseStr(x); s != "" {
					return s
				}
			}
		}
		return ""
	case '{':
		var f map[string]json.RawMessage
		if json.Unmarshal(b, &f) == nil {
			for _, k := range objStrKeys {
				if v, ok := f[k]; ok {
					if bytes.HasPrefix(bytes.TrimSpace(v), []byte("{")) {
						continue
					}
					if s := looseStr(v); s != "" {
						return s
					}
				}
			}
		}
		return ""
	}
	return string(b) // a number, true/false
}

// looseJoin is looseStr, but a list gives all its items joined by ", "
// (a host on both fabric interconnects: "fi": ["fi01-a", "fi01-b"]).
func looseJoin(b json.RawMessage) string {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '[' {
		return looseStr(b)
	}
	var l []json.RawMessage
	if json.Unmarshal(b, &l) != nil {
		return ""
	}
	var out []string
	for _, x := range l {
		if s := looseStr(x); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return strings.Join(out, ", ")
}

// objStrKeys name the string an object stands for, when an id or name
// comes as {"naa": ...} or {"name": ...} instead of a plain string.
var objStrKeys = []string{"name", "naa", "wwpn", "wwn", "pwwn", "portwwn", "port_wwn", "canonical_name", "canonicalName", "device", "id", "value"}

// names indexes the keys of an export section by spelling, so a VM's
// "ESX01" or "ds1 " finds the host "esx01.corp" or datastore "ds1".
type names struct {
	exact map[string]bool
	fold  map[string]string // lower, trimmed -> key ("" when two keys share it)
	short map[string]string // first DNS label, lower -> key ("" when ambiguous)
}

// nameIndex indexes m's keys; short also by first DNS label (hosts, not
// datastores: "ds.prod.01" is no host name).
func nameIndex[T any](m map[string]T, short bool) names {
	n := names{exact: make(map[string]bool, len(m)), fold: map[string]string{}, short: map[string]string{}}
	for k := range m {
		n.exact[k] = true
		f := strings.ToLower(strings.TrimSpace(k))
		if _, dup := n.fold[f]; dup {
			n.fold[f] = ""
		} else {
			n.fold[f] = k
		}
		if !short || net.ParseIP(f) != nil {
			continue
		}
		s, _, _ := strings.Cut(f, ".")
		if _, dup := n.short[s]; dup {
			n.short[s] = ""
		} else {
			n.short[s] = k
		}
	}
	return n
}

// find returns the key s stands for: itself, the same name in another case
// or with spaces around it, or the one key with the same first DNS label
// ("esx01" and "esx01.corp.local"; not an IP address).
func (n names) find(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	if n.exact[s] {
		return s, true
	}
	f := strings.ToLower(strings.TrimSpace(s))
	if k := n.fold[f]; k != "" {
		return k, true
	}
	if net.ParseIP(f) != nil {
		return "", false
	}
	if sh, _, _ := strings.Cut(f, "."); sh != "" {
		if k := n.short[sh]; k != "" {
			return k, true
		}
	}
	return "", false
}

// DSName is the datastore name in s, also when s is a vSphere path
// "[ds1] vm/vm.vmx" (the probe checks names as the topology reads them).
func DSName(s string) string { return dsName(s) }

// dsName is a datastore name given as a vSphere path "[ds1] vm/vm.vmx".
func dsName(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "[") {
		if i := strings.IndexByte(t, ']'); i > 1 {
			return t[1:i]
		}
	}
	return s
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
	// said: file -> problems reported by the last Load, so a problem that
	// lasts is logged and counted once, not on every Load (every 30 s).
	said, saying map[string]map[string]bool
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
		err = atomicfile.WriteFile(kp, b, 0o644)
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
	// Exports of direct vCenter sources (itpaths.go), read with kuparashit's.
	direct, _ := filepath.Glob(filepath.Join(dir, DirectDir, "*.json"))
	sort.Strings(direct)
	files = append(files, direct...)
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
	l.saying = map[string]map[string]bool{}
	defer func() { l.said, l.saying = l.saying, nil }()
	var out []*Export
	for _, f := range files {
		present[f] = true
		vc := strings.TrimSuffix(filepath.Base(f), ".json")
		prev := l.good[f]
		e, err := l.read(f, vc)
		if err != nil {
			l.problem(f, vc, "bad_file", fmt.Sprintf("%s: %v", filepath.Base(f), err))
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
			kind := "bad_items"
			if strings.Contains(p, "duplicate") {
				kind = "duplicate_names"
			}
			l.problem(f, e.VC, kind, p)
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
				l.problem(f, e.VC, "shrink_kept_last_good", msg)
				out = append(out, withProblem(prev, msg))
				continue
			}
			l.problem(f, e.VC, "shrink_accepted", fmt.Sprintf("%s: hosts %d, VMs %d", filepath.Base(f), len(e.ESX), len(e.VMs)))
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
	return MergeDirect(out), nil
}

// problem reports a problem of file f once while it lasts: a problem the
// last Load reported for f too is not logged or counted again.
func (l *Loader) problem(f, vc, kind, detail string) {
	k := kind + "\x00" + detail
	if l.saying[f] == nil {
		l.saying[f] = map[string]bool{}
	}
	l.saying[f][k] = true
	if !l.said[f][k] {
		problemFn("kuparashit", vc, kind, detail)
	}
}

// problemFn is sources.Problem (a test hook).
var problemFn = sources.Problem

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

// isNone says whether s is a placeholder for "nothing": "", "not found",
// "N/A", "none", "-", "null" (as text), in any case.
func isNone(s string) bool {
	switch strings.Trim(strings.ToLower(s), " \t\r\n.") {
	case "", "not found", "notfound", "n/a", "na", "none", "null", "nil", "-", "--", "unknown", "no rdm", "[]":
		return true
	}
	return false
}

// NormNAA lower-cases and adds the "naa." prefix: "60000970...", "NAA.6000..." -> "naa.6000...".
// Separators inside the hex id ("60:00:09:70...", "6000-0970...") and a "0x"
// prefix are dropped, as tools differ in how they print a WWN.
func NormNAA(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return s
	}
	s = cutPartition(cutNote(embeddedID(s)))
	if n, ok := vmlNAA(s); ok {
		return n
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

// cutNote drops what a tool prints after a naa., eui. or vml. id: an RDM
// mode ("naa.X (physical)", "naa.X:virtual", "naa.X physical") or a LUN
// number ("naa.X (LUN 300)"). Before, the whole text failed as a device id
// and the RDM or host LUN was left out.
func cutNote(s string) string {
	if i := strings.IndexAny(s, " ("); i >= 16 && isHex(strings.NewReplacer(":", "", "-", "").Replace(s[:i])) {
		s = s[:i] // a bare id with a note: "6000...42 (LUN 300)"
	}
	if !(strings.HasPrefix(s, "naa.") || strings.HasPrefix(s, "eui.") || strings.HasPrefix(s, "vml.") || strings.HasPrefix(s, "uuid.")) {
		return s
	}
	if i := strings.IndexAny(s, " (["); i > 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, ':'); i > 0 && i+1 < len(s) {
		w := s[i+1:]
		if len(w) >= 3 && !isHex(w) && !isDigits(w) && strings.Trim(w, "abcdefghijklmnopqrstuvwxyz_-") == "" {
			s = s[:i]
		}
	}
	return s
}

// vmlNAA reads the NAA inside an ESXi vml id, the form an RDM's
// backing.deviceName and /vmfs/devices/disks give: "vml.02" + 8 hex (LUN
// number) + the NAA id (32 hex for NAA 6, 16 for NAA 5 and 2) + the model.
// "vml.0200010000600601601234...565241494420" -> "naa.600601601234...".
func vmlNAA(s string) (string, bool) {
	id, ok := strings.CutPrefix(s, "vml.")
	if !ok || len(id) < 10+16 || !strings.HasPrefix(id, "02") || !isHex(id) {
		return "", false
	}
	id = id[10:]
	switch id[0] {
	case '6':
		if len(id) >= 32 {
			return "naa." + id[:32], true
		}
	case '5', '2':
		return "naa." + id[:16], true
	}
	return "", false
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
	s = wwpnLabel.ReplaceAllString(s, "")
	if rest, ok := strings.CutPrefix(s, "fc."); ok {
		if _, port, ok := strings.Cut(rest, ":"); ok && len(port) == 16 && isHex(port) {
			s = port
		}
	}
	// "<wwnn>:<wwpn>" without "fc." (two 16-hex halves): the port WWN.
	if node, port, ok := strings.Cut(s, ":"); ok && len(node) == 16 && len(port) == 16 && isHex(node) && isHex(port) {
		s = port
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

// wwpnLabel is a label before a WWPN ("WWPN: 50:01:...", "pwwn=...").
var wwpnLabel = regexp.MustCompile(`^(?:port\s*wwn|pwwn|wwpn|wwn)\s*[:=]\s*`)

// splitWWPNs splits one pwwns string holding several WWPNs separated by
// spaces, new lines or "|" ("50:01:... 50:01:..."). A WWPN written with
// spaces between its bytes ("50 01 43 ...") stays one.
func splitWWPNs(in []string) []string {
	var out []string
	for _, s := range in {
		f := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '\n' || r == '\r' || r == '\t' || r == '|' })
		several := len(f) > 1
		for _, x := range f {
			if len(wwnSeps.Replace(strings.TrimPrefix(strings.ToLower(x), "0x"))) < 16 {
				several = false
			}
		}
		if several {
			out = append(out, f...)
		} else {
			out = append(out, s)
		}
	}
	return out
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
		parts = append(parts, splitIDs(s)...)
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

// splitIDs splits one string that may hold several ids: "a, b", "a;b",
// "a | b", one per line, or PowerShell's space-joined "a b" (split on
// spaces only when every part starts like a device id, so "60 00 09 ..."
// stays one WWN).
func splitIDs(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '|' || r == '\n' || r == '\r' }) {
		if t := strings.TrimSpace(p); len(out) > 0 && len(t) <= 5 && isDigits(t) && hasIDPrefix(strings.ToLower(out[len(out)-1])) {
			continue // "naa.X, 300": a LUN number after the id, not a device
		}
		f := strings.Fields(p)
		if len(f) > 1 && !slices.ContainsFunc(f, func(x string) bool { return !hasIDPrefix(strings.ToLower(x)) && !bareHexID(x) && !isNone(x) }) {
			out = append(out, f...)
			continue
		}
		out = append(out, p)
	}
	return out
}

// bareHexID: a device id printed without its "eui." / "naa." prefix (32 hex digits, as the
// export of an odd host lists PowerFlex volumes). Long enough that the two-digit groups of a
// spaced WWN ("60 00 09 ...") never count. Before, one such id kept the whole space-joined
// list of a host as ONE entry, and the host saw none of its PowerMax LUNs ("host does not see").
func bareHexID(s string) bool {
	return len(s) >= 16 && isHex(strings.ToLower(s))
}

// idPrefixes start the device ids ESXi prints.
var idPrefixes = []string{"naa.", "eui.", "t10.", "vml.", "mpx.", "uuid."}

func hasIDPrefix(s string) bool {
	for _, p := range idPrefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// embeddedID finds a device id inside other text: a device path
// ("/vmfs/devices/disks/naa.X"), a display name ("EMC Fibre Channel Disk
// (naa.X)"). s is lower case. It returns s when it holds none.
func embeddedID(s string) string {
	if hasIDPrefix(s) {
		return s
	}
	best := -1
	for _, p := range idPrefixes[:4] {
		for i := 0; ; {
			j := strings.Index(s[i:], p)
			if j < 0 {
				break
			}
			j += i
			if c := s[max(j-1, 0)]; j > 0 && !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
				if best < 0 || j < best {
					best = j
				}
				break
			}
			i = j + 1
		}
	}
	if best < 0 {
		return s
	}
	id := s[best:]
	if k := strings.IndexAny(id, " )]}\t\"'"); k >= 0 {
		id = id[:k]
	}
	return id
}

// cutPartition drops a VMFS partition number ("naa.X:1", "vml.X:3") from a
// device id: before, the colon was taken as a WWN separator and "naa.X:1"
// became a 33-digit device that no array has.
func cutPartition(s string) string {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 || len(s)-i-1 < 1 || len(s)-i-1 > 3 || !isDigits(s[i+1:]) {
		return s
	}
	head := s[:i]
	id := head
	if pre, rest, ok := strings.Cut(head, "."); ok {
		if !hasIDPrefix(pre + ".") {
			return s
		}
		id = rest
	} else if len(id) != 16 && len(id) != 32 {
		return s
	}
	if !isHex(id) {
		return s
	}
	return head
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
