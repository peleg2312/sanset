package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
)

// The topology half of the Reclaim page's "No I/O for 30 days" list: what
// each storage object holds and who uses it. The API decides which objects
// are idle from the metrics and asks here only about those.

// PmaxGroup is one PowerMax storage group and its devices.
type PmaxGroup struct {
	Array, Name string
	Vols        []int64 // pmax_volumes ids
	Bytes       int64   // the sum of its device sizes
	NAA         string  // the device's NAA when the group has one device
	DevID       string  // its device id, likewise
}

// PmaxGroups lists every storage group with devices, by array + "/" + group.
func (s *Snapshot) PmaxGroups(ctx context.Context) (map[string]*PmaxGroup, error) {
	out := map[string]*PmaxGroup{}
	err := s.each(ctx, `SELECT v.array, g.sg, v.id, COALESCE(v.size_bytes,0), COALESCE(v.naa,''), v.dev_id
FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume`, func(rs *sql.Rows) error {
		var array, sg, naa, dev string
		var id, size int64
		if err := rs.Scan(&array, &sg, &id, &size, &naa, &dev); err != nil {
			return err
		}
		k := array + "/" + sg
		g := out[k]
		if g == nil {
			g = &PmaxGroup{Array: array, Name: sg}
			out[k] = g
		}
		g.Vols = append(g.Vols, id)
		g.Bytes += size
		if len(g.Vols) == 1 {
			g.NAA, g.DevID = naa, dev
		} else {
			g.NAA, g.DevID = "", ""
		}
		return nil
	})
	return out, err
}

// PflexVol is one PowerFlex volume.
type PflexVol struct {
	ID                  int64 // pflex_volumes id
	System, Name, VolID string
	Pool                string
	Bytes               int64
	Snapshot            bool
	NAA                 string // the device ESXi sees, when it does
	SDCs                int
}

// PflexVols lists every PowerFlex volume by system + "/" + name.
func (s *Snapshot) PflexVols(ctx context.Context) (map[string]*PflexVol, error) {
	out := map[string]*PflexVol{}
	err := s.each(ctx, `SELECT p.id, p.system, p.name, p.vol_id, COALESCE(p.pool,''), COALESCE(p.size_bytes,0), p.snapshot, COALESCE(l.naa,''), p.sdc_count
FROM pflex_volumes p LEFT JOIN luns l ON l.id = p.lun_id`, func(rs *sql.Rows) error {
		var v PflexVol
		if err := rs.Scan(&v.ID, &v.System, &v.Name, &v.VolID, &v.Pool, &v.Bytes, &v.Snapshot, &v.NAA, &v.SDCs); err != nil {
			return err
		}
		out[v.System+"/"+v.Name] = &v
		return nil
	})
	return out, err
}

// Use is who uses a set of devices, as far as SANset can see.
type Use struct {
	Hosts, VMs int
	Clusters   []string // vSphere compute clusters whose hosts see them
	VMNames    []string // vc/vm, at most useExamples
	Datastores []string // at most useExamples
	PVs        []string // OpenShift cluster/namespace/claim (or PV name), at most useExamples
	PVCount    int
	OCP        string // the first PV's OpenShift cluster and namespace
	Namespace  string
	OtherSDCs  int // PowerFlex SDCs that are not ESXi hosts
}

const useExamples = 3

// UseRefs names the devices to look up: PowerMax device ids (pmax_volumes),
// PowerFlex volume ids (pflex_volumes), NAAs (any platform) and ONTAP volume
// names that Trident PVs sit on.
type UseRefs struct {
	PmaxVols, PflexVols []int64
	NAAs, ONTAPVolumes  []string
}

