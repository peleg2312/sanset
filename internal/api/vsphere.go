package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// vSphere facts (docs/vsphere-facts.md): a VM's virtual disks (scsiX:Y,
// thin/thick, RDM mode, sharing) for the VM page's Disks tab, and the ESXi
// release of the hosts on the Hosts list. All from the topology: no source
// is asked.

func (s *Server) vsphereRoutes(mux *http.ServeMux) {
	// GET /api/vsphere/vm-disks?vc=&vm=: Read false when the vCenter's export has no disk facts (kuparashit only).
	mux.HandleFunc("GET /api/vsphere/vm-disks", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		q := r.URL.Query()
		if q.Get("vc") == "" || q.Get("vm") == "" {
			return nil, objBad("vc and vm are required")
		}
		d, read, err := t.VMDisks(r.Context(), q.Get("vc"), q.Get("vm"))
		if err != nil {
			return nil, err
		}
		return vmDisksResp{Read: read, Disks: s.withDiskLimits(r.Context(), q.Get("vc"), q.Get("vm"), d)}, nil
	}))
}

type vmDisksResp struct {
	Read  bool // false: not read (needs a vCenter source)
	Disks []vmDisk
}

// vmDisk is one virtual disk with its IOPS limit (vCenter's Limit - IOPs,
// sanset_vm_disk_iops_limit; nil: unlimited or not read).
type vmDisk struct {
	topology.VDiskRow
	IOPSLimit *float64 `json:",omitempty"`
}

// withDiskLimits adds each disk's IOPS limit, from the series the VM's
// diagnosis reads. A disk the limit series names that the inventory does
// not list yet (added since the last sync) is listed too, so the disk a
// limit is on is always on the page.
func (s *Server) withDiskLimits(ctx context.Context, vc, vm string, disks []topology.VDiskRow) []vmDisk {
	out := make([]vmDisk, 0, len(disks))
	for _, d := range disks {
		out = append(out, vmDisk{VDiskRow: d})
	}
	if s.Metrics == nil {
		return out
	}
	lims, err := s.instant(ctx, `min by (disk) (last_over_time(sanset_vm_disk_iops_limit{vc=`+pql(vc)+`,vm=`+pql(vm)+`,disk!=""}[1h]))`, func(l map[string]string) string { return l["disk"] })
	if err != nil {
		return out
	}
	return mergeDiskLimits(out, lims)
}

// mergeDiskLimits sets each disk's limit (a limit of 0 or less is none) and
// appends the disks only the limits name, by unit. Pure, for tests.
func mergeDiskLimits(out []vmDisk, lims map[string]float64) []vmDisk {
	for unit, v := range lims {
		if v <= 0 || unit == "" {
			continue
		}
		v := v
		i := slices.IndexFunc(out, func(d vmDisk) bool { return d.Unit == unit })
		if i < 0 {
			out = append(out, vmDisk{VDiskRow: topology.VDiskRow{Unit: unit}})
			i = len(out) - 1
		}
		out[i].IOPSLimit = &v
	}
	slices.SortStableFunc(out, func(a, b vmDisk) int { return cmpUnit(a.Unit, b.Unit) })
	return out
}

// cmpUnit orders "scsi0:2" before "scsi0:10" and "scsi1:0".
func cmpUnit(a, b string) int {
	ac, au, _ := strings.Cut(a, ":")
	bc, bu, _ := strings.Cut(b, ":")
	if c := cmp.Compare(len(ac), len(bc)); ac != bc && c != 0 {
		return c
	}
	if c := strings.Compare(ac, bc); c != 0 {
		return c
	}
	if c := cmp.Compare(len(au), len(bu)); c != 0 {
		return c
	}
	return strings.Compare(au, bu)
}

// addHostReleases sets each listed host's ESXi release (one query per page).
func addHostReleases(ctx context.Context, t *topology.Snapshot, rows []topology.HostListRow) {
	keys := make([][2]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, [2]string{r.VC, r.Name})
	}
	m, err := t.HostReleases(ctx, keys)
	if err != nil {
		return
	}
	for i := range rows {
		if x, ok := m[rows[i].VC+"/"+rows[i].Name]; ok {
			rows[i].ESXi = &x
		}
	}
}
