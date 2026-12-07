package demo

import "fmt"

// SRDFInfo is one storage group's SRDF pair state for the replication page.
type SRDFInfo struct {
	Array, SG, Remote string
	Group             int
	Label, Mode       string
	State             string
	Lag               float64 // SRDF/A lag, seconds (0 = synchronous)
	Tracks            float64 // invalid tracks owed to the remote side
}

// MirrorInfo is one SnapMirror relationship as Harvest reports it.
type MirrorInfo struct {
	Cluster, ID              string
	SrcSVM, SrcVol           string
	DstSVM, DstVol           string
	Schedule, Policy, Status string
	Healthy                  bool
	Reason                   string
	Lag                      float64 // seconds
	Bytes                    float64 // last transfer size
}

// PMaxSnap is a PowerMax storage group's SnapVX snapshot count.
type PMaxSnap struct {
	Array, SG string
	Count     float64
}

// replication plants the replication page's cases:
//
//	SG_ORA_PROD, SG_ORA_RAC, SG_SAP_PRD, SG_HANA_PRD   SRDF/S Synchronized        -> fine
//	SG_SQL_PRD, SG_WEB_PRD                             SRDF/A Consistent, 30 s    -> fine
//	SG_EXCH_02, SG_EXCH_02_RDM                         RDF group 30 Suspended     -> critical
//	SG_VDI_A                                           SRDF/A, lag 4 minutes      -> warning
//	ntap-02 vol_ora_dr_mirror                          hourly, lag 3.2 h          -> warning (over 2x schedule)
//	ntap-02 vol_exch_dr                                unhealthy (transfer failed)-> critical
//	SG_GEN                                             248 SnapVX snapshots       -> critical sprawl
//	ntap-02 vol_ora_arch_rsv                           310 snapshots              -> warning sprawl
func (e *Estate) replication() {
	remote := func(a string) string {
		if len(e.Arrays) == 0 {
			return ""
		}
		// The DR site's arrays: the last ones, unused by the clusters.
		return e.Arrays[len(e.Arrays)-1-int(h32(a)%3)]
	}
	has := map[string]string{}
	for _, g := range e.Groups {
		has[g.Name] = g.Array
	}
	pair := func(sg string, group int, label, mode, state string, lag, tracks float64) {
		a, ok := has[sg]
		if !ok {
			return
		}
		e.SRDF = append(e.SRDF, SRDFInfo{Array: a, SG: sg, Remote: remote(a), Group: group, Label: label, Mode: mode, State: state, Lag: lag, Tracks: tracks})
	}
	for _, sg := range []string{"SG_ORA_PROD", "SG_ORA_RAC", "SG_SAP_PRD", "SG_HANA_PRD"} {
		pair(sg, 10, "PROD_SYNC", "Synchronous", "Synchronized", 0, 0)
	}
	pair("SG_SQL_PRD", 20, "DR_ASYNC", "Asynchronous", "Consistent", 30, 0)
	pair("SG_WEB_PRD", 20, "DR_ASYNC", "Asynchronous", "Consistent", 28, 0)
	pair("SG_EXCH_02", 30, "EXCH_DR", "Asynchronous", "Suspended", 0, 1_284_096)
	pair("SG_EXCH_02_RDM", 30, "EXCH_DR", "Asynchronous", "Suspended", 0, 402_112)
	pair("SG_VDI_A", 40, "VDI_DR", "Asynchronous", "Consistent", 240, 0)

	e.Mirrors = []MirrorInfo{
		{Cluster: "ntap-02", ID: "a1f0c2d4-0001", SrcSVM: "svm_app", SrcVol: "vol_ora_prod", DstSVM: "svm_app", DstVol: "vol_ora_dr_mirror",
			Schedule: "hourly", Policy: "async_mirror", Status: "idle", Healthy: true, Lag: 3.2 * 3600, Bytes: 48 << 30},
		{Cluster: "ntap-02", ID: "a1f0c2d4-0002", SrcSVM: "svm_app", SrcVol: "vol_exch_db", DstSVM: "svm_dr", DstVol: "vol_exch_dr",
			Schedule: "15min", Policy: "async_mirror", Status: "idle", Healthy: false, Reason: "Transfer failed: destination volume is out of space", Lag: 2.1 * 3600, Bytes: 0},
	}
	for i := 1; i <= 6; i++ {
		sched, lag := "hourly", 1800+600*frac(fmt.Sprint("sm", i))
		if i%3 == 0 {
			sched, lag = "5min", 200+100*frac(fmt.Sprint("sm", i))
		}
		e.Mirrors = append(e.Mirrors, MirrorInfo{Cluster: "ntap-02", ID: fmt.Sprintf("b2e1d3c5-%04d", i), SrcSVM: "svm_app", SrcVol: fmt.Sprintf("vol_esx_ds%02d", i),
			DstSVM: "svm_dr", DstVol: fmt.Sprintf("vol_esx_ds%02d_dr", i), Schedule: sched, Policy: "async_mirror", Status: "idle", Healthy: true, Lag: lag,
			Bytes: float64(int64(2+h32(fmt.Sprint("smb", i))%20) << 30)})
	}

	for _, g := range e.Groups {
		n := float64(h32(g.Array+g.Name+"snap") % 12)
		if g.Name == "SG_GEN" {
			n = 248
		}
		e.PMaxSnaps = append(e.PMaxSnaps, PMaxSnap{Array: g.Array, SG: g.Name, Count: n})
	}
	for i := range e.NAVols {
		v := &e.NAVols[i]
		v.SnapCount = float64(6 + h32(v.Volume+"sc")%40)
		if v.Volume == "vol_ora_arch_rsv" {
			v.SnapCount = 310
		}
	}
}

