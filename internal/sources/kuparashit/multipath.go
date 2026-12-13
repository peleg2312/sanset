package kuparashit

// ESXi multipathing per host and device, and HBA details (docs/multipath.md).
// Not confirmed on site: the esx download may carry, per host, a record per
// device with its path selection policy (PSP), round robin IOPS limit, SATP,
// queue depth and path counts or states, and per HBA its model, driver and
// firmware. The parser accepts the key forms below and the probe reports which
// it saw. Absent fields stay unknown (-1 or ""): the checks then say "no data".
//
// Per-device records, under any of these host keys, as a list of objects
// (each naming its device) or a map device -> object:
//
//	multipath, lun_paths, luns_detail, devices, storage_devices, mpio, path_info, paths
//
// or the luns list itself as objects ("luns": [{"naa": ..., "psp": ...}]).
// HBAs: hbas, hba, adapters, hba_info (list or map wwpn -> object), or host
// fields hba_model, hba_driver, hba_firmware (one value for every HBA).

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// PathInfo is one device's multipathing on one host. Numbers not given are -1.
type PathInfo struct {
	ok                 bool
	psp, satp          uint16 // interned names; 0 = not given
	RRIOPS, QueueDepth int32
	Paths, Active      int16
	Standby, Dead      int16
	// it: the device's paths as indexes into the host's FC paths (Host.ITs)
	// with a state letter each ("0A1A2S3D"), interned; 0 = not given. Only
	// a direct vCenter source writes it (docs/vcenter.md).
	it uint32
}

// NewPathInfo makes a record; -1 (or "") for what the export does not give.
func NewPathInfo(psp, satp string, rrIOPS, queueDepth, paths, active, standby, dead int) PathInfo {
	return PathInfo{ok: true, psp: intern(NormPSP(psp)), satp: intern(strings.ToUpper(strings.TrimSpace(satp))),
		RRIOPS: int32(rrIOPS), QueueDepth: int32(queueDepth), Paths: int16(paths), Active: int16(active), Standby: int16(standby), Dead: int16(dead)}
}

// Known says whether the export had a record for the device.
func (p PathInfo) Known() bool { return p.ok }

// PSP is the path selection policy (VMW_PSP_RR, VMW_PSP_MRU, VMW_PSP_FIXED), "" when not given.
func (p PathInfo) PSP() string { return internName(p.psp) }

// SATP is the storage array type plugin, "" when not given.
func (p PathInfo) SATP() string { return internName(p.satp) }

// TotalPaths is Paths, or the sum of the states when only those are given; -1 when unknown.
func (p PathInfo) TotalPaths() int {
	if p.Paths >= 0 {
		return int(p.Paths)
	}
	if p.Active < 0 && p.Standby < 0 && p.Dead < 0 {
		return -1
	}
	return int(max(p.Active, 0) + max(p.Standby, 0) + max(p.Dead, 0))
}

// HBAInfo is one host HBA's details.
type HBAInfo struct {
	WWPN, Model, Driver, Firmware string
}

var (
	internMu  sync.Mutex
	internIdx = map[string]uint16{"": 0}
	internTab = []string{""}
)

// intern keeps the few policy and SATP names once (1.3M records at site scale).
func intern(s string) uint16 {
	internMu.Lock()
	defer internMu.Unlock()
	if i, ok := internIdx[s]; ok {
		return i
	}
	if len(internTab) >= 1<<16-1 {
		return 0
	}
	i := uint16(len(internTab))
	internTab = append(internTab, s)
	internIdx[s] = i
	return i
}

func internName(i uint16) string {
	internMu.Lock()
	defer internMu.Unlock()
	if int(i) < len(internTab) {
		return internTab[i]
	}
	return ""
}

// NormPSP writes a policy the way esxcli does: RR, "Round Robin" -> VMW_PSP_RR.
func NormPSP(s string) string {
	u := strings.ToUpper(strings.TrimSpace(s))
	switch strings.NewReplacer(" ", "", "_", "", "-", "", "(VMWARE)", "").Replace(u) {
	case "":
		return ""
	case "RR", "ROUNDROBIN", "VMWPSPRR":
		return "VMW_PSP_RR"
	case "MRU", "MOSTRECENTLYUSED", "VMWPSPMRU":
		return "VMW_PSP_MRU"
	case "FIXED", "VMWPSPFIXED":
		return "VMW_PSP_FIXED"
	}
	return u
}

