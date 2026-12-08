package topology

import (
	"context"
	"database/sql"
)

// ONTAPVolumeUse is one ONTAP volume with who uses it, for the protection
// coverage list (docs/protection.md).
type ONTAPVolumeUse struct {
	Cluster, SVM, Name, Type string
	Bytes                    int64
	Cluster2                 string // the vSphere cluster that sees a LUN in it (first by name)
	OCP, Namespace           string // an OpenShift PV on it
}

// ONTAPVolumeUses lists every ONTAP volume Harvest reported.
func (s *Snapshot) ONTAPVolumeUses(ctx context.Context) ([]ONTAPVolumeUse, error) {
	var out []ONTAPVolumeUse
	err := s.each(ctx, `SELECT v.cluster, v.svm, v.name, COALESCE(v.type,''), COALESCE(v.size_bytes,0),
  COALESCE((SELECT min(l.cluster) FROM ontap_luns o JOIN luns l ON l.id = o.lun_id WHERE o.cluster = v.cluster AND o.svm = v.svm AND o.volume = v.name AND l.cluster != ''),''),
  COALESCE((SELECT p.cluster || char(31) || COALESCE(p.claim,'') FROM ocp_pvs p WHERE p.ontap_volume = v.name LIMIT 1),'')
FROM ontap_volumes v ORDER BY v.cluster, v.svm, v.name`, func(rs *sql.Rows) error {
		var u ONTAPVolumeUse
		var pv string
		if err := rs.Scan(&u.Cluster, &u.SVM, &u.Name, &u.Type, &u.Bytes, &u.Cluster2, &pv); err != nil {
			return err
		}
		if pv != "" {
			u.OCP, u.Namespace = splitPV(pv)
		}
		out = append(out, u)
		return nil
	})
	return out, err
}

// splitPV: "cluster\x1fnamespace/claim" -> cluster, namespace.
func splitPV(v string) (string, string) {
	for i := 0; i < len(v); i++ {
		if v[i] == 0x1f {
			c, claim := v[:i], v[i+1:]
			for j := 0; j < len(claim); j++ {
				if claim[j] == '/' {
					return c, claim[:j]
				}
			}
			return c, ""
		}
	}
	return v, ""
}

// PVBacking is one OpenShift PV and what is behind it.
type PVBacking struct {
	Cluster, PV, Claim, Namespace string
	Bytes                         int64
	Array                         string   // PowerMax array
	Groups                        []string // its storage groups
	PFSystem, PFVolume            string
	ONTAPVolume                   string // FlexVol name (Trident)
}

// PVBackings lists every PV that has a device or volume behind it.
func (s *Snapshot) PVBackings(ctx context.Context) ([]PVBacking, error) {
	var out []PVBacking
	err := s.each(ctx, `SELECT p.cluster, p.name, COALESCE(p.claim,''), `+pvNamespace+`, COALESCE(p.size_bytes,0),
  COALESCE((SELECT m.array FROM pmax_volumes m WHERE m.lun_id = p.lun_id LIMIT 1),''),
  COALESCE((SELECT group_concat(g.sg, char(31)) FROM pmax_volumes m JOIN pmax_vol_sgs g ON g.volume = m.id WHERE m.lun_id = p.lun_id),''),
  COALESCE((SELECT f.system || char(31) || f.name FROM pflex_volumes f WHERE f.id = p.pflex_volume),''),
  COALESCE(p.ontap_volume,'')
FROM ocp_pvs p WHERE p.lun_id IS NOT NULL OR p.pflex_volume IS NOT NULL OR p.ontap_volume IS NOT NULL`, func(rs *sql.Rows) error {
		var b PVBacking
		var sgs, pf string
		if err := rs.Scan(&b.Cluster, &b.PV, &b.Claim, &b.Namespace, &b.Bytes, &b.Array, &sgs, &pf, &b.ONTAPVolume); err != nil {
			return err
		}
		if sgs != "" {
			b.Groups = splitUS(sgs)
		}
		if pf != "" {
			p := splitUS(pf)
			b.PFSystem = p[0]
			if len(p) > 1 {
				b.PFVolume = p[1]
			}
		}
		out = append(out, b)
		return nil
	})
	return out, err
}

func splitUS(v string) []string {
	var out []string
	start := 0
	for i := 0; i < len(v); i++ {
		if v[i] == 0x1f {
			out = append(out, v[start:i])
			start = i + 1
		}
	}
	return append(out, v[start:])
}
