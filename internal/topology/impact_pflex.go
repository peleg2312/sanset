package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// PowerFlex impact kinds (see Element):
//   - sds: "system/sds", one storage server down
//   - pfpd: "system/pd", one SDS of a protection domain down (the one giving most capacity)
//   - pfpool: "system/pool", one SDS of the pool's protection domain down
//   - pfgateway: "system", the PowerFlex gateway or MDM (management path only)
//
// PowerFlex keeps two copies of each block on two SDSs of one protection
// domain (two fault sets when fault sets are used). One SDS down leaves one
// copy: data stays available, a rebuild starts and slows I/O. A second unit
// down in the same domain before the rebuild ends makes data unavailable.
var pflexKinds = map[string]bool{"sds": true, "pfpd": true, "pfpool": true, "pfgateway": true}

// PowerFlex verdicts.
const (
	PFSurvivable     = "survivable"      // one copy left, rebuild starts; never "safe"
	PFCheckFirst     = "check first"     // see Reasons
	PFLoseAccess     = "lose access"     // two units of one domain down
	PFManagementOnly = "management only" // gateway or MDM: data I/O goes on
)

// PFImpact is the PowerFlex part of an impact answer.
type PFImpact struct {
	Verdict string
	Reasons []string
	Domains []PFDomain `json:",omitempty"`
	Volumes int        // volumes in the pools hit (gateway: on the system)
	// VolumeList: the first 200 volumes as "system/pool/volume".
	VolumeList []string `json:",omitempty"`
	SDCs       []string `json:",omitempty"` // SDC names mapped to those volumes (first 200)
	SDCCount   int
	Hosts      int      // ESXi hosts whose VMs use those volumes
	VMs        int      // VMs on those volumes
	PVs        []string `json:",omitempty"` // OpenShift PVs "cluster/pv" (first 200)
	PVCount    int
	Note       string
}

// PFDomain is one protection domain a change window touches.
type PFDomain struct {
	System, PD  string
	SDSDown     []string // taken down by the window
	AlreadyDown []string `json:",omitempty"` // reported not Normal or not connected at inventory time
	SDSTotal    int
	FaultSets   int // 0: no fault sets
	Pools       []string
	ReadAt      string // when the inventory read the domain's health
}

type pfSDS struct {
	source, system, id, name, pd, faultSet, state, conn string
}

func (x pfSDS) down() bool {
	return powerflex.SDSStateBad(x.state) || strings.EqualFold(x.conn, "Disconnected")
}

// pfSystemSources resolves a system name or source name to its sources.
func (s *Snapshot) pfSystemSources(ctx context.Context, sys string) ([]string, string, error) {
	var srcs []string
	name := ""
	err := s.each(ctx, `SELECT DISTINCT source, system FROM pflex_pools WHERE lower(system) = lower(?1) OR lower(source) = lower(?1)
UNION SELECT DISTINCT source, system FROM pflex_volumes WHERE lower(system) = lower(?1) OR lower(source) = lower(?1) ORDER BY 1`, func(rs *sql.Rows) error {
		var src string
		if err := rs.Scan(&src, &name); err != nil {
			return err
		}
		if len(srcs) == 0 || srcs[len(srcs)-1] != src {
			srcs = append(srcs, src)
		}
		return nil
	}, sys)
	return srcs, name, err
}

