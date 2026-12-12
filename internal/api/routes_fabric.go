package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Fabric pages (switches, health, congestion, optics, replication, impact).
// Routes live by area so parallel work on different pages does not edit one list (docs/dev-areas.md).
func (s *Server) fabricRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/fabric/health", s.fabricHealth)
	mux.HandleFunc("GET /api/fabric/congestion", s.congestion)
	// Slow-drain protection coverage (slowdrain.go, docs/slow-drain-protection.md).
	mux.HandleFunc("GET /api/fabric/slowdrain", s.snap(s.slowDrain))
	mux.HandleFunc("GET /api/fabric/optics", s.optics)
	mux.HandleFunc("GET /api/fabric/optics/forecast", s.opticsForecast)
	mux.HandleFunc("GET /api/replication", s.replication)
	mux.HandleFunc("GET /api/fabric/switch-health", s.switchHealth)
	// Fabric map, switch hardware and inventory (fabricmap.go, docs/fabric-map.md).
	mux.HandleFunc("GET /api/fabric/map", s.snap(s.fabricMap))
	mux.HandleFunc("GET /api/fabric/inventory", s.snap(s.fabricInventory))
	mux.HandleFunc("GET /api/fabric/{switch}/hardware", s.snap(s.switchHardware))
	mux.HandleFunc("GET /api/fabric/port-history", s.snap(s.portHistory))
	mux.HandleFunc("GET /api/fabric/port-load", s.snap(s.portLoad)) // who drives a port's load (portload.go)
	mux.HandleFunc("GET /api/fabric/top", s.snap(s.topPorts))
	// Ports off their hour-of-week normal (portnormals.go, docs/port-normals.md).
	mux.HandleFunc("GET /api/fabric/port-normals", s.snap(s.portAnomalies))
	// Zones browser and end devices (NDFC Zoning / End devices, read-only; zones.go).
	mux.HandleFunc("GET /api/fabric/zones", s.snap(s.zonesList))
	mux.HandleFunc("GET /api/fabric/zones/detail", s.snap(s.zoneDetail))
	mux.HandleFunc("GET /api/fabric/devices", s.snap(s.endDevices))
	mux.HandleFunc("GET /api/fabric", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		site, err := siteParam(w, r, t)
		if err != nil {
			return nil, err
		}
		v, err := s.pageCache.get(t, "fabric", func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			sw, err := t.Switches(ctx)
			if err != nil {
				return nil, err
			}
			fis, err := t.FIs(ctx)
			return map[string]any{"Switches": sw, "FIs": fis}, err
		})
		if err != nil || site == "" {
			return v, err
		}
		m := v.(map[string]any)
		return map[string]any{"Switches": onSite(m["Switches"].([]topology.Switch), site, func(x topology.Switch) string { return x.Site }),
			"FIs": onSite(m["FIs"].([]topology.FI), site, func(x topology.FI) string { return x.Site })}, nil
	}))
	// Daily MDS config backups: diffs, twin and golden compare (docs/config-backup.md).
	mux.HandleFunc("GET /api/fabric/{switch}/config", s.snap(s.switchConfig))
	mux.HandleFunc("POST /api/fabric/{switch}/config/explain", s.configExplain)
	mux.HandleFunc("GET /api/config-compare", s.snap(s.configCompare))
	// Port-monitor policy audit from the config backups (portmonitor.go, docs/port-monitor.md).
	mux.HandleFunc("GET /api/fabric/portmonitor", s.snap(s.portMonitor))
	mux.HandleFunc("GET /api/fabric/{switch}", s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
		return t.SwitchPage(r.Context(), r.PathValue("switch"))
	}))
	// Two-failure sweep: every pair of units that cuts VMs off (impact_pairs.go, docs/failure-pairs.md).
	mux.HandleFunc("GET /api/impact/pairs", s.snap(s.impactPairs))
	mux.HandleFunc("GET /api/impact", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if k := q.Get("kind"); k == "portchannel" || k == "port-channel" {
			q.Set("kind", "port") // a port-channel is a port of its switch (the UI asks kind=port)
		}
		if !slices.Contains(topology.ImpactKinds, q.Get("kind")) {
			writeErr(w, http.StatusBadRequest, errors.New("kind must be one of "+strings.Join(topology.ImpactKinds, ", ")))
			return
		}
		if q.Get("value") == "" {
			writeErr(w, http.StatusBadRequest, errors.New("value is required"))
			return
		}
		s.snap(func(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
			im, err := s.impCache.get(t, q.Get("kind")+"|"+q.Get("value"), func() (*topology.Impact, error) {
				// not the request's context: a cancelled first caller must not fail the requests waiting on it
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				return t.Impact(ctx, q.Get("kind"), q.Get("value"))
			})
			switch {
			case topology.IsUnknown(err):
				return nil, httpErr{http.StatusNotFound, err}
			case topology.IsBadElement(err):
				return nil, httpErr{http.StatusBadRequest, err}
			case err != nil:
				return nil, err
			}
			out := impactPage(im, q.Get("cluster"), q.Get("cvc"), intParam(r, "access_offset", 0, 1<<30), intParam(r, "redundancy_offset", 0, 1<<30), intParam(r, "limit", 50, 500))
			if k := q.Get("kind"); k == "array" || k == "node" || k == "director" {
				g := s.guard("", nil)
				if line := arrayReplLine(g.repl, g.replErr, k, q.Get("value")); line != "" {
					out["Replication"] = line
				}
			}
			if q.Get("kind") == "node" {
				out["Takeover"] = nodeTakeoverLine
				if tl := s.naTakeoverText(r.Context(), q.Get("value")); tl != "" { // the partner's load (netapp_ha.go)
					out["Takeover"] = nodeTakeoverLine + " " + tl
				}
			}
			// A switch, FI or fabric: say which losing hosts already had a path down (their other fabric).
			if k := q.Get("kind"); len(im.LoseAccess) > 0 && k != "host" && k != "array" && im.PowerFlex == nil {
				deg, err := degradedHosts(r.Context(), t)
				if err != nil {
					return nil, err
				}
				out["AlreadyDownHosts"], out["AlreadyDown"] = alreadyDown(im.LoseAccess, deg)
			}
			// An FI, port, switch or fabric: can the survivor carry the moved load (impact_survivor.go)?
			if k := q.Get("kind"); slices.Contains(topology.SurvivorKinds, k) && im.PowerFlex == nil {
				sv, err := s.survivorLoad(r.Context(), t, k, q.Get("value"))
				if err != nil {
					return nil, err
				}
				if sv != nil {
					out["Survivor"] = sv
				}
			}
			return out, nil
		})(w, r)
	})
}