// MP key forms, as the probe reports them.
var (
	mpContainerKeys  = []string{"multipath", "lun_paths", "luns_detail", "devices", "storage_devices", "mpio", "path_info", "paths"}
	hbaContainerKeys = []string{"hbas", "hba", "adapters", "hba_info"}
	// Per-record field aliases, matched after lower-casing and dropping
	// everything but letters and digits ("Path_Policy" -> "pathpolicy").
	mpNAAKeys     = []string{"naa", "lun", "device", "canonicalname", "deviceid", "uid", "id", "name"}
	mpPSPKeys     = []string{"psp", "pathpolicy", "pathselectionpolicy", "pathselection", "multipathpolicy", "policy"}
	mpSATPKeys    = []string{"satp", "storagearraytype", "storagearraytypeplugin"}
	mpIOPSKeys    = []string{"rriops", "iops", "iopslimit", "rriopslimit", "iopsperpath", "roundrobiniops"}
	mpQDKeys      = []string{"queuedepth", "dqlen", "devicemaxqueuedepth", "maxqueuedepth", "qdepth", "devicequeuedepth"}
	mpPathsKeys   = []string{"pathcount", "numpaths", "pathstotal", "totalpaths", "paths"}
	mpActiveKeys  = []string{"active", "activepaths", "pathsactive"}
	mpStandbyKeys = []string{"standby", "standbypaths", "pathsstandby"}
	mpDeadKeys    = []string{"dead", "deadpaths", "pathsdead"}
	mpStateKeys   = []string{"pathstates", "states", "paths"}
	hbaWWPNKeys   = []string{"wwpn", "pwwn", "wwn", "portwwn", "name"}
	hbaModelKeys  = []string{"model", "hbamodel", "adaptermodel"}
	hbaDrvKeys    = []string{"driver", "driverversion", "hbadriver"}
	hbaFWKeys     = []string{"firmware", "firmwareversion", "fw", "fwversion", "hbafirmware"}
)

func normKey(k string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return -1
	}, k)
}

// fields lower-cases an object's keys (normKey). nil when b is not an object.
func fields(b json.RawMessage) map[string]json.RawMessage {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		out[normKey(k)] = v
	}
	return out
}

func strOf(b json.RawMessage) string {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return strings.TrimSpace(s)
	}
	if b[0] != '{' && b[0] != '[' {
		return string(b) // a number
	}
	return ""
}

func firstStr(f map[string]json.RawMessage, keys []string) string {
	for _, k := range keys {
		if s := strOf(f[k]); s != "" {
			return s
		}
	}
	return ""
}

