package mds

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Smart zoning and fcalias names (docs/mds.md "Smart zoning and fcalias").
// No extra call: the roles come with the active zoneset, smart zoning per
// VSAN with "show zone status" (health read) or the daily running-config
// copy ("zone smart-zoning enable vsan N"), the fcalias database with
// "show fcalias" (asked only when the zoneset does not expand an fcalias)
// or the same running-config copy.

// Smart-zoning roles of a zone member.
const (
	RoleInit   = "init"
	RoleTarget = "target"
	RoleBoth   = "both"
)

// roleTail: the role printed after a member ("pwwn ... [alias] init",
// "device-alias x target", "fcalias name y vsan 10 both").
var roleTail = regexp.MustCompile(`(?i)\s(init|initiator|target|both)\s*$`)

// lineRole is the smart-zoning role at the end of a printed member line.
func lineRole(t string) string {
	m := roleTail.FindStringSubmatch(" " + t)
	if m == nil {
		return ""
	}
	return NormRole(m[1])
}

// NormRole reads a role as the switch spells it (init, initiator, target,
// both; JSON may also say "initiator-target"): "" when it is none of them.
func NormRole(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "init", "initiator", "i":
		return RoleInit
	case "target", "tgt", "t":
		return RoleTarget
	case "both", "initiator-target", "init-target", "initiator_target":
		return RoleBoth
	}
	return ""
}

// roleKeys: where a JSON zone member row may carry its smart-zoning role.
// Not seen in a real answer yet (check on site): Cisco's NX-API reference
// does not print a smart-zoned member; mdssdk sends "devtype" when it adds one.
var roleKeys = []string{"dev_type", "devtype", "device_type", "smart_role", "zone_member_role", "member_role", "role",
	"fcalias_dev_type", "fcalias_devtype"}

// jsonFCAliasRole reads, for one JSON member row, the fcalias it sits under
// (its own fcalias_name for the alias row; the parent's for a nested row)
// and its role (its own, else its fcalias row's).
func jsonFCAliasRole(m, ctx map[string]any) (fca, role string) {
	role = NormRole(str(first(m, nil, roleKeys...)))
	if role == "" && ctx != nil {
		if _, under := ctx["fcalias_name"]; under {
			role = NormRole(str(first(nil, ctx, roleKeys...)))
		}
	}
	if v, ok := ctx["fcalias_name"]; ok {
		fca = str(v)
	}
	return fca, role
}

// addRole keeps a member's role (the first one given wins).
func (z *Zone) addRole(w, role string) {
	if role == "" || w == "" {
		return
	}
	if z.Roles == nil {
		z.Roles = map[string]string{}
	}
	if _, ok := z.Roles[w]; !ok {
		z.Roles[w] = role
	}
}

// addFCAlias notes an fcalias member and one of its pWWNs (w "" only notes the name).
func (z *Zone) addFCAlias(name, w string) {
	if name == "" {
		return
	}
	if z.FCAliases == nil {
		z.FCAliases = map[string][]string{}
	}
	ws := z.FCAliases[name]
	if w != "" && !slices.Contains(ws, w) {
		ws = append(ws, w)
	}
	z.FCAliases[name] = ws
}

var (
	cfgSmartLine = regexp.MustCompile(`(?i)^\s*(no\s+)?zone\s+smart-zoning\s+enable\s+vsan\s+(\d+)`)
	zsSmartLine  = regexp.MustCompile(`(?i)smart[-_ ]?zoning\s*:\s*(\S+)`)
)

// SmartZoningFromConfig reads "zone smart-zoning enable vsan N" out of a
// running-config copy: VSAN -> true. The default (off) is not printed, so
// a VSAN not listed is off; the caller knows which VSANs exist.
func SmartZoningFromConfig(text string) map[int]bool {
	out := map[int]bool{}
	for _, ln := range strings.Split(text, "\n") {
		if m := cfgSmartLine.FindStringSubmatch(ln); m != nil {
			v, _ := strconv.Atoi(m[2])
			out[v] = m[1] == ""
		}
	}
	return out
}

// FCAliasesFromConfig reads the fcalias database out of a running-config
// copy (same lines as "show fcalias": "fcalias name X vsan N" and its
// "member pwwn ..." lines). Key "vsan/name".
func FCAliasesFromConfig(text string) (pwwns map[string][]string, aliases map[string][]string) {
	return ParseFCAliases(text)
}

// smartOn reads "enabled" / "disabled" (and true/false, on/off).
func smartOn(v string) (on, ok bool) {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(v), ".,")) {
	case "enabled", "enable", "true", "on", "yes", "1":
		return true, true
	case "disabled", "disable", "false", "off", "no", "0":
		return false, true
	}
	return false, false
}
