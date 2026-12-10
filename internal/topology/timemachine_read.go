package topology

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// TMField is one path field then and now.
type TMField struct {
	Field, Then, Now string
	Changed          bool
	// Unsure: the field changed in the window holding T, between these two builds.
	Unsure string `json:",omitempty"`
}

// TMSection is one object of the path (the VM, its host then, a device).
type TMSection struct {
	Kind, Key, Title      string
	ThenExists, NowExists bool
	Fields                []TMField
}

// TMGap is a build after T in which some sources were not compared.
type TMGap struct{ Since, Until, What string }

// TimeView is an object's storage path at a past time next to now.
type TimeView struct {
	Kind, Key   string
	At          string // T, RFC 3339 UTC
	BuiltAt     string // the current snapshot ("now")
	HistoryFrom string // the oldest time the per-object history covers
	// BeforeHistory: T is before HistoryFrom; the "then" values are those at HistoryFrom.
	BeforeHistory bool
	// Kept: this snapshot keeps the per-object history at all.
	Kept     bool
	Sections []TMSection
	Gaps     []TMGap
	// ThenRefs are change refs of the path at T (host, devices, HBAs, switch ports).
	ThenRefs []string
	// NotKept names what the live page shows whose past is not kept.
	NotKept []string
}

// fieldOrder is the display order of the fixed fields per kind.
var fieldOrder = map[string][]string{
	"vm":   {fExists, fHost, fCluster, fDatastores, fDevices, fRDMs, fMissing, fFabrics},
	"host": {fExists, fCluster, fHostDevices, fHBAs},
	"lun":  {fExists, fArray, fSize, fSGs, "mapped sdcs", fDatastores, fHosts, fHostList, fRDMs},
}

// notKept is what each live page shows that the time machine cannot show as it was.
var notKept = map[string][]string{
	"vm": {"multipath policy and path counts (current value, history not kept)",
		"datastore size and free space (current value, history not kept; datastore growth is in What changed)",
		"HBA model, driver and firmware (current value; version changes are in What changed)"},
	"host": {"multipath policy and path counts (current value, history not kept)",
		"HBA model, driver and firmware (current value; version changes are in What changed)",
		"switch port speed and optics (current value, history not kept)"},
	"lun": {"space used and allocation (current value, history not kept; see Capacity)",
		"masking views and port groups (current value, history not kept; host list and storage groups are kept)"},
}

// curState reads one object's current state (nil: not in the snapshot).
func (s *Snapshot) curState(ctx context.Context, kind, key string) (*objRec, error) {
	r := &stateReader{ctx: ctx, db: s.db}
	var m map[string]*objRec
	switch kind {
	case "vm", "host":
		vc, name, _ := strings.Cut(key, "/")
		if kind == "vm" {
			m = r.vmStates(&filter{"c.name = ? AND v.name = ?", []any{vc, name}})
		} else {
			m = r.hostStates(&filter{"c.name = ? AND h.name = ?", []any{vc, name}}, s.tmPorts(ctx))
		}
	case "lun":
		m = r.lunStates([]string{key}, nil)
	}
	if r.err != nil {
		return nil, r.err
	}
	return m[key], nil
}

// tmPorts names array target ports, once per snapshot.
func (s *Snapshot) tmPorts(ctx context.Context) map[string]string {
	s.tmMu.Lock()
	defer s.tmMu.Unlock()
	if s.tmPortNames == nil {
		r := &stateReader{ctx: ctx, db: s.db}
		p := r.arrayPorts()
		if r.err != nil {
			return p
		}
		s.tmPortNames = p
	}
	return s.tmPortNames
}

