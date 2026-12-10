package probe

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Site day: every assumption the docs and the bug hunt left "to check on
// site" is one check with a stable id (K4, A1, U3...). docs/site-day.md is
// the ordered checklist that says, per id, what to do when it says WARN.
// A check that is a step of that list carries its id at the start of its
// name ("K4 pwwn forms"); AssignIDs gives the older, unnamed ones theirs.

// Summary verdicts.
const (
	StatusOK     = "OK"
	StatusCheck  = "CHECK"
	StatusFailed = "FAILED"
)

var idRe = regexp.MustCompile(`^[A-Z]\d+ `)

// checkIDs maps the names of checks made elsewhere to their site-day id.
// A name ending in "*" matches as a prefix.
var checkIDs = []struct{ name, id string }{
	{"read-only", "R1"},
	{"clock (HTTP Date)", "T1"},
	{"newest sample", "T2"},
	{"ntp", "T3"},
	{"timezone", "T4"},
	{"change check", "K3"},
	{"vCenter *", "K7"},
	{"esx data", "K11"},
	{"vm data", "K11"},
	{"ds data", "K11"},
	{"duplicate VM names", "K11"},
	{"auth header", "A6"},
	{"aria version", "A7"},
	{"unisphere version", "U1"},
	{"arrays (model, ucode)", "U1"},
	{"remote arrays", "U2"},
	{"nx-os version", "M1"},
	{"modules", "M1"},
	{"NX-API answer size", "M5"},
	{"SAN Analytics", "M7"},
	{"64G ports", "M8"},
	{"ucs version", "C1"},
	{"domains", "C4"},
	{"domains with no servers", "C4"},
	{"powerflex version", "P1"},
	{"bulk querySelectedStatistics", "P3"},
	{"5.x /dtapi metrics query", "P3"},
	{"5.x *", "P7"},
	{"kubernetes version", "O1"},
	{"token expiry", "O2"},
	{"csi *", "O3"},
	{"ONTAP clusters", "H1"},
	{"Harvest metric prefix", "H2"},
	{"ONTAP clusters with no serial_hex on lun_labels", "H3"},
	{"qos_detail_volume_resource_latency", "H6"},
	{"fcp_util_percent", "H6"},
	{"headroom_aggr_current_utilization", "H6"},
	{"harvest version", "H7"},
	{"victoriametrics flags", "H8"},
	{"search.*", "H8"},
	{"retentionPeriod", "H8"},
	{"dedup.minScrapeInterval", "H8"},
}

// IDOf gives the site-day id of a check name ("" when it has none).
func IDOf(name string) string {
	if idRe.MatchString(name) {
		id, _, _ := strings.Cut(name, " ")
		return id
	}
	for _, c := range checkIDs {
		if p, ok := strings.CutSuffix(c.name, "*"); ok && strings.HasPrefix(name, p) || c.name == name {
			return c.id
		}
	}
	return ""
}

// FixedCheckName: a check name made of SANset's own words only (no source
// name in it), safe to carry out unsanitized.
func FixedCheckName(name string) bool {
	if idRe.MatchString(name) {
		_, name, _ = strings.Cut(name, " ")
	}
	if strings.HasPrefix(name, "vCenter ") || strings.HasPrefix(name, "csi ") { // carry a vCenter or driver name
		return false
	}
	for _, c := range checkIDs {
		if p, ok := strings.CutSuffix(c.name, "*"); ok && strings.HasPrefix(name, p) || c.name == name {
			return true
		}
	}
	return fixedNames[name]
}

// fixedNames are the names of the site-day checks made here.
var fixedNames = map[string]bool{}

func init() {
	for _, n := range []string{"samples per stat key", "timestamps on 5-minute boundaries", "lag per vCenter", "VMs without data",
		"masking objects", "effective_wwn and storage groups", "storage groups in performance", "switch wwn", "device-alias database",
		"zone members", "chunk mode", "counter keys", "fcPIo.adminState", "fcPIo.ifRole", "FC uplinks", "login", "SDC os types",
		"pool names", "Failed PVs", "Trident backend types", "static FC PVs", "snapmirror_labels", "fc_lif_labels",
		"vCenter in two Aria sources", "vCenter names against kuparashit", "array local on two Unisphere servers",
		"interface zone members on other switches", "eui datastores against PowerFlex systems", "pwwn forms",
		"hosts with HBA WWNs", "eui devices on hosts", "datastore device forms", "vCenter spellings", "escaped VM names",
		"VMs without a host", "VM datastores not in the ds download"} {
		fixedNames[n] = true
	}
	for _, k := range kuparashit.Kinds {
		fixedNames[k+" download size"], fixedNames[k+" first byte"] = true, true
	}
	for _, m := range []string{"txwait", "rxwait", "credit_loss", "tx_credit_zero", "timeout_discards"} {
		fixedNames[m+" counter keys"] = true
	}
}

// AssignIDs puts the site-day id in front of every check name that has one.
func AssignIDs(r *Report) {
	for i, c := range r.Checks {
		if id := IDOf(c.Name); id != "" && !idRe.MatchString(c.Name) {
			r.Checks[i].Name = id + " " + c.Name
		}
	}
}