// pfResolve turns PowerFlex elements into the SDSs taken down (by source)
// and the systems whose gateway goes down.
func (s *Snapshot) pfResolve(ctx context.Context, elems []Element) (sds map[[2]string]bool, gateways []string, err error) {
	sds = map[[2]string]bool{}
	for _, e := range elems {
		v := strings.TrimSpace(e.Value)
		if e.Kind == "pfgateway" {
			srcs, _, err := s.pfSystemSources(ctx, v)
			if err != nil {
				return nil, nil, err
			}
			if len(srcs) == 0 {
				return nil, nil, &UnknownError{Kind: e.Kind, Value: e.Value}
			}
			gateways = append(gateways, srcs...)
			continue
		}
		sys, name, cut := strings.Cut(v, "/")
		if !cut {
			return nil, nil, BadElement(map[string]string{"sds": "sds must be system/sds", "pfpd": "pfpd must be system/protection domain",
				"pfpool": "pfpool must be system/pool"}[e.Kind])
		}
		srcs, _, err := s.pfSystemSources(ctx, sys)
		if err != nil {
			return nil, nil, err
		}
		found := false
		for _, src := range srcs {
			var id string
			switch e.Kind {
			case "sds":
				err = s.db.QueryRowContext(ctx, "SELECT sds_id FROM pflex_sds WHERE source = ? AND (name = ? OR sds_id = ?)", src, name, name).Scan(&id)
			case "pfpd", "pfpool":
				// The SDS giving the domain (or pool) most capacity: the worst case for spare.
				pools := "SELECT pool_id FROM pflex_pools WHERE source = ?1 AND pd_id = (SELECT pd_id FROM pflex_pds WHERE source = ?1 AND (name = ?2 OR pd_id = ?2))"
				if e.Kind == "pfpool" {
					// Pool names repeat across protection domains: "PD/pool"
					// names one; a bare name must name one pool.
					pd, pl, withPD := strings.Cut(name, "/")
					if !withPD {
						pd, pl = "", name
					}
					var pds []string
					err = s.each(ctx, `SELECT DISTINCT COALESCE(d.name, p.pd_id, '') FROM pflex_pools p LEFT JOIN pflex_pds d ON d.source = p.source AND d.pd_id = p.pd_id
WHERE p.source = ?1 AND (p.name = ?2 OR p.pool_id = ?2) AND (?3 = '' OR d.name = ?3 OR p.pd_id = ?3) ORDER BY 1`, func(rs *sql.Rows) error {
						var n string
						if err := rs.Scan(&n); err != nil {
							return err
						}
						pds = append(pds, n)
						return nil
					}, src, pl, pd)
					if err != nil {
						return nil, nil, err
					}
					if len(pds) > 1 {
						return nil, nil, BadElement(fmt.Sprintf("pool %s is in protection domains %s: give system/protection domain/pool, e.g. %s/%s/%s",
							pl, strings.Join(pds, ", "), sys, pds[0], pl))
					}
					pools = `SELECT p.pool_id FROM pflex_pools p LEFT JOIN pflex_pds d ON d.source = p.source AND d.pd_id = p.pd_id
WHERE p.source = ?1 AND (p.name = ?3 OR p.pool_id = ?3) AND (?4 = '' OR d.name = ?4 OR p.pd_id = ?4)`
					err = s.db.QueryRowContext(ctx, `SELECT x.sds_id FROM pflex_sds_pools x JOIN pflex_sds d ON d.source = x.source AND d.sds_id = x.sds_id
WHERE x.source = ?1 AND x.pool_id IN (`+pools+`) GROUP BY x.sds_id ORDER BY sum(x.bytes) DESC, sum(x.disks) DESC, min(d.name) LIMIT 1`, src, name, pl, pd).Scan(&id)
					break
				}
				err = s.db.QueryRowContext(ctx, `SELECT x.sds_id FROM pflex_sds_pools x JOIN pflex_sds d ON d.source = x.source AND d.sds_id = x.sds_id
WHERE x.source = ?1 AND x.pool_id IN (`+pools+`) GROUP BY x.sds_id ORDER BY sum(x.bytes) DESC, sum(x.disks) DESC, min(d.name) LIMIT 1`, src, name).Scan(&id)
			}
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			sds[[2]string{src, id}] = true
			found = true
			break
		}
		if !found {
			return nil, nil, &UnknownError{Kind: e.Kind, Value: e.Value}
		}
	}
	return sds, gateways, nil
}

