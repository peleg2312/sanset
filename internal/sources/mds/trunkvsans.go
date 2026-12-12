package mds

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Trunk VSANs of a port or port-channel, from the "show interface" every
// cycle already reads (no extra call). A trunking port (TE, TF, TNP) prints
//
//	Trunk vsans (admin allowed and active) (1,10,20)
//	Trunk vsans (up)                       (10,20)
//	Trunk vsans (isolated)                 ()
//	Trunk vsans (initializing)             ()
//
// and its JSON (NX-OS 8.4 to 9.4) carries the same as trunk_vsans_up /
// trunk_vsans_admin_allowed_and_active (spellings vary: "trunk_vsans_up",
// "TrunkVsansUp", a TABLE of rows with "vsan"); a list may be ranges
// ("1-3,10"). Absent on a port that does not trunk or a release that does
// not print it: TrunkUp is then nil and TrunkKnown false (not known, never
// "carries nothing").

// trunkTextRe: a "Trunk vsans (<what>) (<list>)" line of the printed table.
var trunkTextRe = regexp.MustCompile(`(?i)^trunk\s+vsans\s+\(([^)]*)\)\s*\(([^)]*)\)`)

// trunkTextKey names a printed trunk line's list the way the JSON does.
func trunkTextKey(what string) string {
	w := strings.ToLower(strings.Join(strings.Fields(what), " "))
	switch {
	case w == "up":
		return "trunk_vsans_up"
	case strings.Contains(w, "allowed"):
		return "trunk_vsans_admin_allowed_and_active"
	}
	return ""
}

// trunkUpKey: a squashed field key that holds the VSANs up on a trunk.
func trunkUpKey(sk string) bool {
	return strings.HasPrefix(sk, "trunkvsan") && strings.HasSuffix(sk, "up")
}

// parseVSANList reads "1,10-12, 20" (or a JSON number, or a list of either)
// into sorted VSAN ids. ok false: a value that is not a VSAN list.
func parseVSANList(v any) (out []int, ok bool) {
	add := func(s string) bool {
		s = strings.Trim(strings.TrimSpace(s), "()")
		if s == "" {
			return true
		}
		for _, part := range strings.Split(s, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			lo, hi, rng := strings.Cut(part, "-")
			a, err := strconv.Atoi(strings.TrimSpace(lo))
			if err != nil || a < 1 || a > 4094 {
				return false
			}
			b := a
			if rng {
				if b, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil || b < a || b > 4094 || b-a > 4094 {
					return false
				}
			}
			for x := a; x <= b; x++ {
				out = append(out, x)
			}
		}
		return true
	}
	switch t := v.(type) {
	case string:
		ok = add(t)
	case float64:
		ok = add(strconv.Itoa(int(t)))
	case []any:
		ok = true
		for _, x := range t {
			switch y := x.(type) {
			case map[string]any:
				if !add(str(first(y, nil, "vsan", "vsan_id", "id"))) {
					return nil, false
				}
			default:
				l, k := parseVSANList(y)
				if !k {
					return nil, false
				}
				out = append(out, l...)
			}
		}
	case map[string]any:
		return parseVSANList(first(t, nil, "vsan", "vsan_id", "id", "ROW_vsan"))
	}
	if !ok {
		return nil, false
	}
	sort.Ints(out)
	return uniqInts(out), true
}

func uniqInts(l []int) []int {
	var o []int
	for i, x := range l {
		if i == 0 || x != l[i-1] {
			o = append(o, x)
		}
	}
	return o
}

// trunkVSANs finds the trunk-up VSAN list among an interface's fields.
func trunkVSANs(fields map[string]any) (up []int, known bool) {
	for k, v := range fields {
		if !trunkUpKey(squash(k)) {
			continue
		}
		if l, ok := parseVSANList(v); ok {
			return l, true
		}
	}
	return nil, false
}

// Carries says whether the port carries VSAN vsan: on a trunk, its up
// VSANs; on a port that does not trunk (F, NP, E), its port VSAN. known
// false when SANset cannot tell (no trunk list, no port VSAN, port down).
func (p Port) Carries(vsan int) (carried, known bool) {
	if vsan <= 0 || !p.Up() {
		return false, false
	}
	if strings.HasPrefix(strings.ToUpper(p.Mode), "T") {
		if !p.TrunkKnown {
			return false, false
		}
		for _, v := range p.TrunkUp {
			if v == vsan {
				return true, true
			}
		}
		return false, true
	}
	if p.TrunkKnown && len(p.TrunkUp) > 0 { // a release that lists the trunk on a port it calls F
		for _, v := range p.TrunkUp {
			if v == vsan {
				return true, true
			}
		}
		return false, true
	}
	if p.VSAN > 0 && p.Mode != "" {
		return p.VSAN == vsan, true
	}
	return false, false
}