// deltas reads an object's recorded changes after at, newest first.
func (s *Snapshot) deltas(ctx context.Context, ref, at string) ([]Delta, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT until, since, state FROM obj_history WHERE ref = ? AND until > ? ORDER BY until DESC", ref, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delta
	for rows.Next() {
		var d Delta
		var st string
		if err := rows.Scan(&d.Until, &d.Since, &st); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(st), &d.Old) != nil {
			continue
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// stateAt is one object's state then and now.
func (s *Snapshot) stateAt(ctx context.Context, kind, key, at string) (then, now ObjState, unsure []Uncertain, err error) {
	cur, err := s.curState(ctx, kind, key)
	if err != nil {
		return nil, nil, nil, err
	}
	now = ObjState{fExists: "no"}
	if cur != nil {
		now = cur.f
	}
	ds, err := s.deltas(ctx, kind+":"+key, at)
	if err != nil {
		return nil, nil, nil, err
	}
	then, unsure = ReverseApply(now, ds, at)
	return then, now, unsure, nil
}

// section lays out one object's fields then and now.
func section(kind, key, title string, then, now ObjState, unsure []Uncertain) TMSection {
	sec := TMSection{Kind: kind, Key: key, Title: title, ThenExists: then[fExists] != "no", NowExists: now[fExists] != "no"}
	seen := map[string]bool{}
	var keys []string
	for _, f := range fieldOrder[kind] {
		seen[f] = true
		keys = append(keys, f)
	}
	var dyn []string
	for _, st := range []ObjState{then, now} {
		for f := range st {
			if !seen[f] {
				seen[f] = true
				dyn = append(dyn, f)
			}
		}
	}
	// HBA fields grouped by WWPN: login, FI, zones, targets.
	rank := map[string]int{pLogin: 0, pFI: 1, pZones: 2, pTargets: 3}
	split := func(f string) (string, int) {
		for p, n := range rank {
			if strings.HasPrefix(f, p) {
				return strings.TrimPrefix(f, p), n
			}
		}
		return f, 9
	}
	sort.Slice(dyn, func(i, j int) bool {
		wi, ri := split(dyn[i])
		wj, rj := split(dyn[j])
		if wi != wj {
			return wi < wj
		}
		return ri < rj
	})
	keys = append(keys, dyn...)
	un := map[string]string{}
	for _, u := range unsure {
		un[u.Field] = u.Since + " – " + u.Until
	}
	for _, f := range keys {
		tv, nv := then[f], now[f]
		if !sec.ThenExists && f != fExists {
			tv = ""
		}
		if !sec.NowExists && f != fExists {
			nv = ""
		}
		if tv == "" && nv == "" {
			continue
		}
		sec.Fields = append(sec.Fields, TMField{Field: f, Then: tv, Now: nv, Changed: tv != nv, Unsure: un[f]})
	}
	return sec
}

// maxTMDevices caps the device sections of a VM.
const maxTMDevices = 24

// ObjectAt rebuilds an object's storage path at a past time: kind vm or
// host (key "vc/name") or lun (key NAA).
func (s *Snapshot) ObjectAt(ctx context.Context, kind, key string, at time.Time) (*TimeView, error) {
	atS := at.UTC().Format(time.RFC3339)
	v := &TimeView{Kind: kind, Key: key, At: atS, NotKept: notKept[kind]}
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='built_at'").Scan(&v.BuiltAt)
	v.Kept = s.hasTable(ctx, "obj_history")
	if v.Kept {
		_ = s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='obj_history_from'").Scan(&v.HistoryFrom)
	}
	if v.HistoryFrom == "" {
		v.HistoryFrom = v.BuiltAt
	}
	v.BeforeHistory = atS < v.HistoryFrom
	if !v.Kept {
		v.BeforeHistory = true
	}
	refs := map[string]bool{kind + ":" + key: true}
	addSec := func(kind, key, title string) (ObjState, error) {
		var then, now ObjState
		var unsure []Uncertain
		var err error
		if v.Kept {
			then, now, unsure, err = s.stateAt(ctx, kind, key, atS)
		} else {
			cur, cerr := s.curState(ctx, kind, key)
			if cerr != nil {
				return nil, cerr
			}
			now = ObjState{fExists: "no"}
			if cur != nil {
				now = cur.f
			}
			then = now
		}
		if err != nil {
			return nil, err
		}
		v.Sections = append(v.Sections, section(kind, key, title, then, now, unsure))
		return then, nil
	}
	hostRefs := func(vc string, then ObjState) {
		for f, val := range then {
			if w, ok := strings.CutPrefix(f, pLogin); ok {
				refs["wwpn:"+w] = true
				for _, l := range strings.Split(val, ", ") {
					if sw, rest, ok := strings.Cut(l, " "); ok && l != "not logged in" {
						port, _, _ := strings.Cut(rest, " ")
						refs["port:"+sw+"/"+port] = true
					}
				}
			}
		}
	}
	switch kind {
	case "vm":
		then, err := addSec("vm", key, "VM "+key)
		if err != nil {
			return nil, err
		}
		vc, _, _ := strings.Cut(key, "/")
		if h := then[fHost]; h != "" && then[fExists] != "no" {
			hk := vc + "/" + h
			refs["host:"+hk] = true
			ht, err := addSec("host", hk, "ESXi host "+h+" (where the VM ran then)")
			if err != nil {
				return nil, err
			}
			hostRefs(vc, ht)
		}
		devs := map[string]bool{}
		for _, f := range []string{fDevices, fRDMs} {
			for _, n := range strings.Split(then[f], ", ") {
				if n != "" {
					devs[n] = true
				}
			}
		}
		if then[fExists] != "no" {
			for _, n := range sortedKeys(devs) {
				refs["lun:"+n] = true
				if len(v.Sections) >= 2+maxTMDevices {
					continue
				}
				if _, err := addSec("lun", n, "Device "+n); err != nil {
					return nil, err
				}
			}
		}
	case "host":
		then, err := addSec("host", key, "ESXi host "+key)
		if err != nil {
			return nil, err
		}
		vc, _, _ := strings.Cut(key, "/")
		hostRefs(vc, then)
	case "lun":
		if _, err := addSec("lun", key, "Device "+key); err != nil {
			return nil, err
		}
	}
	v.ThenRefs = sortedKeys(refs)
	if v.Kept {
		rows, err := s.db.QueryContext(ctx, "SELECT since, until, what FROM obj_history_gaps WHERE until > ? ORDER BY until DESC LIMIT 50", atS)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var g TMGap
			if err := rows.Scan(&g.Since, &g.Until, &g.What); err != nil {
				return nil, err
			}
			v.Gaps = append(v.Gaps, g)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return v, nil
}