// replSeries answers the replication page's queries.
func (m *Metrics) replSeries(name string) ([]gen, bool) {
	e := m.E
	var out []gen
	add := func(l map[string]string, v float64) {
		out = append(out, gen{labels: l, f: func(float64) float64 { return v }})
	}
	switch name {
	case "sanset_powermax_srdf_state", "sanset_powermax_srdf_invalid_tracks":
		for _, s := range e.SRDF {
			l := map[string]string{"array": s.Array, "sg": s.SG, "rdf_group": fmt.Sprint(s.Group)}
			if name == "sanset_powermax_srdf_invalid_tracks" {
				add(l, s.Tracks)
				continue
			}
			l["remote_array"], l["mode"], l["state"], l["states"], l["rdf_type"] = s.Remote, s.Mode, s.State, s.State, "R1"
			add(l, 1)
		}
	case "sanset_powermax_rdf_group_devices":
		seen := map[string]bool{}
		for _, s := range e.SRDF {
			k := s.Array + fmt.Sprint(s.Group)
			if seen[k] {
				continue
			}
			seen[k] = true
			add(map[string]string{"array": s.Array, "rdf_group": fmt.Sprint(s.Group), "label": s.Label, "remote_array": s.Remote, "mode": s.Mode}, 24)
		}
	case "sanset_powermax_srdf_lag_seconds":
		seen := map[string]bool{}
		for _, s := range e.SRDF {
			k := s.Array + fmt.Sprint(s.Group)
			if s.Lag == 0 || seen[k] {
				continue
			}
			seen[k] = true
			s := s
			out = append(out, gen{labels: map[string]string{"array": s.Array, "rdf_group": fmt.Sprint(s.Group)}, f: func(t float64) float64 {
				return s.Lag * (0.9 + 0.2*frac(fmt.Sprint(s.SG, int(t)/300)))
			}})
		}
	case "sanset_powermax_sg_snapshots":
		for _, s := range e.PMaxSnaps {
			add(map[string]string{"array": s.Array, "sg": s.SG}, s.Count)
		}
	case "snapmirror_labels", "snapmirror_lag_time", "snapmirror_last_transfer_end_timestamp", "snapmirror_last_transfer_size":
		now := m.now()
		for _, r := range e.Mirrors {
			l := map[string]string{"cluster": r.Cluster, "relationship_id": r.ID}
			switch name {
			case "snapmirror_labels":
				l["source_vserver"], l["source_volume"], l["destination_vserver"], l["destination_volume"] = r.SrcSVM, r.SrcVol, r.DstSVM, r.DstVol
				l["schedule"], l["policy_type"], l["relationship_status"] = r.Schedule, r.Policy, r.Status
				l["healthy"], l["unhealthy_reason"] = fmt.Sprint(r.Healthy), r.Reason
				add(l, 1)
			case "snapmirror_lag_time":
				add(l, r.Lag)
			case "snapmirror_last_transfer_end_timestamp":
				add(l, now-r.Lag)
			default:
				add(l, r.Bytes)
			}
		}
	default:
		return nil, false
	}
	return out, true
}