func idc(id, name, level, detail string) Check {
	return Check{Name: id + " " + name, Level: level, Detail: detail}
}

// SiteDayChecks reads a finished report (notes, steps, fields, Harvest
// coverage) and states each site-day assumption as a check.
func SiteDayChecks(r *Report) []Check {
	if r.Err != "" && len(r.Notes) == 0 {
		return nil
	}
	n := r.Notes
	var out []Check
	switch r.Source {
	case "aria":
		if v, ok := n["samples_per_key"]; ok {
			var zero []string
			keys := 0
			for _, kv := range strings.Split(v, ", ") {
				k, c, ok := strings.Cut(kv, "=")
				if !ok {
					continue
				}
				keys++
				if c == "0" {
					zero = append(zero, k)
				}
			}
			if len(zero) > 0 {
				out = append(out, idc("A1", "samples per stat key", Warn, fmt.Sprintf("%d of %d keys returned no sample: %s (not collected, or named differently on this version)", len(zero), keys, strings.Join(zero, " "))))
			} else if keys > 0 {
				out = append(out, idc("A1", "samples per stat key", OK, fmt.Sprintf("all %d keys have samples", keys)))
			}
		}
		if v, ok := n["timestamps_on_5min_boundary"]; ok {
			a, b, _ := strings.Cut(v, " of ")
			if a != b {
				out = append(out, idc("A2", "timestamps on 5-minute boundaries", Warn, v+": samples are not 5-minute roll-ups; the gap checker would count buckets wrong"))
			} else {
				out = append(out, idc("A2", "timestamps on 5-minute boundaries", OK, v))
			}
		}
		if v, ok := n["lag_per_vcenter"]; ok {
			var late []string
			worst := time.Duration(0)
			for _, kv := range strings.Split(v, ", ") {
				i := strings.LastIndex(kv, "=")
				if i < 0 {
					continue
				}
				d, err := time.ParseDuration(kv[i+1:])
				if err != nil {
					continue
				}
				worst = max(worst, d)
				if d > 20*time.Minute {
					late = append(late, kv)
				}
			}
			if len(late) > 0 {
				out = append(out, idc("A3", "lag per vCenter", Warn, "far behind (over 20 min): "+strings.Join(late, ", ")+": a slow remote collector or a stopped adapter"))
			} else {
				out = append(out, idc("A3", "lag per vCenter", OK, "every vCenter within "+worst.String()))
			}
		}
		if v, ok := n["resources_without_data"]; ok {
			if v == "0" {
				out = append(out, idc("A4", "VMs without data", OK, "none"))
			} else {
				out = append(out, idc("A4", "VMs without data", Info, v+" VMs listed with no stats (retained or powered-off): one re-fetch batch per cycle"))
			}
		}
	case "unisphere":
		views, classic := 0, false
		for k, v := range n {
			if a, ok := strings.CutSuffix(k, " masking"); ok {
				if stepFailed(r, a+" masking views, port groups, hosts") {
					continue // the error is the line (S1), not an empty answer
				}
				fmt.Sscanf(v, "%d views", &views)
				classic = strings.Contains(v, "classic true")
				switch {
				case views == 0:
					out = append(out, idc("U4", "masking objects", Warn, v+": no masking view read: no VM-to-port path for this Unisphere"))
				case classic:
					out = append(out, idc("U4", "masking objects", Info, v+": enhanced masking objects refused (404), the classic sloprovisioning ones are read"))
				default:
					out = append(out, idc("U4", "masking objects", OK, v+" (enhanced API names)"))
				}
			}
			if strings.HasSuffix(k, " volumes") {
				lvl := OK
				if !strings.Contains(v, " 0 with effective_wwn") {
					lvl = Info
				}
				out = append(out, idc("U6", "effective_wwn and storage groups", lvl, v))
			}
		}
		sgs, perf := map[string]int{}, map[string]int{}
		for _, s := range r.Steps {
			if s.Err != "" {
				continue
			}
			if a, ok := strings.CutSuffix(s.Name, " storage-groups (ids)"); ok {
				sgs[a] = s.Objects
			}
			if a, ok := strings.CutSuffix(s.Name, " perf StorageGroup"); ok {
				perf[a] = s.Objects
			}
		}
		var short []string
		for _, a := range sortedKeys(perf) {
			if sgs[a] > perf[a] {
				short = append(short, fmt.Sprintf("%s %d of %d", a, perf[a], sgs[a]))
			}
		}
		if len(short) > 0 {
			out = append(out, idc("U5", "storage groups in performance", Warn, "Unisphere leaves storage groups out of StorageGroup metrics (empty ones?): "+strings.Join(short, ", ")+"; the collector re-asks them by id each cycle"))
		} else if len(perf) > 0 {
			out = append(out, idc("U5", "storage groups in performance", OK, "every storage group has metrics"))
		}
	case "mds":
		if v, ok := n["switch wwn"]; ok {
			if strings.HasPrefix(v, "not read") {
				out = append(out, idc("M2", "switch wwn", Warn, v))
			} else {
				out = append(out, idc("M2", "switch wwn", OK, v))
			}
		}
		if v, ok := n["device-alias database"]; ok {
			lvl := OK
			if strings.HasPrefix(v, "0 ") {
				lvl = Info
				v += ": empty (no device-alias zoning, or the command was refused)"
			}
			out = append(out, idc("M3", "device-alias database", lvl, v))
		}
		if v, ok := n["zone members"]; ok {
			var pw, al, alk, in, inh, fc, fch, unk int
			fmt.Sscanf(v, "pwwn %d, device-alias %d (%d in the alias database), interface %d (%d on this switch), fcid %d (%d logged in here), unknown form %d", &pw, &al, &alk, &in, &inh, &fc, &fch, &unk)
			if al > alk || unk > 0 {
				out = append(out, idc("M4", "zone members", Warn, v+": aliases not in the database and unknown forms stay unresolved (look at the member keys in the capture)"))
			} else {
				out = append(out, idc("M4", "zone members", OK, v))
			}
		}
		if v, ok := n["chunk mode"]; ok {
			out = append(out, idc("M5", "chunk mode", Info, v))
		} else if _, ok := n["zones"]; ok {
			out = append(out, idc("M5", "chunk mode", OK, "not needed: every answer came in one reply"))
		}
		var keys []string
		for _, m := range []string{"sanset_mds_port_txwait_total", "sanset_mds_port_rxwait_total", "sanset_mds_port_credit_loss_total", "sanset_mds_port_tx_credit_zero_total", "sanset_mds_port_timeout_discards_total"} {
			v, ok := n[m]
			if !ok {
				continue
			}
			short := strings.TrimSuffix(strings.TrimPrefix(m, "sanset_mds_port_"), "_total")
			if strings.HasPrefix(v, "no matching key") {
				out = append(out, idc("M6", short+" counter keys", Warn, "no matching key on this release: "+short+" stays empty"))
				continue
			}
			ks := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '|' || r == ' ' })
			for _, a := range ks {
				for _, b := range ks {
					if a != b && strings.Contains(b, a) {
						out = append(out, idc("M6", short+" counter keys", Warn, v+": "+b+" contains "+a+": summed twice?"))
					}
				}
			}
			keys = append(keys, short+"="+v)
		}
		if len(keys) > 0 {
			out = append(out, idc("M6", "counter keys", OK, strings.Join(keys, "; ")))
		}
	case "ucs":
		for _, f := range r.Fields {
			if !strings.HasSuffix(f.Field, "fcPIo.adminState") && !strings.HasSuffix(f.Field, "fcPIo.ifRole") {
				continue
			}
			if f.Status == Found {
				out = append(out, idc("C2", strings.TrimPrefix(f.Field, "fcPIo: "), OK, "filled: disabled and storage ports are left out of the uplinks"))
			} else {
				out = append(out, idc("C2", strings.TrimPrefix(f.Field, "fcPIo: "), Warn, f.Status+": disabled or storage (direct-attach) FC ports would count as uplinks"))
			}
		}
		if v, ok := n["fc uplinks"]; ok {
			per := map[string]int{}
			for k, x := range n {
				if strings.HasPrefix(k, "domain ") {
					var vh, up int
					fmt.Sscanf(x, "%d vHBAs, %d FC uplinks", &vh, &up)
					per[strconv.Itoa(up)]++
				}
			}
			var forms []string
			for _, k := range sortedKeys(per) {
				forms = append(forms, fmt.Sprintf("%d domains with %s", per[k], k))
			}
			out = append(out, idc("C3", "FC uplinks", Info, v+"; "+strings.Join(forms, ", ")+": compare with the cabled uplinks"))
		}
	case "powerflex":
		if v, ok := n["auth"]; ok {
			out = append(out, idc("P2", "login", OK, v))
		}
		if v, ok := n["sdc os types"]; ok {
			lvl := OK
			if n["sdcs"] != "0" && !strings.Contains(strings.ToLower(v), "esx") {
				lvl = Warn
				v += ": no SDC says Esx: ESXi hosts are found by osType"
			}
			out = append(out, idc("P4", "SDC os types", lvl, v))
		}
		if v, ok := n["pool names in several protection domains"]; ok {
			if v == "none" {
				out = append(out, idc("P5", "pool names", OK, "each pool name is in one protection domain"))
			} else {
				out = append(out, idc("P5", "pool names", Warn, "same name in several protection domains: "+v+": Capacity shows PD/pool; check the Impact page names them apart"))
			}
		}
	case "openshift":
		if v, ok := n["failed pvs"]; ok {
			if v == "0" {
				out = append(out, idc("O4", "Failed PVs", OK, "none"))
			} else {
				out = append(out, idc("O4", "Failed PVs", Warn, v+" PVs in phase Failed (oc get pv | grep Failed): their volume may be gone"))
			}
		}
		if v, ok := n["trident backend types"]; ok {
			lvl := OK
			if m := regexp.MustCompile(`ontap-san-economy (\d+) PVs`).FindStringSubmatch(v); m != nil && m[1] != "0" {
				lvl = Warn
				v += ": economy PVs share a FlexVol; SANset maps them to the volume, not to their own LUN"
			}
			out = append(out, idc("O5", "Trident backend types", lvl, v))
		} else {
			for _, s := range r.Steps {
				if s.Name == "storage classes" && s.Err != "" {
					out = append(out, idc("O5", "Trident backend types", Info, "storage classes not read ("+s.Err+"): run oc get sc -o jsonpath='{..parameters.backendType}'"))
				}
			}
		}
		for k, v := range n {
			if k == "driver fc (static)" {
				var all, with int
				fmt.Sscanf(v, "%d PVs, %d", &all, &with)
				if with < all {
					out = append(out, idc("O6", "static FC PVs", Warn, fmt.Sprintf("%d of %d static FC PVs give targetWWNs + lun, no WWID: no device for them", all-with, all)))
				} else {
					out = append(out, idc("O6", "static FC PVs", OK, v))
				}
			}
		}
	case "harvest":
		has := map[string]bool{}
		for _, c := range r.Checks {
			has[c.Name] = true
		}
		if !has["Harvest metric prefix"] && len(r.Harvest) > 0 {
			out = append(out, idc("H2", "Harvest metric prefix", OK, "plain names (no global_prefix)"))
		}
		for _, m := range r.Harvest {
			switch m.Name {
			case "snapmirror_labels":
				switch {
				case m.Series == 0:
					out = append(out, idc("H4", "snapmirror_labels", Info, "no series: no SnapMirror, or the template is off"))
				case containsStr(m.Missing, "source_cluster"):
					out = append(out, idc("H4", "snapmirror_labels", Warn, "no source_cluster label: a source volume is matched by SVM:volume only"))
				default:
					out = append(out, idc("H4", "snapmirror_labels", OK, fmt.Sprintf("%d series with source_cluster", m.Series)))
				}
			case "fc_lif_labels":
				if m.Series == 0 {
					out = append(out, idc("H5", "fc_lif_labels", Warn, "no series: SANset's fc_lif template is not running: no NetApp LIFs on the path"))
				} else {
					out = append(out, idc("H5", "fc_lif_labels", OK, fmt.Sprintf("%d FC LIFs", m.Series)))
				}
			}
		}
	}
	return out
}

