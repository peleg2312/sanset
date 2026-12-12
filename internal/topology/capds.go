package topology

import (
	"context"
	"database/sql"
)

// CapDatastore is one datastore for the capacity search: its size (from the
// kuparashit export), the device it sits on and what that device holds on the
// array. vSphere free space is not in the export, so "written" is the array's
// number for the head device (thin space actually held).
type CapDatastore struct {
	VC, Name, Cluster string // Cluster: datastore cluster ("" = none)
	Size              int64
	NAA               string
	NotSAN            string // NFS export or vSAN id instead of a device
	VMs               int
	Platform          string // powermax | powerflex | netapp | "" (not known)
	Array             string // PowerMax serial, PowerFlex system or ONTAP cluster
	Alloc             *int64 // written on the array (PowerMax, PowerFlex); nil = not reported
	// NetApp: the LUN, for its lun_size_used series.
	SVM, Volume, LUN string
	// Space: free, uncommitted and VMFS facts as vSphere reports them; nil = not read (vsphere.go).
	Space *DSSpace
}

// CapDatastores lists every datastore with its backing device. One query, no cache:
// the API keeps the answer per snapshot.
func (s *Snapshot) CapDatastores(ctx context.Context) ([]CapDatastore, error) {
	var out []CapDatastore
	err := s.each(ctx, `SELECT c.name, d.name, COALESCE(d.ds_cluster,''), COALESCE(d.size_bytes,0), COALESCE(d.naa,''), d.not_san,
  (SELECT count(*) FROM vm_datastores vd WHERE vd.ds_id = d.id),
  (SELECT pv.array FROM pmax_volumes pv WHERE pv.lun_id = l.id LIMIT 1),
  (SELECT pv.alloc_bytes FROM pmax_volumes pv WHERE pv.lun_id = l.id LIMIT 1),
  (SELECT fv.system FROM pflex_volumes fv WHERE fv.lun_id = l.id LIMIT 1),
  (SELECT fv.alloc_bytes FROM pflex_volumes fv WHERE fv.lun_id = l.id LIMIT 1),
  (SELECT ol.cluster || char(0) || ol.svm || char(0) || ol.volume || char(0) || ol.name FROM ontap_luns ol WHERE ol.lun_id = l.id LIMIT 1)
FROM datastores d JOIN vcenters c ON c.id = d.vc_id LEFT JOIN luns l ON l.naa = d.naa`, func(rs *sql.Rows) error {
		var d CapDatastore
		var pmArr, pfSys, na sql.NullString
		var pmAlloc, pfAlloc sql.NullInt64
		if err := rs.Scan(&d.VC, &d.Name, &d.Cluster, &d.Size, &d.NAA, &d.NotSAN, &d.VMs, &pmArr, &pmAlloc, &pfSys, &pfAlloc, &na); err != nil {
			return err
		}
		switch {
		case pmArr.Valid:
			d.Platform, d.Array = "powermax", pmArr.String
			if pmAlloc.Valid {
				d.Alloc = &pmAlloc.Int64
			}
		case pfSys.Valid:
			d.Platform, d.Array = "powerflex", pfSys.String
			if pfAlloc.Valid {
				d.Alloc = &pfAlloc.Int64
			}
		case na.Valid:
			p := splitNUL(na.String)
			if len(p) == 4 {
				d.Platform, d.Array, d.SVM, d.Volume, d.LUN = "netapp", p[0], p[1], p[2], p[3]
			}
		}
		out = append(out, d)
		return nil
	})
	if err == nil {
		err = s.addDSSpace(ctx, out)
	}
	return out, err
}

func splitNUL(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
