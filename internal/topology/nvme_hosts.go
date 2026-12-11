package topology

import (
	"context"
	"database/sql"
	"sort"
	"strings"
)

// NVMeHost is one ESXi host whose NVMe namespaces are not redundant: a
// namespace with one usable controller (or none) is one failure from loss
// (docs/nvme-paths.md, the NVMe page's "Hosts without NVMe redundancy").
type NVMeHost struct {
	VC, Host, Cluster string
	Namespaces        int // NVMe namespaces the host sees
	OneCtrl           int // namespaces on one usable controller only
	NoCtrl            int // namespaces with no usable controller
	// Lost: namespaces that had a second controller and lost it (an
	// inaccessible path); the rest were set up with one controller.
	Lost int
	// LostTargets: the target addresses whose controllers are inaccessible.
	LostTargets []string
	Transports  []string
}

// NVMeHosts lists the hosts with a namespace on fewer than two usable
// controllers, worst first (no controller, then most namespaces hit).
func (s *Snapshot) NVMeHosts(ctx context.Context) ([]NVMeHost, error) {
	out := []NVMeHost{}
	if !s.hasTable(ctx, "nvme_paths") {
		return out, nil
	}
	type nsKey struct{ host, lun int64 }
	type nsAgg struct{ ctrls, usable int }
	type hostAgg struct {
		vc, name, cluster string
		ns                map[int64]*nsAgg
		lost              map[string]bool
		tr                map[string]bool
	}
	hosts := map[int64]*hostAgg{}
	err := s.each(ctx, `SELECT p.host_id, p.lun_id, c.name, h.name, COALESCE(h.cluster,''), p.ana, COALESCE(k.address,''), COALESCE(k.transport,'')
FROM nvme_paths p JOIN nvme_ctrls k ON k.host_id = p.host_id AND k.idx = p.idx JOIN hosts h ON h.id = p.host_id JOIN vcenters c ON c.id = h.vc_id`,
		func(rs *sql.Rows) error {
			var hid, lun int64
			var vc, name, cl, ana, addr, tr string
			if err := rs.Scan(&hid, &lun, &vc, &name, &cl, &ana, &addr, &tr); err != nil {
				return err
			}
			h := hosts[hid]
			if h == nil {
				h = &hostAgg{vc: vc, name: name, cluster: cl, ns: map[int64]*nsAgg{}, lost: map[string]bool{}, tr: map[string]bool{}}
				hosts[hid] = h
			}
			n := h.ns[lun]
			if n == nil {
				n = &nsAgg{}
				h.ns[lun] = n
			}
			n.ctrls++
			if ana == "inaccessible" || ana == "persistent-loss" {
				if addr != "" {
					h.lost[addr] = true
				}
			} else {
				n.usable++
			}
			if tr != "" {
				h.tr[tr] = true
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		x := NVMeHost{VC: h.vc, Host: h.name, Cluster: h.cluster, Namespaces: len(h.ns)}
		for _, n := range h.ns {
			switch {
			case n.usable == 0:
				x.NoCtrl++
			case n.usable == 1:
				x.OneCtrl++
			default:
				continue
			}
			if n.ctrls > n.usable {
				x.Lost++
			}
		}
		if x.OneCtrl+x.NoCtrl == 0 {
			continue
		}
		for a := range h.lost {
			x.LostTargets = append(x.LostTargets, a)
		}
		sort.Strings(x.LostTargets)
		for t := range h.tr {
			x.Transports = append(x.Transports, t)
		}
		sort.Strings(x.Transports)
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.NoCtrl != b.NoCtrl {
			return a.NoCtrl > b.NoCtrl
		}
		if a.OneCtrl+a.NoCtrl != b.OneCtrl+b.NoCtrl {
			return a.OneCtrl+a.NoCtrl > b.OneCtrl+b.NoCtrl
		}
		return strings.ToLower(a.VC+"/"+a.Host) < strings.ToLower(b.VC+"/"+b.Host)
	})
	return out, nil
}