func stepFailed(r *Report, name string) bool {
	for _, s := range r.Steps {
		if s.Name == name && s.Err != "" {
			return true
		}
	}
	return false
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// CrossChecks compares sources with each other: a vCenter read by two Aria
// sources, an array local on two Unisphere servers, Aria's vCenters against
// kuparashit's, MDS interface zone members on switches not in the config,
// and PowerFlex system ids against the eui datastores of ESXi.
func CrossChecks(reports []*Report) {
	by := map[string][]*Report{}
	for _, r := range reports {
		by[r.Source] = append(by[r.Source], r)
	}
	// A5: the same vCenter in two Aria sources.
	vcAria := map[string][]string{}
	for _, r := range by["aria"] {
		for _, vc := range lagVCs(r.Notes["lag_per_vcenter"]) {
			vcAria[vc] = append(vcAria[vc], r.Instance)
		}
	}
	for _, r := range by["aria"] {
		var both []string
		for _, vc := range lagVCs(r.Notes["lag_per_vcenter"]) {
			if len(vcAria[vc]) > 1 {
				both = append(both, vc+" ("+strings.Join(vcAria[vc], ", ")+")")
			}
		}
		if len(both) > 0 {
			r.Checks = append(r.Checks, idc("A5", "vCenter in two Aria sources", Warn, strings.Join(both, "; ")+": two nodes of one cluster? configure one, each VM is read twice"))
		} else if len(by["aria"]) > 1 && len(vcAria) > 0 {
			r.Checks = append(r.Checks, idc("A5", "vCenter in two Aria sources", OK, "none"))
		}
	}
	// A8: Aria's vCenter names against kuparashit's (exact, or first label).
	kupVC := map[string]bool{}
	for _, r := range by["kuparashit"] {
		for k := range r.Notes {
			if vc, ok := strings.CutPrefix(k, "vCenter "); ok {
				kupVC[strings.ToLower(vc)] = true
			}
		}
	}
	if len(kupVC) > 0 {
		for _, r := range by["aria"] {
			var miss []string
			vcs := lagVCs(r.Notes["lag_per_vcenter"])
			for _, vc := range vcs {
				l := strings.ToLower(vc)
				short, _, _ := strings.Cut(l, ".")
				if !kupVC[l] && !kupVC[short] {
					miss = append(miss, vc)
				}
			}
			if len(miss) > 0 {
				r.Checks = append(r.Checks, idc("A8", "vCenter names against kuparashit", Warn, strings.Join(miss, " ")+": no kuparashit vCenter of that name (or its first label): their VMs get no numbers"))
			} else if len(vcs) > 0 {
				r.Checks = append(r.Checks, idc("A8", "vCenter names against kuparashit", OK, fmt.Sprintf("all %d match", len(vcs))))
			}
		}
	}
	// U3: one array local on two Unisphere servers.
	owner := map[string][]string{}
	for _, r := range by["unisphere"] {
		for _, a := range strings.Fields(r.Notes["local arrays"]) {
			owner[a] = append(owner[a], r.Instance)
		}
	}
	for _, r := range by["unisphere"] {
		var two []string
		for _, a := range strings.Fields(r.Notes["local arrays"]) {
			if len(owner[a]) > 1 {
				two = append(two, a+" ("+strings.Join(owner[a], ", ")+")")
			}
		}
		if len(two) > 0 {
			r.Checks = append(r.Checks, idc("U3", "array local on two Unisphere servers", Warn, strings.Join(two, "; ")+": only the one registered for performance answers its metrics; list the array under that source only (unisphere.arrays)"))
		} else if _, ok := r.Notes["local arrays"]; ok {
			r.Checks = append(r.Checks, idc("U3", "array local on two Unisphere servers", OK, "none"))
		}
	}
	// U2: a remote array is fine when another configured Unisphere has it local.
	for _, r := range by["unisphere"] {
		rem := strings.Fields(r.Notes["remote arrays skipped"])
		if len(rem) == 0 || len(by["unisphere"]) < 2 { // one probed alone: cannot tell
			continue
		}
		var where, orphan []string
		for _, a := range rem {
			if len(owner[a]) > 0 {
				where = append(where, a+" on "+strings.Join(owner[a], ", "))
			} else {
				orphan = append(orphan, a)
			}
		}
		lvl, d := OK, "skipped here, read where local: "+strings.Join(where, "; ")
		if len(orphan) > 0 {
			lvl, d = Warn, strings.Join(orphan, " ")+": local on no Unisphere in the config: add the Unisphere where it is local (no data for it otherwise)"
		}
		for i, c := range r.Checks {
			if c.Name == "remote arrays" || c.Name == "U2 remote arrays" {
				r.Checks[i] = idc("U2", "remote arrays", lvl, d)
			}
		}
	}
	// M9: interface members on a switch WWN that no MDS source has.
	swwn := map[string]bool{}
	for _, r := range by["mds"] {
		if w := r.Notes["switch wwn"]; !strings.HasPrefix(w, "not read") {
			swwn[w] = true
		}
	}
	for _, r := range by["mds"] {
		if len(by["mds"]) < 2 { // one switch probed alone: cannot tell
			break
		}
		var miss []string
		for _, w := range strings.Fields(r.Notes["zone interface switch wwns"]) {
			if !swwn[w] {
				miss = append(miss, w)
			}
		}
		if len(miss) > 0 {
			r.Checks = append(r.Checks, idc("M9", "interface zone members on other switches", Warn, strings.Join(miss, " ")+": no MDS source has that switch WWN; those members stay unresolved (switch missing from the config, or a per-VSAN WWN)"))
		}
	}
	// P6: ESXi eui datastores against PowerFlex system ids.
	sys := map[string]string{}
	for _, r := range by["powerflex"] {
		if id := strings.ToLower(r.Notes["system id"]); id != "" {
			sys[id] = r.Instance
		}
	}
	for _, r := range by["kuparashit"] {
		pre, ok := r.Notes["eui prefixes"]
		if !ok || len(sys) == 0 {
			continue
		}
		var miss []string
		known := 0
		for _, p := range strings.Fields(pre) {
			if _, ok := sys[strings.ToLower(p)]; ok {
				known++
			} else {
				miss = append(miss, p)
			}
		}
		if len(miss) > 0 {
			r.Checks = append(r.Checks, idc("P6", "eui datastores against PowerFlex systems", Warn, fmt.Sprintf("%d eui prefixes are no PowerFlex system id: %s (system not in the config, or the eui form differs: matched by volume id only)", len(miss), strings.Join(miss, " "))))
		} else {
			r.Checks = append(r.Checks, idc("P6", "eui datastores against PowerFlex systems", OK, fmt.Sprintf("every eui datastore starts with one of %d PowerFlex system ids", known)))
		}
	}
}

// lagVCs: the vCenter names of an Aria "lag_per_vcenter" note.
func lagVCs(v string) []string {
	var out []string
	for _, kv := range strings.Split(v, ", ") {
		if i := strings.LastIndex(kv, "="); i > 0 {
			out = append(out, kv[:i])
		}
	}
	return out
}

// Summarize sets r.Status and r.Why: FAILED (the cycle failed), CHECK (a
// WARN, a field MISSING, a failed step or over the deadline) or OK.
func Summarize(r *Report) {
	var why []string
	if r.Err != "" {
		r.Status, r.Why = StatusFailed, tidyErr(r.Err)
		if r.Reason != "" && r.Reason != r.Err {
			r.Why = r.Reason // in plain words; the raw error is in the report above
		}
		if h := Hint(r.Err); h != "" && !strings.Contains(r.Why, h) {
			r.Why += " -> " + h
		} else if h == "" && (strings.Contains(r.Err, "HTTP 503") || strings.Contains(r.Err, "HTTP 429")) {
			r.Why += " (source busy: run this source again in a few minutes, T5)"
		}
		return
	}
	for _, c := range r.Checks {
		if c.Level == Warn {
			why = append(why, c.Name+": "+c.Detail)
		}
	}
	if r.Deadline > 0 && r.Duration > r.Deadline {
		why = append(why, fmt.Sprintf("R2 cycle took %s, over its deadline %s", r.Duration.Round(time.Second), r.Deadline.Round(time.Second)))
	}
	miss := 0
	var first string
	for _, f := range r.Fields {
		if f.Status == Missing && !OptionalField(f.Doc) {
			if miss == 0 {
				first = f.Field
			}
			miss++
		}
	}
	if miss > 0 {
		why = append(why, fmt.Sprintf("F1 field check: %d MISSING (%s)", miss, first))
	}
	for _, s := range r.Steps {
		if s.Err != "" {
			why = append(why, "S1 step "+s.Name+" failed: "+s.Err)
		}
	}
	if len(why) == 0 {
		r.Status, r.Why = StatusOK, ""
		return
	}
	r.Status = StatusCheck
	r.Why = cut(why[0], 160)
	if len(why) > 1 {
		r.Why += fmt.Sprintf(" (+%d more)", len(why)-1)
	}
}

// OptionalField: a field whose absence is normal (an empty answer means
// none, text-only on some releases, often absent, or for a planned
// feature). It stays in the field check but does not make the source CHECK.
func OptionalField(doc string) bool {
	for _, w := range []string{"empty", "often absent", "may be text-only", "(planned"} {
		if strings.Contains(doc, w) {
			return true
		}
	}
	return false
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

// Finalize runs the site-day layer over finished reports: derived checks,
// cross checks, ids and the verdict of each.
func Finalize(reports []*Report) {
	for _, r := range reports {
		r.Checks = append(r.Checks, SiteDayChecks(r)...)
	}
	CrossChecks(reports)
	for _, r := range reports {
		AssignIDs(r)
		textModeFields(r)
		Summarize(r)
	}
}

// WriteSummary prints one line per source: OK, CHECK or FAILED and why.
func WriteSummary(w io.Writer, reports []*Report) {
	n := map[string]int{}
	for _, r := range reports {
		n[r.Status]++
	}
	fmt.Fprintf(w, "SANset probe: %d sources, %d OK, %d CHECK, %d FAILED. Each id (K4, A1...) is a step of docs/site-day.md.\n\n",
		len(reports), n[StatusOK], n[StatusCheck], n[StatusFailed])
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, r := range reports {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Status, r.Source, r.Instance, r.Why)
	}
	tw.Flush()
}

// WriteSummaryMarkdown prints the summary as a table.
func WriteSummaryMarkdown(w io.Writer, reports []*Report) {
	fmt.Fprintln(w, "| Result | Source | Instance | Why |")
	fmt.Fprintln(w, "|---|---|---|---|")
	for _, r := range reports {
		fmt.Fprintf(w, "| %s | %s | %s | %s |\n", r.Status, r.Source, r.Instance, cell(r.Why))
	}
	fmt.Fprintln(w)
}

// KupAnswerChecks: K1 size and compression, K2 the wait for the first byte,
// from the probe's steps and "<kind> answer" notes.
func KupAnswerChecks(r *Report) []Check {
	var out []Check
	for _, kind := range kuparashit.Kinds {
		v, ok := r.Notes[kind+" answer"]
		if !ok {
			continue
		}
		var size int64
		for _, s := range r.Steps {
			if strings.HasSuffix(s.Name, "("+kind+")") {
				size = s.Bytes
			}
		}
		fb, enc := time.Duration(0), ""
		if a, b, ok := strings.Cut(strings.TrimPrefix(v, "first byte after "), ", compression "); ok {
			fb, _ = time.ParseDuration(a)
			enc = b
		}
		lvl := OK
		d := humanBytes(size) + ", compression " + enc
		if enc == "none" && size > 50<<20 {
			lvl, d = Info, d+": not gzipped (the client asks for gzip; the server ignores it)"
		}
		out = append(out, idc("K1", kind+" download size", lvl, d))
		lvl, d = OK, "first byte after "+fb.String()+" (limit 5m)"
		if fb > 150*time.Second {
			lvl, d = Warn, d+": over half the limit; a slower day fails the download"
		}
		out = append(out, idc("K2", kind+" first byte", lvl, d))
	}
	return out
}

// KupFormChecks reads the raw items of the three downloads for the forms
// SANset assumes: K4 pwwns, K5 datastore devices, K6 eui devices on hosts,
// K7 vCenter spellings, K8 escaped VM names, K9 VMs without a host or with a
// datastore not in the ds download, K10 hosts without HBA WWNs.
func KupFormChecks(r *Report, dl map[string]*kuparashit.Download) {
	var out []Check
	defer func() { r.Checks = append(r.Checks, out...) }()
	if esx := dl[kuparashit.KindESX]; esx != nil {
		forms := map[string]int{}
		var bad []string
		hosts, withWWN, euiHosts, euiLUNs := 0, 0, 0, 0
		for _, items := range esx.Items {
			for _, raw := range items {
				hosts++
				var it map[string]json.RawMessage
				if json.Unmarshal(raw, &it) != nil {
					continue
				}
				ws := rawStrings(it["pwwns"])
				if len(ws) > 0 {
					withWWN++
				}
				for _, w := range ws {
					f := WWPNForm(w)
					forms[f]++
					if f == "unknown" && len(bad) < 3 {
						bad = append(bad, strconv.Quote(cut(w, 40)))
					}
				}
				n := 0
				for _, l := range rawStrings(it["luns"]) {
					if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "eui.") {
						n++
					}
				}
				if n > 0 {
					euiHosts++
					euiLUNs += n
				}
			}
		}
		d := formsText(forms)
		switch {
		case len(bad) > 0:
			out = append(out, idc("K4", "pwwn forms", Warn, d+": not read as a WWPN: "+strings.Join(bad, " ")))
		case len(forms) > 0:
			out = append(out, idc("K4", "pwwn forms", OK, d))
		}
		if hosts > 0 {
			lvl := OK
			d := fmt.Sprintf("%d of %d hosts", withWWN, hosts)
			if withWWN < hosts {
				lvl, d = Warn, d+": the others have no HBA WWN, so no SAN path (UCS or MDS FLOGI must name them)"
			}
			out = append(out, idc("K10", "hosts with HBA WWNs", lvl, d))
		}
		out = append(out, idc("K6", "eui devices on hosts", Info, fmt.Sprintf("%d hosts list %d eui.* devices (PowerFlex volumes and the size-0 SDC device; both handled)", euiHosts, euiLUNs)))
	}
	if ds := dl[kuparashit.KindDS]; ds != nil {
		forms := map[string]int{}
		pre := map[string]bool{}
		var bad []string
		for _, items := range ds.Items {
			for _, raw := range items {
				var it map[string]json.RawMessage
				if json.Unmarshal(raw, &it) != nil {
					continue
				}
				vs := rawStrings(it["naa"])
				f := DeviceForm(vs)
				forms[f]++
				if f == "unknown" && len(bad) < 3 {
					bad = append(bad, strconv.Quote(cut(strings.Join(vs, ","), 40)))
				}
				for _, v := range vs {
					v = strings.ToLower(strings.TrimSpace(v))
					if id, ok := strings.CutPrefix(v, "eui."); ok && len(id) >= 16 {
						pre[id[:16]] = true
					}
				}
			}
		}
		d := formsText(forms)
		if len(bad) > 0 {
			out = append(out, idc("K5", "datastore device forms", Warn, d+": taken as \"not on a SAN device\" (like NFS): "+strings.Join(bad, " ")+"; if these are SAN datastores, send the form back"))
		} else if len(forms) > 0 {
			out = append(out, idc("K5", "datastore device forms", OK, d))
		}
		if len(pre) > 0 {
			r.Note("eui prefixes", strings.Join(sortedKeys(pre), " "))
		}
	}
	// K7: one vCenter spelled differently across the downloads.
	spell := map[string]map[string]bool{}
	for _, d := range dl {
		if d == nil {
			continue
		}
		for vc := range d.Items {
			l := strings.ToLower(vc)
			if spell[l] == nil {
				spell[l] = map[string]bool{}
			}
			spell[l][vc] = true
		}
	}
	var diff []string
	for _, l := range sortedKeys(spell) {
		if len(spell[l]) > 1 {
			diff = append(diff, strings.Join(sortedKeys(spell[l]), "/"))
		}
	}
	if len(diff) > 0 {
		out = append(out, idc("K7", "vCenter spellings", Info, "spelled differently in the downloads: "+strings.Join(diff, ", ")+" (joined ignoring case)"))
	} else if len(spell) > 0 {
		out = append(out, idc("K7", "vCenter spellings", OK, "the same in esx, vm and ds"))
	}
	if vm := dl[kuparashit.KindVM]; vm != nil {
		dsNames := map[string]map[string]bool{}
		if ds := dl[kuparashit.KindDS]; ds != nil {
			for vc, items := range ds.Items {
				m := map[string]bool{}
				for name := range items {
					m[strings.ToLower(strings.TrimSpace(name))] = true // matched as the topology does
				}
				dsNames[strings.ToLower(vc)] = m
			}
		}
		escaped, slash, noHost, notInDS, total := 0, 0, 0, 0, 0
		var exEsc, exDS []string
		for vc, items := range vm.Items {
			known := dsNames[strings.ToLower(vc)]
			for name, raw := range items {
				total++
				l := strings.ToLower(name)
				if strings.Contains(l, "%2f") || strings.Contains(l, "%25") || strings.Contains(l, "%5c") {
					escaped++
					if len(exEsc) < 3 {
						exEsc = append(exEsc, name)
					}
				}
				if strings.Contains(name, "/") {
					slash++
				}
				var it map[string]json.RawMessage
				if json.Unmarshal(raw, &it) != nil {
					continue
				}
				if len(rawStrings(it["hostname"])) == 0 {
					noHost++
				}
				if known != nil {
					for _, d := range rawStrings(it["datastore"]) {
						if d != "" && !known[strings.ToLower(strings.TrimSpace(kuparashit.DSName(d)))] {
							notInDS++
							if len(exDS) < 3 {
								exDS = append(exDS, d)
							}
							break
						}
					}
				}
			}
		}
		if escaped > 0 {
			out = append(out, idc("K8", "escaped VM names", Warn, fmt.Sprintf("%d VM names hold %%2f/%%25/%%5c (e.g. %s), %d hold \"/\": open one in Aria; if Aria shows \"/\" those VMs get no numbers", escaped, strings.Join(exEsc, ", "), slash)))
		} else {
			out = append(out, idc("K8", "escaped VM names", OK, fmt.Sprintf("none (%d names hold \"/\")", slash)))
		}
		lvl, d := OK, fmt.Sprintf("%d of %d VMs have no host", noHost, total)
		if noHost > 0 {
			lvl = Info
			d += " (templates or powered off? no path for them)"
		}
		out = append(out, idc("K9", "VMs without a host", lvl, d))
		if known := len(dsNames); known > 0 {
			if notInDS > 0 {
				out = append(out, idc("K9", "VM datastores not in the ds download", Warn, fmt.Sprintf("%d VMs name a datastore the ds download does not have (a datastore cluster name?): %s", notInDS, strings.Join(exDS, ", "))))
			} else {
				out = append(out, idc("K9", "VM datastores not in the ds download", OK, "none"))
			}
		}
	}
}

