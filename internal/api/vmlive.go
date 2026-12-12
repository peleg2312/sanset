package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// VMLive is one VM's last 5 minutes at 20-second resolution, read live
// from its vCenter (a vcenter source) by the active collector. With
// ?check=1 only Covered is set: whether a vcenter source has the VM (no
// call to vCenter), so the VM page shows the panel only where it works.
type VMLive struct {
	Covered bool
	Source  string
	*vcenter.LiveVM
}

func (s *Server) vmLive(w http.ResponseWriter, r *http.Request) {
	q := url.Values{"vc": {r.PathValue("vc")}, "vm": {r.PathValue("name")}}
	if r.URL.Query().Get("window") == "1h" { // the VM chart's 1 h view at 20 s
		q.Set("window", "1h")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// Covered first (no call to vCenter): a VM no vcenter source has is a
	// 404, not a failed read.
	var cov VMLive
	cq := url.Values{"vc": q["vc"], "vm": q["vm"], "check": {"1"}}
	if err := s.collectorGet(ctx, "/ondemand/vcenter/vm", cq, &cov); err != nil {
		cov = VMLive{} // no collector or an older one: no panel
	}
	if r.URL.Query().Get("check") != "" {
		writeJSON(w, cov)
		return
	}
	if !cov.Covered {
		writeErr(w, http.StatusNotFound, errors.New("no vcenter source reads this VM"))
		return
	}
	var lv vcenter.LiveVM
	if err := s.collectorGet(ctx, "/ondemand/vcenter/vm", q, &lv); err != nil {
		writeLiveErr(w, err)
		return
	}
	writeJSON(w, VMLive{Covered: true, Source: lv.Source, LiveVM: &lv})
}