// UseOf sums who uses the devices. A handful of indexed queries; meant for
// the few objects a list shows, not for every device in the estate.
func (s *Snapshot) UseOf(ctx context.Context, r UseRefs) (Use, error) {
	var u Use
	js := func(v any) string {
		if b, err := json.Marshal(v); err == nil && string(b) != "null" {
			return string(b)
		}
		return "[]"
	}
	pm, pf, naas, onv := js(r.PmaxVols), js(r.PflexVols), js(r.NAAs), js(r.ONTAPVolumes)
	// The LUN ids hosts see, from every kind of reference.
	luns := `(SELECT lun_id FROM pmax_volumes WHERE id IN (SELECT value FROM json_each(?1)) AND lun_id IS NOT NULL
 UNION SELECT lun_id FROM pflex_volumes WHERE id IN (SELECT value FROM json_each(?2)) AND lun_id IS NOT NULL
 UNION SELECT id FROM luns WHERE naa IN (SELECT value FROM json_each(?3)))`
	args := []any{pm, pf, naas, onv}
	// Every statement binds all four: the browser demo's SQLite driver
	// refuses arguments a statement does not use.
	const with = "WITH _args AS (SELECT ?1, ?2, ?3, ?4) "
	q := func(sql string, dst ...any) error {
		return s.db.QueryRowContext(ctx, with+sql, args...).Scan(dst...)
	}
	if err := q(`SELECT (SELECT count(DISTINCT host_id) FROM host_luns WHERE lun_id IN `+luns+`),
 (SELECT count(DISTINCT vm_id) FROM vm_paths WHERE lun_id IN `+luns+`),
 (SELECT count(*) FROM pflex_maps WHERE volume IN (SELECT value FROM json_each(?2)) AND COALESCE(os,'') NOT LIKE 'esx%'),
 (SELECT count(*) FROM ocp_pvs WHERE lun_id IN `+luns+` OR pflex_volume IN (SELECT value FROM json_each(?2))
   OR ontap_volume IN (SELECT value FROM json_each(?4)))`, &u.Hosts, &u.VMs, &u.OtherSDCs, &u.PVCount); err != nil {
		return u, err
	}
	var err error
	list := func(dst *[]string, sql string) {
		if err != nil {
			return
		}
		*dst, err = s.strings(ctx, with+sql, args...)
	}
	if u.Hosts > 0 {
		list(&u.Clusters, `SELECT DISTINCT h.cluster FROM host_luns hl JOIN hosts h ON h.id = hl.host_id
WHERE hl.lun_id IN `+luns+` AND COALESCE(h.cluster,'') != '' ORDER BY h.cluster`)
	}
	if u.VMs > 0 {
		list(&u.VMNames, `SELECT DISTINCT c.name || '/' || v.name FROM vm_paths p JOIN vms v ON v.id = p.vm_id JOIN vcenters c ON c.id = v.vc_id
WHERE p.lun_id IN `+luns+` ORDER BY v.name LIMIT `+itoa(useExamples))
	}
	list(&u.Datastores, `SELECT DISTINCT d.name FROM ds_devices dd JOIN datastores d ON d.id = dd.ds_id JOIN luns l ON l.naa = dd.naa WHERE l.id IN `+luns+` ORDER BY d.name LIMIT `+itoa(useExamples))
	if u.PVCount > 0 {
		list(&u.PVs, `SELECT cluster || '/' || COALESCE(NULLIF(claim,''), name) FROM ocp_pvs
WHERE lun_id IN `+luns+` OR pflex_volume IN (SELECT value FROM json_each(?2)) OR ontap_volume IN (SELECT value FROM json_each(?4))
ORDER BY cluster, claim, name LIMIT `+itoa(useExamples))
	}
	if err != nil {
		return u, err
	}
	if len(u.PVs) > 0 {
		c, rest, _ := strings.Cut(u.PVs[0], "/")
		u.OCP = c
		if ns, _, ok := strings.Cut(rest, "/"); ok {
			u.Namespace = ns
		}
	}
	return u, nil
}

func itoa(n int) string { return strconv.Itoa(n) }