// rawStrings reads a JSON string, number or list of them (also a joined
// "a, b" string) as strings.
func rawStrings(b json.RawMessage) []string {
	if len(b) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		var out []string
		for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' }) {
			if p = strings.TrimSpace(p); p != "" && !strings.EqualFold(p, "not found") {
				out = append(out, p)
			}
		}
		return out
	}
	var n json.Number
	if json.Unmarshal(b, &n) == nil {
		return []string{n.String()}
	}
	var l []json.RawMessage
	if json.Unmarshal(b, &l) == nil {
		var out []string
		for _, x := range l {
			out = append(out, rawStrings(x)...)
		}
		return out
	}
	return nil
}

// WWPNForm names how a WWPN is written: colons, dashes, plain hex, 0x,
// integer, fc.<node>:<port>, or unknown (not read as a WWPN).
func WWPNForm(s string) string {
	s = strings.TrimSpace(s)
	n := kuparashit.NormWWPN(s)
	if len(n) != 23 || strings.Count(n, ":") != 7 {
		return "unknown"
	}
	l := strings.ToLower(s)
	switch {
	case strings.HasPrefix(l, "fc."):
		return "fc.node:port"
	case strings.HasPrefix(l, "0x"):
		return "0x hex"
	case strings.Contains(s, ":"):
		return "colons"
	case strings.Contains(s, "-"):
		return "dashes"
	case strings.Contains(s, " "):
		return "spaces"
	case len(s) == 16:
		return "plain hex"
	}
	return "integer"
}

