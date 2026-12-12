package api

import (
	"context"
	"net/http"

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
		if d == nil {
			d = []topology.VDiskRow{}
		}
		return vmDisksResp{Read: read, Disks: d}, err
	}))
}

type vmDisksResp struct {
	Read  bool // false: not read (needs a vCenter source)
	Disks []topology.VDiskRow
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
