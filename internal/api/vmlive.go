package api

import (
	"context"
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
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if r.URL.Query().Get("check") != "" {
		q.Set("check", "1")
		var out VMLive
		if err := s.collectorGet(ctx, "/ondemand/vcenter/vm", q, &out); err != nil {
			writeJSON(w, VMLive{}) // no collector or no vcenter source: no panel
			return
		}
		writeJSON(w, out)
		return
	}
	var lv vcenter.LiveVM
	if err := s.collectorGet(ctx, "/ondemand/vcenter/vm", q, &lv); err != nil {
		writeLiveErr(w, err)
		return
	}
	writeJSON(w, VMLive{Covered: true, Source: lv.Source, LiveVM: &lv})
}