// DeviceForm names how a datastore's device is given: naa., eui., t10.,
// bare hex, none (NFS), several (extents), an NFS export or vSAN/vVol id
// (no device), or unknown: not a device and not plainly NFS or vSAN, which
// the parser also takes as "not on a SAN device".
func DeviceForm(vs []string) string {
	switch len(vs) {
	case 0:
		return "none (NFS)"
	case 1:
	default:
		return "several (extents)"
	}
	v := strings.ToLower(strings.TrimSpace(vs[0]))
	switch {
	case strings.HasPrefix(v, "naa.") && isHexStr(v[4:]):
		return "naa."
	case strings.HasPrefix(v, "eui.") && isHexStr(v[4:]):
		return "eui."
	case strings.HasPrefix(v, "t10."):
		return "t10."
	case isHexStr(strings.TrimPrefix(strings.NewReplacer(":", "", "-", "").Replace(v), "0x")):
		return "bare hex"
	case strings.HasPrefix(v, "vsan:") || strings.HasPrefix(v, "vvol:") || strings.HasPrefix(v, "ds:///vmfs/volumes/vsan"):
		return "vSAN/vVol id"
	case strings.Contains(v, ":/") || strings.HasPrefix(v, "nfs") || strings.HasPrefix(v, "/"):
		return "NFS export"
	}
	return "unknown"
}

func isHexStr(s string) bool {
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

func formsText(m map[string]int) string {
	type kv struct {
		k string
		n int
	}
	var l []kv
	for k, n := range m {
		l = append(l, kv{k, n})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].n > l[j].n || l[i].n == l[j].n && l[i].k < l[j].k })
	var parts []string
	for _, x := range l {
		parts = append(parts, fmt.Sprintf("%s %d", x.k, x.n))
	}
	return strings.Join(parts, ", ")
}
