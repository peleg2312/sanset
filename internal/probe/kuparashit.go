package probe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

var knownESXKeys = set("pwwns", "luns", "cluster", "fi", "url", "vc",
	// multipath and HBA forms (internal/sources/kuparashit/multipath.go); reported under "multipath"
	"multipath", "lun_paths", "luns_detail", "devices", "storage_devices", "mpio", "path_info", "paths",
	"hbas", "hba", "adapters", "hba_info", "hba_model", "hba_driver", "hba_firmware", "hba_driver_version", "hba_firmware_version")

var pathStateRe = regexp.MustCompile(`(?i)path|multipath|state|active|policy|adapter|hba|target`)

// ProbeKuparashit reads every *.json export in dir (one per vCenter) and
// reports, per file: counts, whether hosts carry HBA WWNs and any per-path
// state (CLAUDE.md open question), parse errors and the field check. With a
// capture, a sanitized sample of each file is saved too.
func ProbeKuparashit(dir string, c *Capture) []*Report {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("no *.json exports in %s", dir)
	}
	if err != nil {
		return []*Report{{Source: "kuparashit", Instance: dir, Err: err.Error()}}
	}
	sort.Strings(files)
	var out []*Report
	for _, f := range files {
		out = append(out, probeExport(f, c))
	}
	return out
}

func probeExport(file string, c *Capture) *Report {
	name := strings.TrimSuffix(filepath.Base(file), ".json")
	r := &Report{Source: "kuparashit", Instance: name, Started: time.Now(), Deadline: time.Minute}
	defer func() { r.Duration = time.Since(r.Started) }()
	b, err := os.ReadFile(file)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	r.Bytes = int64(len(b))
	check := NewChecker(KuparashitFields())
	c.For("kuparashit", name, check).AddFile(name, b)
	r.Fields = check.Results()

	// Raw keys first: what the parser would drop silently.
	tree, _, complete := ParseBody(b)
	if !complete {
		r.Note("json", "not valid JSON to the end")
	}
	root, _ := tree.(map[string]any)
	var top []string
	for k := range root {
		if k != "vc" && k != "esx" && k != "vms" && k != "ds" {
			top = append(top, k)
		}
	}
	if len(top) > 0 {
		sort.Strings(top)
		r.Note("top-level keys not read", strings.Join(top, " "))
	}
	extra := map[string]int{}
	if esx, ok := root["esx"].(map[string]any); ok {
		for _, h := range esx {
			hm, _ := h.(map[string]any)
			for k := range hm {
				if !knownESXKeys[k] {
					extra[k]++
				}
			}
		}
	}
	var pathKeys []string
	if len(extra) > 0 {
		var parts []string
		for _, k := range sortedKeys(extra) {
			parts = append(parts, fmt.Sprintf("%s (%d)", k, extra[k]))
			if pathStateRe.MatchString(k) {
				pathKeys = append(pathKeys, k)
			}
		}
		r.Note("esx keys not read", strings.Join(parts, ", "))
	}
	if len(pathKeys) > 0 {
		r.Note("per-path state", "candidate keys: "+strings.Join(pathKeys, " ")+" (look at the capture)")
	} else {
		r.Note("per-path state", "none: no host key names a path, state or HBA")
	}

	if dup, err := DuplicateKeys(b, "vms"); err == nil {
		if len(dup) == 0 {
			r.Check(OK, "duplicate VM names", "none")
		} else {
			lost := 0
			var ex []string
			for _, k := range sortedKeys(dup) {
				lost += dup[k] - 1
				if len(ex) < 5 {
					ex = append(ex, fmt.Sprintf("%s x%d", k, dup[k]))
				}
			}
			r.Check(Warn, "duplicate VM names", fmt.Sprintf("%d names repeat, %d VMs hidden (the export keys VMs by name, the last one wins): %s",
				len(dup), lost, strings.Join(ex, ", ")))
		}
	}

	e, err := kuparashit.Parse(b, name)
	if err != nil {
		r.Err = "parse: " + err.Error()
		return r
	}
	var hostsWWN, wwns, hostsLUN, vmsHost, vmsDS, vmsRDM, dsNAA, dsEUI, dsSize, dsSpan, dsNotSAN int
	for _, h := range e.ESX {
		if len(h.PWWNs) > 0 {
			hostsWWN++
			wwns += len(h.PWWNs)
		}
		if len(h.LUNs) > 0 {
			hostsLUN++
		}
	}
	for _, v := range e.VMs {
		if v.Hostname != "" {
			vmsHost++
		}
		if v.Datastore != "" {
			vmsDS++
		}
		if len(v.NAAs) > 0 {
			vmsRDM++
		}
	}
	for _, d := range e.DS {
		if d.NAA != "" {
			dsNAA++
		}
		if strings.HasPrefix(d.NAA, "eui.") {
			dsEUI++
		}
		if len(d.Extents) > 1 {
			dsSpan++
		}
		if d.NotSAN != "" {
			dsNotSAN++
		}
		if d.Size > 0 {
			dsSize++
		}
	}
	r.Objects = len(e.ESX) + len(e.VMs) + len(e.DS)
	for _, p := range e.Problems {
		if !strings.Contains(p, "duplicate") { // reported above
			r.Check(Warn, "export data", p)
		}
	}
	r.Note("hosts", fmt.Sprintf("%d, %d with HBA WWNs (%d WWNs), %d with LUNs", len(e.ESX), hostsWWN, wwns, hostsLUN))
	r.Note("vms", fmt.Sprintf("%d, %d with a host, %d with a datastore, %d with RDMs", len(e.VMs), vmsHost, vmsDS, vmsRDM))
	r.Note("datastores", fmt.Sprintf("%d, %d with a device (%d eui., PowerFlex: one should be eui.<system id><volume id>), %d with a size, %d on several devices (extents), %d not on a SAN device (no naa: NFS; vSAN)", len(e.DS), dsNAA, dsEUI, dsSize, dsSpan, dsNotSAN))
	r.Note("vm datastore keys", kuparashit.FormsText(kuparashit.DatastoreForms(e.VMs))+" (VMs per key form; \"more than one\" = VMs listing several datastores)")
	r.Note("multipath", kuparashit.MPSummary(e)+" (docs/multipath.md)")
	if len(e.ESX) > 0 && hostsWWN == 0 {
		r.Note("HBA WWNs", "none: path mapping needs another source (UCS or MDS FLOGI)")
	} else {
		r.Note("HBA WWNs", strconv.Itoa(hostsWWN)+" of "+strconv.Itoa(len(e.ESX))+" hosts")
	}
	return r
}

// DuplicateKeys returns the keys that appear more than once (with their
// count) in the top-level object field of a JSON document. A Go map keeps
// only the last one, so duplicates are lost silently in a normal decode.
func DuplicateKeys(b []byte, field string) (map[string]int, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not an object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if k, _ := t.(string); k != field {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		if t, err := dec.Token(); err != nil || t != json.Delim('{') {
			return nil, fmt.Errorf("%s is not an object", field)
		}
		seen := map[string]int{}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, _ := t.(string)
			seen[k]++
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
		dup := map[string]int{}
		for k, n := range seen {
			if n > 1 {
				dup[k] = n
			}
		}
		return dup, nil
	}
	return nil, fmt.Errorf("no %s", field)
}
