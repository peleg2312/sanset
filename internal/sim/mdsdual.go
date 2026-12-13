package sim

// Both fabrics on one MDS switch (sansim -mds-dual mixed|all,
// docs/vsan-fabrics.md). Some sites run fabric A and fabric B as two VSANs of
// the same switch: VSAN 10 is fabric A, VSAN 20 fabric B. With MDSDual, the
// fabric A switch of a merged pair (mds-abNN) also serves what its fabric B
// twin (mds-bNN) would: the twin's ports move to modules 21+ (fc21/1, ...) in
// VSAN 20, with FCID domain id + half, its zoneset (VSAN 20) and its
// device-alias rows (array aliases get a "_b" suffix: one switch holds one
// device-alias database). The twin is not served. Its VSAN names say no
// fabric (PROD_10, PROD_20), so SANset must find the fabric itself: from the
// UCS FI side of the logins, or from the same VSAN on the switches that stay
// one fabric each.

import (
	"fmt"
	"regexp"
	"strings"
)

// DualSwitch: switch pair k (fabric A switch k, fabric B switch k + half)
// is one switch carrying both fabrics.
func (e *Estate) DualSwitch(k int) bool {
	half := e.Scale.Switches / 2
	if k < 0 || k >= half {
		return false
	}
	switch e.MDSDual {
	case "all":
		return true
	case "mixed":
		return k%3 == 1
	}
	return false
}

// SwitchServed: switch i answers (false for the B twin of a merged pair).
func (e *Estate) SwitchServed(i int) bool {
	half := e.Scale.Switches / 2
	return i < half || !e.DualSwitch(i-half)
}

var reFCPort = regexp.MustCompile(`^fc(\d+)/(\d+)$`)

// dualPortName moves a fabric B port to modules 21+ on the merged switch.
func dualPortName(p string) string {
	if m := reFCPort.FindStringSubmatch(p); m != nil {
		var mod int
		fmt.Sscan(m[1], &mod)
		return fmt.Sprintf("fc%d/%s", mod+20, m[2])
	}
	return p
}

// dualMerge gives merged switch k's ports (its own in VSAN 10, its twin's
// renamed in VSAN 20), zoneset (both VSANs) and device-alias database.
func (e *Estate) dualMerge(k int, own []swPort) ([]swPort, any, any) {
	half := e.Scale.Switches / 2
	twin := e.switchPorts(k + half)
	// Its own ports first, in their order (FCIDs and analytics flows go by
	// the index), then the twin's.
	ports := make([]swPort, 0, len(own)+len(twin))
	for _, p := range own {
		p.vsan = 10
		ports = append(ports, p)
	}
	for _, p := range twin {
		p.vsan, p.name = 20, dualPortName(p.name)
		ports = append(ports, p)
	}
	za := e.zoneset("A", 10)
	zb := renameDual(e.zoneset("B", 20))
	zs := map[string]any{"TABLE_zoneset": map[string]any{"ROW_zoneset": []any{
		dig(za.(map[string]any), "TABLE_zoneset", "ROW_zoneset"), dig(zb.(map[string]any), "TABLE_zoneset", "ROW_zoneset")}}}
	aa, _ := dig(e.deviceAliases("A").(map[string]any), "TABLE_device_alias_database", "ROW_device_alias_database").([]any)
	ab, _ := dig(renameDual(e.deviceAliases("B")).(map[string]any), "TABLE_device_alias_database", "ROW_device_alias_database").([]any)
	rows := append(append([]any{}, aa...), ab...)
	al := map[string]any{"TABLE_device_alias_database": map[string]any{"ROW_device_alias_database": rows}, "number_of_entries": len(rows)}
	return ports, zs, al
}

var reArrayAlias = regexp.MustCompile(`^(pmax\d+_fa\d+|ntap\d+_lif\d+)$`)

// renameDual gives fabric B's array device-aliases a "_b" suffix (one
// switch, one alias database) in an answer tree.
func renameDual(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = renameDual(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = renameDual(x)
		}
		return out
	case string:
		if reArrayAlias.MatchString(t) {
			return t + "_b"
		}
		if strings.HasPrefix(t, "ZS_FAB_") {
			return t
		}
	}
	return v
}
