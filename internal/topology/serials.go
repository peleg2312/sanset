package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	"github.com/peleg2312/sanset/internal/serial"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// knownPMaxSerials are the full PowerMax serials the build knows: the arrays
// Unisphere reports and the serial inside each PowerMax NAA any source gave.
func knownPMaxSerials(invs []*unisphere.Inventory, lunID map[string]int64) []string {
	set := map[string]bool{}
	for _, inv := range invs {
		for _, a := range inv.Arrays {
			if len(a.Array) == 12 {
				set[a.Array] = true
			}
		}
	}
	for naa := range lunID {
		if a, _, ok := pmaxFromNAA(naa); ok {
			set[a] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// resolveShortSerials gives the OpenShift PVs whose handle names the array
// by a short serial their NAA, from the one known array it ends. A serial
// that fits none or several is left unresolved and reported (no padding with
// zeros: that joins the PV to an array that does not exist).
func resolveShortSerials(w *writer, invs []*unisphere.Inventory, clusters []*ocp.Inventory, lunID map[string]int64) {
	var known []string
	for _, inv := range clusters {
		for i := range inv.PVs {
			pv := &inv.PVs[i]
			if pv.PMArray == "" {
				continue
			}
			if known == nil {
				known = knownPMaxSerials(invs, lunID)
			}
			var why string
			ocp.ResolveShort(pv, func(s string) string {
				full, r := serial.Resolve(s, known)
				if full == "" && why == "" {
					why = serial.Why(s, r)
				}
				return full
			})
			if why != "" {
				w.issue("serial_unresolved", inv.Cluster, inv.Cluster+"/"+pv.Name, fmt.Sprintf("OpenShift PV %s: %s", pv.Name, why))
			}
		}
	}
}

// PMaxSerials are the full PowerMax serials the snapshot knows: the arrays
// Unisphere lists (devices, ports) and the serial inside each PowerMax NAA a
// host reports (an array no Unisphere source reads still shows there).
func (s *Snapshot) PMaxSerials(ctx context.Context) []string {
	var out []string
	_ = s.each(ctx, `SELECT array FROM pmax_volumes UNION SELECT array FROM pmax_ports
UNION SELECT substr(naa, 13, 12) FROM luns WHERE naa LIKE 'naa.60000970%' AND length(naa) = 36`, func(rs *sql.Rows) error {
		var a string
		if rs.Scan(&a) == nil && len(a) == 12 {
			out = append(out, a)
		}
		return nil
	})
	return out
}
