package api

import (
	"context"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Present says which kinds of source this site has, so every page can hide
// what is not there (menu entries, tiles, filters, columns) or say so in one
// line, instead of showing zeros or "all healthy" for something that is not
// polled. A kind counts when an enabled source of its type is configured or
// when the topology holds its objects (a paused source keeps its last
// inventory; NetApp comes from Harvest, which is not a source; vCenters can
// come from a kuparashit folder). The UI reads it from /api/summary.
type Present struct {
	VMware    bool // kuparashit: vCenters, hosts, VMs, datastores
	Aria      bool // VM latency and IOPS
	PowerMax  bool // Unisphere
	PowerFlex bool
	NetApp    bool // ONTAP through Harvest
	MDS       bool // switches, zones, flows, optics
	UCS       bool
	OpenShift bool
}

// Any is true when the site has any source at all.
func (p Present) Any() bool {
	return p.VMware || p.Aria || p.PowerMax || p.PowerFlex || p.NetApp || p.MDS || p.UCS || p.OpenShift
}

// Storage is true when some array reports (PowerMax, PowerFlex or NetApp).
func (p Present) Storage() bool { return p.PowerMax || p.PowerFlex || p.NetApp }

// Inventory is true when some source adds objects to the topology (Aria alone adds none).
func (p Present) Inventory() bool { return p.VMware || p.Storage() || p.MDS || p.UCS || p.OpenShift }

// presentFrom merges the configured source types with what the snapshot holds (has may be nil).
func presentFrom(srcs []config.Source, has map[string]bool) Present {
	p := Present{
		VMware: has["vmware"], PowerMax: has["powermax"], PowerFlex: has["powerflex"], NetApp: has["netapp"],
		MDS: has["mds"], UCS: has["ucs"], OpenShift: has["openshift"],
	}
	for _, s := range srcs {
		switch s.Type {
		case config.TypeKuparashit:
			p.VMware = true
		case config.TypeAria:
			p.Aria = true
		case config.TypeVCenter: // inventory and VM latency and IOPS
			p.VMware, p.Aria = true, true
		case config.TypeUnisphere:
			p.PowerMax = true
		case config.TypePowerFlex:
			p.PowerFlex = true
		case config.TypeMDS:
			p.MDS = true
		case config.TypeUCS:
			p.UCS = true
		case config.TypeOCP:
			p.OpenShift = true
		case config.TypeONTAPRest:
			p.NetApp = true
		}
	}
	return p
}

// present is the site's Present for snapshot t (nil: the configured sources only).
func (s *Server) present(t *topology.Snapshot) Present {
	var has map[string]bool
	if t != nil {
		v, err := s.pageCache.get(t, "has", func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return t.Has(ctx)
		})
		if err == nil {
			has, _ = v.(map[string]bool)
		}
	}
	p := presentFrom(s.sourceList(), has)
	if !p.NetApp {
		// Harvest is no source, and its LUN and volume labels reach the topology
		// only on the hourly ONTAP inventory: its numbers in the store count too.
		p.NetApp = s.harvestSeen()
	}
	return p
}

// harvestSeen says whether the metrics store holds Harvest's aggregates
// (checked at most every 5 minutes; an unreachable store counts as no).
func (s *Server) harvestSeen() bool {
	if s.Metrics == nil {
		return false
	}
	v, _ := s.naSeenCache.getTTL("", 5*time.Minute, func() (bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		m, err := s.instant(ctx, "count(last_over_time(aggr_space_total[2h]))", func(map[string]string) string { return "n" })
		return err == nil && m["n"] > 0, nil
	})
	return v
}

// presentNow is present for the snapshot being served. With no snapshot yet
// nothing is known about the topology: known is false unless a source is
// configured (callers then claim nothing is absent).
func (s *Server) presentNow() (p Present, known bool) {
	if s.Snaps == nil {
		p = s.present(nil)
		return p, p.Any()
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		p = s.present(nil)
		return p, p.Any()
	}
	defer ref.Release()
	return s.present(ref.Snap), true
}

// all is every kind: what a caller assumes when nothing is known.
var presentAll = Present{VMware: true, Aria: true, PowerMax: true, PowerFlex: true, NetApp: true, MDS: true, UCS: true, OpenShift: true}

// presentOrAll is presentNow, or every kind when nothing is known yet.
func (s *Server) presentOrAll() Present {
	if p, ok := s.presentNow(); ok {
		return p
	}
	return presentAll
}