// pfImpact computes the PowerFlex part of a change window and the VMs it
// touches: lost (vm ids whose PowerFlex data becomes unavailable) and weak
// (one copy left). Nil when no PowerFlex element is in the window.
func (s *Snapshot) pfImpact(ctx context.Context, elems []Element) (*PFImpact, map[int64]bool, map[int64]bool, error) {
	var pf []Element
	for _, e := range elems {
		if pflexKinds[e.Kind] {
			pf = append(pf, e)
		}
	}
	if len(pf) == 0 {
		return nil, nil, nil, nil
	}
	downSDS, gateways, err := s.pfResolve(ctx, pf)
	if err != nil {
		return nil, nil, nil, err
	}
	im := &PFImpact{}
	// Domains with an SDS down: (source, pd) -> state.
	type dom struct {
		d      PFDomain
		source string
		pd     string
		down   map[string]bool // fault set (or SDS id) units down, the window's and already down
		sds    []pfSDS
		pools  []string // pool ids
	}
	doms := map[[2]string]*dom{}
	var ecPools []string // 5.x erasure-coded pools touched, "system/pool (scheme)"
	var order [][2]string
	for k := range downSDS {
		var x pfSDS
		err := s.db.QueryRowContext(ctx, `SELECT source, system, sds_id, name, COALESCE(NULLIF(pd_id,''),
 (SELECT p.pd_id FROM pflex_sds_pools sp JOIN pflex_pools p ON p.source = sp.source AND p.pool_id = sp.pool_id WHERE sp.source = d.source AND sp.sds_id = d.sds_id AND COALESCE(p.pd_id,'') != '' LIMIT 1), ''),
 COALESCE(fault_set,''), COALESCE(state,''), COALESCE(mdm_conn,'') FROM pflex_sds d WHERE source = ? AND sds_id = ?`, k[0], k[1]).
			Scan(&x.source, &x.system, &x.id, &x.name, &x.pd, &x.faultSet, &x.state, &x.conn)
		if err != nil {
			return nil, nil, nil, err
		}
		key := [2]string{x.source, x.pd}
		if doms[key] == nil {
			doms[key] = &dom{source: x.source, pd: x.pd, down: map[string]bool{}, d: PFDomain{System: x.system, PD: x.pd}}
			order = append(order, key)
		}
		doms[key].d.SDSDown = append(doms[key].d.SDSDown, x.name)
	}
	sort.Slice(order, func(i, j int) bool { return order[i][0]+"/"+order[i][1] < order[j][0]+"/"+order[j][1] })

	verdict := PFSurvivable
	worse := func(v string) {
		rank := map[string]int{PFManagementOnly: 0, PFSurvivable: 1, PFCheckFirst: 2, PFLoseAccess: 3}
		if rank[v] > rank[verdict] {
			verdict = v
		}
	}
	reason := func(v, f string, a ...any) {
		worse(v)
		im.Reasons = append(im.Reasons, fmt.Sprintf(f, a...))
	}
	// source, pool id: volumes hit. By id, not name: pool names repeat
	// across protection domains of one system (SP1 in PD1 and PD2).
	poolKeys := map[[2]string]bool{}
	lostPools := map[[2]string]bool{}
	for _, key := range order {
		d := doms[key]
		label := d.d.System + "/" + d.pd
		if d.pd == "" {
			label = d.d.System + " (protection domain not known)"
			reason(PFCheckFirst, "%s: SANset does not know the protection domain of %s, so it cannot tell what else shares its data.", d.d.System, strings.Join(d.d.SDSDown, ", "))
			// Volumes of the pools the SDS holds disks in.
			err := s.each(ctx, `SELECT DISTINCT p.pool_id, p.name FROM pflex_sds_pools sp JOIN pflex_pools p ON p.source = sp.source AND p.pool_id = sp.pool_id
JOIN pflex_sds d ON d.source = sp.source AND d.sds_id = sp.sds_id WHERE sp.source = ? AND d.name IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
				var id, n string
				if err := rs.Scan(&id, &n); err != nil {
					return err
				}
				poolKeys[[2]string{d.source, id}] = true
				d.d.Pools = append(d.d.Pools, n)
				return nil
			}, d.source, jsonList(d.d.SDSDown))
			if err != nil {
				return nil, nil, nil, err
			}
			im.Domains = append(im.Domains, d.d)
			continue
		}
		var pdName, pdState string
		if err := s.db.QueryRowContext(ctx, "SELECT name, COALESCE(state,'') FROM pflex_pds WHERE source = ? AND pd_id = ?", d.source, d.pd).Scan(&pdName, &pdState); err == nil {
			d.d.PD = pdName
			label = d.d.System + "/" + pdName
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil, err
		}
		if pdState != "" && !strings.EqualFold(pdState, "Active") {
			reason(PFCheckFirst, "%s: protection domain state is %s, not Active.", label, pdState)
		}
		// MDM cluster degraded and SDSs in maintenance (dell_extras.go; not read = nothing said).
		maint, mdmBad := s.pfDellImpact(ctx, d.source)
		if mdmBad != "" {
			reason(PFCheckFirst, "%s: MDM cluster is %s now. Fix it before taking anything else down.", label, mdmBad)
		}
		// Every SDS of the domain.
		downNames := map[string]bool{}
		for _, n := range d.d.SDSDown {
			downNames[n] = true
		}
		err := s.each(ctx, `SELECT source, system, sds_id, name, COALESCE(fault_set,''), COALESCE(state,''), COALESCE(mdm_conn,'') FROM pflex_sds d
WHERE source = ?1 AND (pd_id = ?2 OR (COALESCE(pd_id,'') = '' AND EXISTS (SELECT 1 FROM pflex_sds_pools sp JOIN pflex_pools p ON p.source = sp.source AND p.pool_id = sp.pool_id
  WHERE sp.source = d.source AND sp.sds_id = d.sds_id AND p.pd_id = ?2))) ORDER BY name`, func(rs *sql.Rows) error {
			var x pfSDS
			if err := rs.Scan(&x.source, &x.system, &x.id, &x.name, &x.faultSet, &x.state, &x.conn); err != nil {
				return err
			}
			x.pd = d.pd
			d.sds = append(d.sds, x)
			return nil
		}, d.source, d.pd)
		if err != nil {
			return nil, nil, nil, err
		}
		d.d.SDSTotal = len(d.sds)
		unit := func(x pfSDS) string {
			if x.faultSet != "" {
				return "fs:" + x.faultSet
			}
			return "sds:" + x.id
		}
		units := map[string]bool{}
		fsets := map[string]bool{}
		for _, x := range d.sds {
			units[unit(x)] = true
			if x.faultSet != "" {
				fsets[x.faultSet] = true
			}
			if downNames[x.name] {
				d.down[unit(x)] = true
			} else if x.down() {
				d.d.AlreadyDown = append(d.d.AlreadyDown, x.name)
				d.down[unit(x)] = true
			} else if maint[x.id] != "" {
				d.d.AlreadyDown = append(d.d.AlreadyDown, x.name+" (in maintenance)")
				d.down[unit(x)] = true
			}
		}
		d.d.FaultSets = len(fsets)
		what := "SDSs"
		if len(fsets) > 0 {
			what = "fault sets"
		}
		switch {
		case len(d.down) >= 2:
			msg := fmt.Sprintf("%s: %s %s down at once (%s", label, commas(len(d.down)), what, strings.Join(d.d.SDSDown, ", "))
			if len(d.d.AlreadyDown) > 0 {
				msg += "; already down: " + strings.Join(d.d.AlreadyDown, ", ")
			}
			reason(PFLoseAccess, "%s). Blocks whose two copies sit on them become unavailable.", msg)
		case len(units) < 3:
			reason(PFCheckFirst, "%s: only %s %s. PowerFlex needs at least 3 to rebuild the lost copy.", label, commas(len(units)), what)
		}
		// Pools of the domain: health and spare.
		type pool struct {
			id, name, readAt string
			scheme           string // 5.x erasure coding, "" = 2-copy mirror
			spare            int
			raw, deg, reb    int64
			read             bool
		}
		var pools []pool
		// A pool name used in other protection domains too reads "PD/pool".
		err = s.each(ctx, `SELECT pool_id, name, spare_pct, raw_bytes, degraded_bytes, rebuild_bps, health_read, read_at, scheme,
 (SELECT count(DISTINCT q.pd_id) FROM pflex_pools q WHERE q.source = p.source AND q.name = p.name) FROM pflex_pools p
WHERE source = ? AND pd_id = ? ORDER BY name`, func(rs *sql.Rows) error {
			var p pool
			var pds int
			if err := rs.Scan(&p.id, &p.name, &p.spare, &p.raw, &p.deg, &p.reb, &p.read, &p.readAt, &p.scheme, &pds); err != nil {
				return err
			}
			if pds > 1 {
				p.name = d.d.PD + "/" + p.name
			}
			pools = append(pools, p)
			return nil
		}, d.source, d.pd)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, p := range pools {
			if p.scheme != "" {
				ecPools = append(ecPools, d.d.System+"/"+p.name+" ("+p.scheme+")")
			}
			d.d.Pools = append(d.d.Pools, p.name)
			d.d.ReadAt = p.readAt
			poolKeys[[2]string{d.source, p.id}] = true
			if len(d.down) >= 2 {
				lostPools[[2]string{d.source, p.id}] = true
			}
			pl := d.d.System + "/" + p.name
			if !p.read {
				reason(PFCheckFirst, "%s: pool health was not read, so SANset cannot tell whether it is already degraded or rebuilding.", pl)
			}
			if p.reb > 0 {
				reason(PFCheckFirst, "%s: rebuild running (%s/s at %s). Wait for it to end.", pl, gib(p.reb), siteClock(p.readAt))
			}
			if p.deg > 0 {
				reason(PFCheckFirst, "%s: already degraded (%s not fully protected at %s). Another SDS down may make data unavailable.", pl, gib(p.deg), siteClock(p.readAt))
			}
			// Spare: the capacity the units taken down give this pool must fit in spare.
			var need int64
			sized := true
			for _, x := range d.sds {
				if !d.down[unit(x)] {
					continue
				}
				var b, n int64
				if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(sum(bytes),0), count(*) FROM pflex_sds_pools WHERE source = ? AND sds_id = ? AND pool_id = ? AND bytes > 0",
					d.source, x.id, p.id).Scan(&b, &n); err != nil {
					return nil, nil, nil, err
				}
				var any int64
				_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM pflex_sds_pools WHERE source = ? AND sds_id = ? AND pool_id = ?", d.source, x.id, p.id).Scan(&any)
				if any > n {
					sized = false
				}
				need += b
			}
			spare := p.raw * int64(p.spare) / 100
			switch {
			case len(d.down) >= 2:
			case p.spare == 0 || p.raw == 0 || !sized:
				reason(PFCheckFirst, "%s: spare capacity or SDS capacity not reported; SANset cannot tell whether the rebuild fits.", pl)
			case spare < need:
				reason(PFCheckFirst, "%s: spare %s (%d%%) is below the %s the SDS down holds. The rebuild cannot finish.", pl, gib(spare), p.spare, gib(need))
			}
		}
		if len(pools) == 0 {
			reason(PFCheckFirst, "%s: no pool known in this protection domain.", label)
		}
		im.Domains = append(im.Domains, d.d)
	}
	if len(doms) == 0 {
		verdict = PFManagementOnly
	}

	// Volumes hit: pools of the domains, or the whole system for a gateway.
	vols := map[int64]bool{}
	lostVols := map[int64]bool{}
	var volNames []string
	addVol := func(rs *sql.Rows) error {
		var id int64
		var src, sys, pl, plID, name string
		if err := rs.Scan(&id, &src, &sys, &pl, &plID, &name); err != nil {
			return err
		}
		if vols[id] {
			return nil
		}
		vols[id] = true
		if lostPools[[2]string{src, plID}] {
			lostVols[id] = true
		}
		if len(volNames) < 200 {
			volNames = append(volNames, sys+"/"+pl+"/"+name)
		}
		return nil
	}
	pks := make([][2]string, 0, len(poolKeys))
	for k := range poolKeys {
		pks = append(pks, k)
	}
	sort.Slice(pks, func(i, j int) bool { return pks[i][0]+pks[i][1] < pks[j][0]+pks[j][1] })
	for _, k := range pks {
		if err := s.each(ctx, "SELECT id, source, system, COALESCE(pool,''), COALESCE(pool_id,''), name FROM pflex_volumes WHERE source = ? AND pool_id = ? ORDER BY name", addVol, k[0], k[1]); err != nil {
			return nil, nil, nil, err
		}
	}
	gwVols := map[int64]bool{}
	for _, src := range gateways {
		err := s.each(ctx, "SELECT id, source, system, COALESCE(pool,''), name FROM pflex_volumes WHERE source = ? ORDER BY pool, name", func(rs *sql.Rows) error {
			var id int64
			var a, b, c, d string
			if err := rs.Scan(&id, &a, &b, &c, &d); err != nil {
				return err
			}
			gwVols[id] = true
			if !vols[id] && len(volNames) < 200 {
				volNames = append(volNames, b+"/"+c+"/"+d)
			}
			return nil
		}, src)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	all := map[int64]bool{}
	for id := range vols {
		all[id] = true
	}
	for id := range gwVols {
		all[id] = true
	}
	im.Volumes, im.VolumeList = len(all), volNames
	ids := make([]int64, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	vj, _ := json.Marshal(ids)
	err = s.each(ctx, `SELECT DISTINCT sdc FROM pflex_maps WHERE volume IN (SELECT value FROM json_each(?)) ORDER BY sdc`, func(rs *sql.Rows) error {
		var n string
		if err := rs.Scan(&n); err != nil {
			return err
		}
		im.SDCCount++
		if len(im.SDCs) < 200 {
			im.SDCs = append(im.SDCs, n)
		}
		return nil
	}, string(vj))
	if err != nil {
		return nil, nil, nil, err
	}
	err = s.each(ctx, `SELECT cluster || '/' || name FROM ocp_pvs WHERE pflex_volume IN (SELECT value FROM json_each(?)) ORDER BY 1`, func(rs *sql.Rows) error {
		var n string
		if err := rs.Scan(&n); err != nil {
			return err
		}
		im.PVCount++
		if len(im.PVs) < 200 {
			im.PVs = append(im.PVs, n)
		}
		return nil
	}, string(vj))
	if err != nil {
		return nil, nil, nil, err
	}
	lost, weak := map[int64]bool{}, map[int64]bool{}
	hosts := map[int64]bool{}
	vmSeen := map[int64]bool{}
	err = s.each(ctx, `SELECT DISTINCT p.vm_id, p.host_id, f.id FROM pflex_volumes f JOIN vm_paths p ON p.lun_id = f.lun_id
WHERE f.id IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
		var vm, host, vol int64
		if err := rs.Scan(&vm, &host, &vol); err != nil {
			return err
		}
		hosts[host] = true
		vmSeen[vm] = true
		switch {
		case lostVols[vol]:
			lost[vm] = true
		case vols[vol]:
			weak[vm] = true
		}
		return nil
	}, string(vj))
	if err != nil {
		return nil, nil, nil, err
	}
	for vm := range lost {
		delete(weak, vm)
	}
	im.Hosts, im.VMs = len(hosts), len(vmSeen)

	if len(gateways) > 0 {
		reason(PFManagementOnly, "Gateway or MDM of %s: SDCs keep reading and writing (data I/O does not pass the gateway). SANset loses PowerFlex inventory and metrics for it until it is back; volume, pool and disk graphs show a gap.", strings.Join(gateways, ", "))
		im.Reasons = append(im.Reasons, "If the whole MDM cluster loses quorum (not one MDM or the gateway), no volume can be mapped and no rebuild runs: check the MDM cluster state first.")
	}
	switch {
	case verdict == PFSurvivable && len(ecPools) > 0:
		im.Reasons = append(im.Reasons, "PowerFlex 5.x erasure coding ("+strings.Join(ecPools, ", ")+"): data stays online from the other nodes. A rebuild starts and slows I/O in the pools listed until it ends.")
	case verdict == PFSurvivable:
		im.Reasons = append(im.Reasons, "One copy of the data stays online. A rebuild starts and slows I/O in the pools listed until it ends.")
	}
	if len(ecPools) > 0 && verdict == PFLoseAccess {
		im.Reasons = append(im.Reasons, "Erasure-coded pools may survive more than one node down, depending on the scheme: SANset counts them like the 2-copy mirror (on the safe side). Confirm in PowerFlex Manager.")
	}
	im.Verdict = verdict
	if len(doms) > 0 {
		when := ""
		for _, d := range doms {
			if t := siteClock(d.d.ReadAt); t != "" && (when == "" || t > when) {
				when = t
			}
		}
		if when != "" {
			when = " (" + when + ")"
		}
		im.Note = "PowerFlex health is as the hourly inventory read it" + when + ". Confirm in PowerFlex Manager that no rebuild or rebalance runs before you start."
	}
	return im, lost, weak, nil
}

// siteClock turns an RFC 3339 stamp into site time ("2006-01-02 15:04 MST");
// "" when it does not parse, so a note never shows a raw or empty value.
func siteClock(rfc string) string {
	t, err := time.Parse(time.RFC3339, rfc)
	if err != nil || t.Year() < 2000 { // a zero stamp means "not recorded"
		return ""
	}
	return t.In(time.Local).Format("2006-01-02 15:04 MST")
}

func jsonList(v []string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func gib(b int64) string {
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", float64(b)/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	default:
		return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
	}
}

// addPFVMs merges the VMs a PowerFlex window touches into the impact lists:
// a VM already losing access stays there; a VM losing its PowerFlex data
// moves to LoseAccess; one left with one copy is in LoseRedundancy.
func (s *Snapshot) addPFVMs(ctx context.Context, im *Impact, lost, weak map[int64]bool) error {
	if len(lost)+len(weak) == 0 {
		return nil
	}
	var ids []int64
	for id := range lost {
		ids = append(ids, id)
	}
	for id := range weak {
		ids = append(ids, id)
	}
	vj, _ := json.Marshal(ids)
	type key struct{ vc, name string }
	inAccess, inRed := map[key]bool{}, map[key]int{}
	for _, v := range im.LoseAccess {
		inAccess[key{v.VC, v.Name}] = true
	}
	for i, v := range im.LoseRedundancy {
		inRed[key{v.VC, v.Name}] = i
	}
	var moved = map[int]bool{}
	err := s.each(ctx, `SELECT v.id, c.name, v.name, COALESCE(v.host_name,''), COALESCE(v.cluster,''),
 (SELECT count(DISTINCT p.lun_id) FROM vm_paths p JOIN pflex_volumes f ON f.lun_id = p.lun_id WHERE p.vm_id = v.id)
FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.id IN (SELECT value FROM json_each(?))`, func(rs *sql.Rows) error {
		var id int64
		var v ImpactVM
		if err := rs.Scan(&id, &v.VC, &v.Name, &v.Host, &v.Cluster, &v.Devices); err != nil {
			return err
		}
		k := key{v.VC, v.Name}
		if inAccess[k] {
			return nil
		}
		i, red := inRed[k]
		switch {
		case lost[id]:
			if red {
				moved[i] = true
			}
			im.LoseAccess = append(im.LoseAccess, v)
		case !red:
			im.LoseRedundancy = append(im.LoseRedundancy, v)
		}
		return nil
	}, string(vj))
	if err != nil {
		return err
	}
	if len(moved) > 0 {
		keep := im.LoseRedundancy[:0]
		for i, v := range im.LoseRedundancy {
			if !moved[i] {
				keep = append(keep, v)
			}
		}
		im.LoseRedundancy = keep
	}
	for _, l := range [][]ImpactVM{im.LoseAccess, im.LoseRedundancy} {
		sort.Slice(l, func(i, j int) bool {
			if l[i].VC != l[j].VC {
				return l[i].VC < l[j].VC
			}
			return l[i].Name < l[j].Name
		})
	}
	return nil
}
