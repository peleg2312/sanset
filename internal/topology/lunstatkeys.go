package topology

import (
	"context"
	"strings"
)

// LUNStatKey says where a LUN's own numbers are in the metrics store
// (docs/per-lun.md): a NetApp LUN (Harvest lun_*, by cluster, SVM, volume
// and LUN), a PowerFlex volume (by system and volume) or a PowerMax device
// (by array and device id; its storage group too, for when the device has
// no numbers of its own). Names repeat across clusters, systems and arrays,
// so every key carries its cluster, system or array.
type LUNStatKey struct {
	NAA      string
	Platform string // netapp | powerflex | powermax | vast | ""
	// NetApp
	Cluster, SVM, Volume, LUN string
	// PowerFlex: System and PFVolume; VAST: System (the cluster) and
	// PFVolume (the volume name); PowerMax: Array, Device and Group.
	System, PFVolume     string
	Array, Device, Group string
}

// LUNStatKeys returns the metric keys of the given LUNs (unknown NAAs are
// left out). At most a few hundred NAAs per call (one page of a list).
func (s *Snapshot) LUNStatKeys(ctx context.Context, naas []string) (map[string]LUNStatKey, error) {
	out := map[string]LUNStatKey{}
	if len(naas) == 0 {
		return out, nil
	}
	vastCol := "''"
	if s.hasTable(ctx, "vast_volumes") {
		vastCol = "COALESCE((SELECT x.cluster || char(9) || x.name FROM vast_volumes x WHERE x.lun_id = l.id ORDER BY x.id LIMIT 1), '')"
	}
	in := make([]any, len(naas))
	for i, n := range naas {
		in[i] = n
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.naa,
  COALESCE((SELECT o.cluster || char(9) || o.svm || char(9) || o.volume || char(9) || o.name FROM ontap_luns o WHERE o.lun_id = l.id ORDER BY o.id LIMIT 1), ''),
  COALESCE((SELECT f.system || char(9) || f.name FROM pflex_volumes f WHERE f.lun_id = l.id ORDER BY f.id LIMIT 1), ''),
  COALESCE((SELECT m.array || char(9) || m.dev_id FROM pmax_volumes m WHERE m.lun_id = l.id ORDER BY m.array = l.pm_array DESC, m.id LIMIT 1), ''),
  l.pm_array, l.pm_group, `+vastCol+`
FROM luns l WHERE l.naa IN (?`+strings.Repeat(",?", len(naas)-1)+")", in...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k LUNStatKey
		var na, pf, pm, pmArray, vs string
		if err := rows.Scan(&k.NAA, &na, &pf, &pm, &pmArray, &k.Group, &vs); err != nil {
			return nil, err
		}
		switch {
		case pm != "":
			k.Platform = "powermax"
			// The device on the array of the group the list shows (an SRDF
			// or migration twin shares the NAA).
			k.Array, k.Device, _ = strings.Cut(pm, "\t")
			if pmArray != "" && pmArray != k.Array {
				k.Group = ""
			}
		case na != "":
			if f := strings.Split(na, "\t"); len(f) == 4 {
				k.Platform, k.Cluster, k.SVM, k.Volume, k.LUN = "netapp", f[0], f[1], f[2], f[3]
			}
		case pf != "":
			k.Platform = "powerflex"
			k.System, k.PFVolume, _ = strings.Cut(pf, "\t")
		case vs != "":
			k.Platform = "vast"
			k.System, k.PFVolume, _ = strings.Cut(vs, "\t")
		}
		out[k.NAA] = k
	}
	return out, rows.Err()
}