// firstInt is the first key holding a number (or a numeric string); -1 when none.
func firstInt(f map[string]json.RawMessage, keys []string) int {
	for _, k := range keys {
		s := strOf(f[k])
		if s == "" {
			continue
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil && n >= 0 {
			return int(n)
		}
	}
	return -1
}

// pathStates counts a list of path states (["active", "dead"] or
// [{"state": "active"}, ...]): active, standby, dead; ok false when no list.
func pathStates(f map[string]json.RawMessage) (active, standby, dead int, ok bool) {
	for _, k := range mpStateKeys {
		var list []json.RawMessage
		if json.Unmarshal(f[k], &list) != nil || len(list) == 0 {
			continue
		}
		for _, x := range list {
			s := strOf(x)
			if s == "" {
				if g := fields(x); g != nil {
					s = firstStr(g, []string{"state", "pathstate", "status"})
				}
			}
			switch st := strings.ToLower(s); {
			case strings.HasPrefix(st, "active"), st == "on":
				active++
			case strings.HasPrefix(st, "standby"):
				standby++
			case st == "dead", st == "off", st == "disabled", st == "unavailable", strings.HasPrefix(st, "dead"), st == "permanently lost":
				dead++
			}
		}
		return active, standby, dead, true
	}
	return 0, 0, 0, false
}

// mpRecord reads one device record; naa may come from outside (a map key).
func mpRecord(f map[string]json.RawMessage, naa string) (string, PathInfo, bool) {
	if naa == "" {
		naa = firstStr(f, mpNAAKeys)
	}
	if naa == "" {
		return "", PathInfo{}, false
	}
	psp, satp := firstStr(f, mpPSPKeys), firstStr(f, mpSATPKeys)
	iops, qd := firstInt(f, mpIOPSKeys), firstInt(f, mpQDKeys)
	paths := firstInt(f, mpPathsKeys)
	act, sb, dead := firstInt(f, mpActiveKeys), firstInt(f, mpStandbyKeys), firstInt(f, mpDeadKeys)
	if a, s, d, ok := pathStates(f); ok {
		act, sb, dead = a, s, d
		if paths < 0 {
			paths = a + s + d
		}
	}
	if psp == "" && satp == "" && iops < 0 && qd < 0 && paths < 0 && act < 0 && sb < 0 && dead < 0 {
		return naa, PathInfo{}, false // a plain device entry: nothing about paths
	}
	return naa, NewPathInfo(psp, satp, iops, qd, paths, act, sb, dead).WithIT(strOf(f["it"])), true
}

// scalarLUNs reads the entries of a luns map whose value is no object:
// {"naa.X": 300} (device -> LUN number) or {"300": "naa.X"} (LUN number ->
// device). Before, such a host listed no LUN at all.
func scalarLUNs(b json.RawMessage) []string {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		v := bytes.TrimSpace(m[k])
		if len(v) == 0 || v[0] == '{' || v[0] == '[' {
			continue
		}
		if hasIDPrefix(strings.ToLower(strings.TrimSpace(k))) {
			out = append(out, k)
		} else if x := strOf(v); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// records reads a list of objects or a map key -> object.
func records(b json.RawMessage, each func(key string, f map[string]json.RawMessage)) bool {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return false
	}
	switch b[0] {
	case '[':
		var list []json.RawMessage
		if json.Unmarshal(b, &list) != nil {
			return false
		}
		n := 0
		for _, x := range list {
			if f := fields(x); f != nil {
				each("", f)
				n++
			}
		}
		return n > 0
	case '{':
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			return false
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		n := 0
		for _, k := range keys {
			if f := fields(m[k]); f != nil {
				each(k, f)
				n++
			}
		}
		return n > 0
	}
	return false
}

// UnmarshalJSON reads a host record: the export fields, and the optional
// multipath and HBA forms above.
func (h *Host) UnmarshalJSON(b []byte) error {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	// Keys in any case, like encoding/json's struct fields ("PWWNs", "Cluster").
	raw := make(map[string]json.RawMessage, len(in))
	for k, x := range in {
		if l := strings.ToLower(k); l == k || raw[l] == nil {
			raw[l] = x
		}
	}
	*h = Host{}
	str := func(k string) string { return looseStr(raw[k]) }
	h.Cluster, h.FI, h.URL, h.VC = str("cluster"), looseJoin(raw["fi"]), str("url"), str("vc")
	if v, ok := raw["pwwns"]; ok {
		if err := json.Unmarshal(v, &h.PWWNs); err != nil {
			return err
		}
	}
	mp := map[string]PathInfo{}
	if v, ok := raw["luns"]; ok {
		v = bytes.TrimSpace(v)
		if len(v) > 0 && (v[0] == '{' || (v[0] == '[' && bytes.HasPrefix(bytes.TrimSpace(v[1:]), []byte("{")))) {
			// The luns list as objects, or a map device -> object.
			if records(v, func(key string, f map[string]json.RawMessage) {
				naa, p, ok := mpRecord(f, key)
				if naa != "" {
					h.LUNs = append(h.LUNs, naa)
				}
				if ok {
					mp[naa] = p
				}
			}) {
				h.MPForms = append(h.MPForms, "luns[{}]")
			}
			if v[0] == '{' {
				h.LUNs = append(h.LUNs, scalarLUNs(v)...)
			}
		} else if err := json.Unmarshal(v, &h.LUNs); err != nil {
			return err
		}
	}
	for _, k := range mpContainerKeys {
		v, ok := raw[k]
		if !ok {
			continue
		}
		n := 0
		// One row per path ({"device": naa, "state": "active", ...}) adds
		// up per device; a row per device is read as it is.
		perPath := map[string]*[3]int{}
		var pathOrder []string
		records(v, func(key string, f map[string]json.RawMessage) {
			if st := firstStr(f, []string{"state", "pathstate", "status"}); st != "" && key == "" {
				naa := firstStr(f, mpNAAKeys)
				if naa == "" {
					return
				}
				c := perPath[naa]
				if c == nil {
					c = &[3]int{}
					perPath[naa] = c
					pathOrder = append(pathOrder, naa)
				}
				switch s := strings.ToLower(st); {
				case strings.HasPrefix(s, "active"), s == "on":
					c[0]++
				case strings.HasPrefix(s, "standby"):
					c[1]++
				default:
					c[2]++
				}
				if psp := firstStr(f, mpPSPKeys); psp != "" { // a policy repeated on each path row
					if old, ok := mp[naa]; !ok || old.PSP() == "" {
						mp[naa] = NewPathInfo(psp, firstStr(f, mpSATPKeys), firstInt(f, mpIOPSKeys), firstInt(f, mpQDKeys), -1, -1, -1, -1)
					}
				}
				n++
				return
			}
			if naa, p, ok := mpRecord(f, key); ok {
				mp[naa] = p
				n++
			}
		})
		for _, naa := range pathOrder {
			c := perPath[naa]
			p := mp[naa]
			if !p.ok {
				p = NewPathInfo("", "", -1, -1, -1, -1, -1, -1)
			}
			p.Paths, p.Active, p.Standby, p.Dead = int16(c[0]+c[1]+c[2]), int16(c[0]), int16(c[1]), int16(c[2])
			mp[naa] = p
		}
		if n > 0 {
			h.MPForms = append(h.MPForms, k)
		}
	}
	h.mpRaw = mp
	if v, ok := raw["fc_paths"]; ok {
		h.ITs = parseITs(v)
	}
	nk := map[string]json.RawMessage{} // NVMe-oF controllers (nvme.go), under any spelling of the key
	for k, v := range raw {
		nk[normKey(k)] = v
	}
	for _, k := range nvmeContainerKeys {
		if v, ok := nk[k]; ok && len(h.NVMe) == 0 {
			h.NVMe = parseNVMe(v)
		}
	}
	// HBAs.
	for _, k := range hbaContainerKeys {
		if v, ok := raw[k]; ok && records(v, func(key string, f map[string]json.RawMessage) {
			w := key
			if w == "" || NormWWPN(w) == "" {
				w = firstStr(f, hbaWWPNKeys)
			}
			h.HBAs = append(h.HBAs, HBAInfo{WWPN: w, Model: firstStr(f, hbaModelKeys), Driver: firstStr(f, hbaDrvKeys), Firmware: firstStr(f, hbaFWKeys)})
		}) {
			h.MPForms = append(h.MPForms, k)
			break
		}
	}
	if m, d, fw := str("hba_model"), firstNonEmpty(str("hba_driver"), str("hba_driver_version")), firstNonEmpty(str("hba_firmware"), str("hba_firmware_version")); len(h.HBAs) == 0 && m+d+fw != "" {
		for _, w := range h.PWWNs {
			h.HBAs = append(h.HBAs, HBAInfo{WWPN: w, Model: m, Driver: d, Firmware: fw})
		}
		h.MPForms = append(h.MPForms, "hba_*")
	}
	return nil
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// alignMP sets MP from the parsed records, aligned with the normalised LUNs.
// Records for devices the luns list lacks add those devices.
func (h *Host) alignMP() {
	for i := range h.HBAs {
		if w := NormWWPN(h.HBAs[i].WWPN); w != "" {
			h.HBAs[i].WWPN = w
		}
	}
	raw := h.mpRaw
	h.mpRaw = nil
	if len(raw) == 0 {
		return
	}
	norm := make(map[string]PathInfo, len(raw))
	for k, p := range raw {
		if n := NormNAA(k); n != "" {
			norm[n] = p
		}
	}
	seen := make(map[string]bool, len(h.LUNs))
	for _, n := range h.LUNs {
		seen[n] = true
	}
	for n := range norm {
		if !seen[n] {
			h.LUNs = append(h.LUNs, n)
		}
	}
	h.LUNs = dedupe(h.LUNs)
	h.MP = make([]PathInfo, len(h.LUNs))
	for i, n := range h.LUNs {
		h.MP[i] = norm[n]
	}
}

// PathOf is the record of the i-th LUN (h.LUNs[i]); not Known when none.
func (h Host) PathOf(i int) PathInfo {
	if i < len(h.MP) {
		return h.MP[i]
	}
	return PathInfo{}
}

// MPSummary counts, over an export's hosts, what the multipath records
// carry, for the probe's field check: hosts with records, LUN records with
// each field, hosts with HBA details, and the key forms seen.
func MPSummary(e *Export) string {
	var hosts, recs, psp, iops, satp, qd, paths, state, hba int
	forms := map[string]int{}
	for _, h := range e.ESX {
		if len(h.HBAs) > 0 {
			hba++
		}
		for _, f := range h.MPForms {
			forms[f]++
		}
		any := false
		for _, p := range h.MP {
			if !p.Known() {
				continue
			}
			any = true
			recs++
			if p.PSP() != "" {
				psp++
			}
			if p.RRIOPS >= 0 {
				iops++
			}
			if p.SATP() != "" {
				satp++
			}
			if p.QueueDepth >= 0 {
				qd++
			}
			if p.TotalPaths() >= 0 {
				paths++
			}
			if p.Dead >= 0 || p.Standby >= 0 {
				state++
			}
		}
		if any {
			hosts++
		}
	}
	if hosts == 0 && hba == 0 {
		return "none: no per-LUN path policy, IOPS limit, SATP, queue depth or path state, no HBA driver/firmware (multipath checks say no data)"
	}
	fs := make([]string, 0, len(forms))
	for k, n := range forms {
		fs = append(fs, k+" ("+strconv.Itoa(n)+")")
	}
	sort.Strings(fs)
	return strconv.Itoa(hosts) + " of " + strconv.Itoa(len(e.ESX)) + " hosts, " + strconv.Itoa(recs) + " LUN records: psp " + strconv.Itoa(psp) +
		", rr_iops " + strconv.Itoa(iops) + ", satp " + strconv.Itoa(satp) + ", queue_depth " + strconv.Itoa(qd) + ", paths " + strconv.Itoa(paths) +
		", path states " + strconv.Itoa(state) + "; HBA details on " + strconv.Itoa(hba) + " hosts; keys: " + strings.Join(fs, ", ")
}
