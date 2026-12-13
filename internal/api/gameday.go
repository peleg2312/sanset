package api

// Game days (docs/gamedays.md): practise storage problems. Two modes:
//   - sim: a simulated problem laid over SANset's own reads, seen only by
//     the player's browser tab (X-SANset-Practice header). Nothing is
//     stored in the metrics, no alert or incident, other users see the
//     normal SANset.
//   - lab: a person (the player or a game master) causes the problem on
//     test gear with the commands the page fills in. SANset runs nothing;
//     it marks the time window and the test objects as practice, so
//     everyone sees a practice note and incidents on them are tagged.
// Both modes: hints, an answer (cause, where, fix) scored, Stop / Give up.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/gameday"
	"github.com/peleg2312/sanset/internal/topology"
)

// GameBook keeps the game runs (ConfigMap <release>-gamedays, or a file).
type GameBook struct {
	Store SettingsStore
	mu    sync.Mutex
	// a short read cache: the practice header is checked on every request
	cacheMu  sync.Mutex
	cached   []GameRun
	cachedAt time.Time
}

// GameRun is one game.
type GameRun struct {
	ID       string `json:"id"`
	Scenario string `json:"scenario"`
	Mode     string `json:"mode"` // sim | lab
	Player   string `json:"player"`
	// Client: the browser tab that started it without sign-in (X-SANset-Client), "" otherwise.
	Client  string            `json:"client,omitempty"`
	Master  string            `json:"master,omitempty"` // set up by someone else
	VC      string            `json:"vc"`
	VM      string            `json:"vm"`
	NAA     string            `json:"naa,omitempty"`
	Fabric  string            `json:"fabric,omitempty"`
	Vars    map[string]string `json:"vars"`
	Objects []string          `json:"objects"`         // the test objects, for the practice note
	Roots   []gameday.Choice  `json:"roots,omitempty"` // what the player picks the exact root from (scenarios with a Root)
	// RootVMs: the second root step (root kinds with VMStep): the VM behind
	// the object, from the root's VMs and the other choices' VMs (value vc/vm).
	RootVMs []gameday.Choice `json:"root_vms,omitempty"`
	Start   time.Time        `json:"start"`
	End     *time.Time       `json:"end,omitempty"`
	Status  string           `json:"status"` // running | solved | gave-up | stopped
	Hints   int              `json:"hints"`
	Blind   bool             `json:"blind,omitempty"` // detective game (simulated): SANset's verdict hidden
	Answer  *GameAnswer      `json:"answer,omitempty"`
	Score   *GameScore       `json:"score,omitempty"`
	Lab     *GameLabRun      `json:"lab_run,omitempty"` // lab mode: what it changed (gamelab.go)
}

// GameAnswer is what the player says it was.
type GameAnswer struct {
	Cause string `json:"cause"`
	Root  string `json:"root,omitempty"` // the exact thing behind it (scenarios with a Root)
	// RootVM: the VM behind the root object (vc/vm), when the run has root_vms.
	RootVM string    `json:"root_vm,omitempty"`
	Where  string    `json:"where"`
	Fix    string    `json:"fix"`
	At     time.Time `json:"at"`
}

// GameScore is the player's score.
type GameScore struct {
	Points  int  `json:"points"`
	Max     int  `json:"max"`
	CauseOK bool `json:"cause_ok"`
	WhereOK bool `json:"where_ok"`
	FixOK   bool `json:"fix_ok"`
	RootOK  bool `json:"root_ok"`
	// RootVMOK: the VM behind the root object named right (second root step).
	RootVMOK bool `json:"root_vm_ok,omitempty"`
	// CauseNear: a cause next to the real one (a symptom of it, or a vaguer
	// name for it): half the cause points, no detective bonus.
	CauseNear bool     `json:"cause_near,omitempty"`
	Minutes   float64  `json:"minutes"`
	Lines     []string `json:"lines"`
}

const (
	maxGameRuns    = 300
	gameKeepDays   = 90
	gameMaxHours   = 4 // a game left running ends by itself
	practiceHeader = "X-SANset-Practice"
)

type gameDoc struct {
	Runs []GameRun `json:"runs"`
}

func (b *GameBook) load(ctx context.Context) ([]GameRun, string, error) {
	data, ver, err := b.Store.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	var doc gameDoc
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, "", fmt.Errorf("game days (%s): %w", b.Store.Where(), err)
		}
	}
	now := time.Now()
	for i := range doc.Runs {
		r := &doc.Runs[i]
		if r.End == nil && now.Sub(r.Start) > gameMaxHours*time.Hour {
			e := r.Start.Add(gameMaxHours * time.Hour)
			r.End, r.Status = &e, "stopped"
		}
	}
	return doc.Runs, ver, nil
}

// runs reads the runs, at most once every 5 seconds per replica.
func (b *GameBook) runs(ctx context.Context) ([]GameRun, error) {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if b.cached != nil && time.Since(b.cachedAt) < 5*time.Second {
		return b.cached, nil
	}
	runs, _, err := b.load(ctx)
	if err != nil {
		return nil, err
	}
	if runs == nil {
		runs = []GameRun{}
	}
	b.cached, b.cachedAt = runs, time.Now()
	return runs, nil
}

func (b *GameBook) update(ctx context.Context, fn func([]GameRun) ([]GameRun, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer func() { b.cacheMu.Lock(); b.cached = nil; b.cacheMu.Unlock() }()
	for try := 0; ; try++ {
		runs, ver, err := b.load(ctx)
		if err != nil {
			return err
		}
		if runs, err = fn(runs); err != nil {
			return err
		}
		cut := time.Now().Add(-gameKeepDays * 24 * time.Hour)
		runs = slices.DeleteFunc(runs, func(r GameRun) bool { return r.Start.Before(cut) })
		sort.SliceStable(runs, func(i, j int) bool { return runs[i].Start.After(runs[j].Start) })
		if len(runs) > maxGameRuns {
			runs = runs[:maxGameRuns]
		}
		doc, _ := json.Marshal(gameDoc{Runs: runs})
		for len(doc) > maxPlanDocBytes && len(runs) > 1 {
			runs = runs[:len(runs)-1]
			doc, _ = json.Marshal(gameDoc{Runs: runs})
		}
		if _, err = b.Store.Write(ctx, doc, ver); err == nil || !errors.Is(err, ErrSettingsConflict) || try == 3 {
			return err
		}
	}
}

// evalAt is the time a diagnosis is for: a game day's replay sets it.
type evalAtKey struct{}

func withEvalAt(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, evalAtKey{}, t)
}

func evalAt(ctx context.Context) time.Time {
	if t, ok := ctx.Value(evalAtKey{}).(time.Time); ok && !t.IsZero() {
		return t
	}
	return time.Now()
}

// GameDevice is one device of the VM to play on.
type GameDevice struct {
	NAA      string `json:"naa"`
	Platform string `json:"platform"`
	Label    string `json:"label"`
}

// GameVar is one value a command uses.
type GameVar struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	From  string `json:"from"` // "sanset" (read from the sources) or "you" (typed, read off the gear)
	Hint  string `json:"hint,omitempty"`
}

func init() { gameVarLabels["lun_peer_host"] = "Another ESXi host that sees the device" }

var gameVarLabels = map[string]string{
	"vm": "Test VM", "vc": "vCenter", "vc_host": "vCenter address", "host": "ESXi host", "cluster": "ESXi cluster", "datastore": "Datastore", "naa": "Device (NAA)",
	"na_igroup": "NetApp igroup", "pmax_ig": "PowerMax initiator group", "na_cluster": "NetApp cluster", "na_svm": "SVM", "na_volume": "Volume", "na_lun": "LUN", "na_path": "LUN path", "na_node": "Node owning the LUN", "na_aggr": "Aggregate",
	"lif_owner_a": "LIF on the owning node, fabric A", "lif_owner_b": "LIF on the owning node, fabric B",
	"switch": "MDS switch (host side)", "port": "Switch port (host side)", "vsan": "VSAN", "zone": "Zone", "hba_wwpn": "Host HBA WWPN", "target_wwpn": "Array port WWPN",
	"array_switch": "MDS switch (array side)", "array_port": "Switch port (array side)", "fabric": "Fabric", "fi": "Fabric interconnect", "pc_member": "Port-channel member (MDS side)", "pc_switch": "MDS switch the FI uplinks land on", "pc_channel": "MDS port-channel of the FI uplinks",
	"other_switch": "Switch in the other fabric", "other_port": "Port in the other fabric",
	"pmax_array": "PowerMax array", "pmax_sg": "Storage group", "pf_system": "PowerFlex system", "pf_pool": "PowerFlex pool", "pf_volume": "PowerFlex volume",
	"pmax_sg_iops": "Storage group IOPS, usual (7-day median)", "pf_pool_wiops": "PowerFlex pool write IOPS, usual (7-day median)", "vm_iops": "VM IOPS, usual (7-day median)",
	"pmax_dir_1": "PowerMax front-end director on the VM's paths", "pmax_dir_2": "Second front-end director on the VM's paths",
	"nxos": "NX-OS release (switch)", "zoneset": "Active zoneset", "ontap": "ONTAP release (cluster)", "esxi": "ESXi build (host)",
	"na_partner": "HA partner of the owning node",
}

// gameVars reads every value SANset knows for the VM's path.
func (s *Server) gameVars(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, naa, fabric string) (map[string]string, []GameDevice, map[string]bool) {
	v := map[string]string{"vm": d.Name, "vc": d.VC, "vc_host": d.VC, "host": d.Host, "cluster": d.Cluster, "datastore": d.Datastore}
	s.srcMu.Lock()
	if h := s.VCenterHosts[d.VC]; h != "" {
		v["vc_host"] = h
	}
	s.srcMu.Unlock()
	var devs []GameDevice
	seen := map[string]bool{}
	for _, p := range d.Paths {
		if p.NAA == "" || seen[p.NAA] {
			continue
		}
		seen[p.NAA] = true
		label := p.NAA
		switch {
		case p.NetApp != nil:
			label = "NetApp " + p.NetApp.Cluster + " " + p.NetApp.Volume + "/" + p.NetApp.LUN
		case len(p.StorageGroups) > 0:
			label = "PowerMax " + p.Array + " " + p.StorageGroups[0]
		case p.PFVolume != "":
			label = "PowerFlex " + p.PFSystem + " " + p.PFVolume
		}
		if p.NAA == d.DatastoreNAA {
			label += " (datastore " + d.Datastore + ")"
		} else if slices.Contains(d.RDMs, p.NAA) {
			label += " (RDM)"
		}
		devs = append(devs, GameDevice{NAA: p.NAA, Platform: cmp.Or(p.Platform, "unknown"), Label: label})
	}
	if naa == "" || !seen[naa] {
		naa = ""
		for _, pref := range []func(p topology.PathRow) bool{
			func(p topology.PathRow) bool { return p.NetApp != nil && p.Switch != "" && !nvmeNS(p.NAA) },
			func(p topology.PathRow) bool { return p.NetApp != nil && !nvmeNS(p.NAA) },
			func(p topology.PathRow) bool { return p.NetApp != nil && p.Switch != "" },
			func(p topology.PathRow) bool { return p.NetApp != nil },
			func(p topology.PathRow) bool { return p.Switch != "" },
			func(p topology.PathRow) bool { return p.NAA != "" },
		} {
			for _, p := range d.Paths {
				if naa == "" && pref(p) {
					naa = p.NAA
				}
			}
		}
	}
	v["naa"] = naa
	// lun_peer_host: another host that sees the device (the last by name),
	// for a game about the hosts sharing a LUN (a new host holding it).
	if naa != "" {
		if ld, err := t.LUN(ctx, naa); err == nil && ld != nil {
			for _, ref := range ld.HostRefs {
				if h := ref[strings.LastIndex(ref, "/")+1:]; h != d.Host && h > v["lun_peer_host"] {
					v["lun_peer_host"] = h
				}
			}
		}
	}
	var rows []topology.PathRow
	for _, p := range d.Paths {
		if p.NAA == naa {
			rows = append(rows, p)
		}
	}
	have := map[string]bool{}
	var main *topology.PathRow
	for i, p := range rows {
		if p.Switch != "" && (main == nil || p.Fabric == fabric || fabric == "" && p.Fabric < main.Fabric && main.Fabric != fabric) {
			main = &rows[i]
		}
	}
	if main != nil {
		have["fc"] = true
		v["switch"], v["port"], v["fabric"], v["hba_wwpn"] = main.Switch, main.SwitchPort, main.Fabric, main.WWPN
		if main.VSAN > 0 {
			v["vsan"] = fmt.Sprint(main.VSAN)
		}
		if len(main.SwitchPCMembers) > 0 {
			v["pc_member"] = main.SwitchPCMembers[0]
		}
		// The FI's SAN uplinks land on MDS ports of their own (often another
		// switch than the vHBA's login): shut one of those, on that switch.
		for _, m := range main.FIUplinkMDS {
			if sw, port, ok := strings.Cut(m, " "); ok && v["pc_switch"] == "" {
				v["pc_switch"], v["pc_member"] = sw, port
			}
		}
		if v["pc_switch"] == "" && len(main.SwitchPCMembers) > 0 {
			v["pc_switch"] = main.Switch
		}
		pcVars(ctx, t, v, main)
		if main.UCSDomain != "" {
			v["fi"] = main.UCSDomain + " " + main.FISide
			if main.FIPortChannel != "" || len(main.FIUplinks) > 0 {
				have["ucs"] = true
			}
		}
		// The host logs in through a port-channel on the MDS: a fabric
		// interconnect (NPV) sits behind it even when SANset has no UCS data
		// for it. The fabric games play on the MDS end of those links.
		if len(main.SwitchPCMembers) > 0 || len(main.FIUplinkMDS) > 0 {
			have["ucs"] = true
		}
		for _, tg := range main.Targets {
			if v["zone"] == "" && tg.Zone != "" {
				v["zone"] = tg.Zone
				if main.VSAN > 0 {
					v["zoneset"] = t.ZoneSet(ctx, main.Fabric, main.VSAN, tg.Zone)
				}
			}
			if v["target_wwpn"] == "" {
				v["target_wwpn"], v["array_switch"], v["array_port"] = tg.WWPN, tg.Switch, tg.SwitchPort
				v["target_fe"], v["target_array"] = tg.FEPort, tg.Array // a PowerMax front-end port ("FA-1D:4"), for its page
			}
		}
		for _, p := range rows {
			if p.Switch != "" && p.Fabric != main.Fabric && v["other_switch"] == "" {
				v["other_switch"], v["other_port"] = p.Switch, p.SwitchPort
			}
		}
		// A herring "in the other fabric" sits on another host's port, never
		// on this VM's own fabric-B path (which would make it a real clue).
		if v["other_switch"] != "" {
			if op := t.GameOtherPort(ctx, v["other_switch"], d.VC, d.Host); op != "" {
				v["other_port"] = op
			}
		}
	}
	for _, p := range rows {
		// The NetApp puzzles set LUN numbers (lun_*); an NVMe namespace
		// (eui./uuid. id) has namespace_* numbers, so it does not fit them.
		if p.NetApp != nil && v["na_cluster"] == "" && !nvmeNS(p.NAA) {
			n := p.NetApp
			have["netapp"] = true
			v["na_cluster"], v["na_svm"], v["na_volume"], v["na_lun"], v["na_node"], v["na_aggr"] = n.Cluster, n.SVM, n.Volume, n.LUN, n.Node, n.Aggr
			v["na_path"] = n.LUN
			if !strings.HasPrefix(n.LUN, "/vol/") {
				v["na_path"] = "/vol/" + n.Volume + "/" + n.LUN
			}
		}
		for _, tg := range p.Targets {
			if tg.LIF != "" && tg.ALUA == topology.ALUAOptimized {
				k := "lif_owner_" + strings.ToLower(cmp.Or(tg.Fabric, p.Fabric))
				if (k == "lif_owner_a" || k == "lif_owner_b") && v[k] == "" {
					v[k] = tg.LIF
				}
			}
		}
		// The PowerMax front-end directors on the VM's paths (pmax_dir_1, _2), for a busy-director rule.
		for _, tg := range p.Targets {
			switch dir := pmaxDir(tg.FEPort); {
			case dir == "" || dir == v["pmax_dir_1"] || v["pmax_dir_2"] != "":
			case v["pmax_dir_1"] == "":
				v["pmax_dir_1"] = dir
			default:
				v["pmax_dir_2"] = dir
			}
		}
		if len(p.StorageGroups) > 0 && v["pmax_sg"] == "" && !nvmeNS(p.NAA) { // an NVMe namespace has no PowerMax device numbers
			have["pmax"] = true
			v["pmax_array"], v["pmax_sg"] = p.Array, p.StorageGroups[0]
		}
		if p.PFVolume != "" && v["pf_volume"] == "" {
			have["pflex"] = true
			v["pf_system"], v["pf_pool"], v["pf_volume"] = p.PFSystem, p.PFPool, p.PFVolume
		}
	}
	// The initiator group that presents the game's device to the game HBA
	// (NetApp igroup on the LUN's maps, PowerMax initiator group of a masking
	// view of its storage group): the masking games leave the HBA out of it.
	if w := strings.ReplaceAll(strings.ToLower(v["hba_wwpn"]), ":", ""); w != "" {
		if v["na_lun"] != "" && t.HasTable(ctx, "ontap_igroups") && t.HasTable(ctx, "ontap_lun_maps") {
			if r, err := t.Rows(ctx, `SELECT m.igroup FROM ontap_lun_maps m JOIN ontap_igroups g ON g.cluster = m.cluster AND g.svm = m.svm AND g.igroup = m.igroup
 WHERE m.cluster = ? AND m.svm = ? AND m.volume = ? AND (m.lun = ? OR '/vol/' || m.volume || '/' || m.lun = ?) AND replace(lower(g.initiator), ':', '') = ? LIMIT 1`,
				v["na_cluster"], v["na_svm"], v["na_volume"], v["na_lun"], v["na_lun"], w); err == nil && len(r) > 0 {
				v["na_igroup"] = rowStr(r[0], "igroup")
			}
		}
		if v["pmax_sg"] != "" && t.HasTable(ctx, "pmax_mviews") && t.HasTable(ctx, "pmax_ig_wwpns") {
			if r, err := t.Rows(ctx, `SELECT v.ig FROM pmax_mviews v JOIN pmax_ig_wwpns i ON i.array = v.array AND i.ig = v.ig
 WHERE v.array = ? AND v.sg = ? AND replace(lower(i.wwpn), ':', '') = ? LIMIT 1`, v["pmax_array"], v["pmax_sg"], w); err == nil && len(r) > 0 {
				v["pmax_ig"] = rowStr(r[0], "ig")
			}
		}
	}
	// Releases, so the page can say the commands fit them.
	if vs, err := t.Versions(ctx); err == nil {
		for _, o := range vs {
			switch {
			case o.Ref == "switch:"+v["switch"] && o.Component == topology.CompNXOS:
				v["nxos"] = o.Version
			case o.Kind == "host" && o.Name == d.Host && o.Component == topology.CompESXi:
				v["esxi"] = o.Version
			}
		}
	}
	if c := v["na_cluster"]; c != "" && s.Metrics != nil {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if m, err := s.instant(qctx, `max by (version) (last_over_time(node_labels{cluster="`+c+`"}[3h]))`, func(l map[string]string) string { return l["version"] }); err == nil {
			for k := range m {
				if v["ontap"] == "" || k < v["ontap"] {
					v["ontap"] = k
				}
			}
		}
		cancel()
	}
	// The HA partner of the LUN's node (na_partner), for a takeover game.
	if c, n := v["na_cluster"], v["na_node"]; c != "" && n != "" && s.Metrics != nil {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if m, err := s.instant(qctx, `max by (cluster, node, ha_partner, state) (last_over_time(node_labels{cluster="`+c+`",node="`+n+`"}[3h]))`, func(l map[string]string) string { return l["ha_partner"] }); err == nil {
			for k := range m {
				if k != "" && (v["na_partner"] == "" || k < v["na_partner"]) {
					v["na_partner"] = k
				}
			}
		}
		cancel()
	}
	s.gameUsualVars(ctx, v)
	for k, x := range v {
		if x == "" {
			delete(v, k)
		}
	}
	return v, devs, have
}

// pcVars: the FI's MDS F port-channel the path lands on (NPV: the vHBA
// logs in by FDISC on it), as pc_switch, pc_channel, pc_member (one member
// port, never the channel itself: shutting the channel would cut the
// whole FI) and pc_member_1..16 (every member, for Sim rules that keep the
// channel and its members consistent). Paths with no port-channel keep
// what gameVars set.
func pcVars(ctx context.Context, t *topology.Snapshot, v map[string]string, main *topology.PathRow) {
	sw, ch := "", ""
	members := main.SwitchPCMembers
	if topology.IsPortChannel(main.SwitchPort) {
		sw, ch = main.Switch, main.SwitchPort
	}
	if ch == "" {
		for _, m := range main.FIUplinkMDS {
			if s, p, ok := strings.Cut(m, " "); ok && topology.IsPortChannel(p) {
				sw, ch, members = s, p, nil
				break
			}
		}
	}
	if ch == "" && v["pc_member"] != "" && topology.IsPortChannel(v["pc_member"]) {
		sw, ch = cmp.Or(v["pc_switch"], main.Switch), v["pc_member"]
	}
	if ch == "" {
		return
	}
	if len(members) == 0 && t != nil {
		if pcs, err := t.PortChannels(ctx); err == nil {
			for _, pc := range pcs.List {
				if pc.Switch == sw && pc.Name == ch {
					for _, m := range pc.Members {
						members = append(members, m.Port)
					}
				}
			}
		}
	}
	v["pc_switch"], v["pc_channel"] = sw, ch
	if len(members) == 0 {
		return
	}
	v["pc_member"] = members[0]
	for i, m := range members {
		if i >= 16 {
			break
		}
		v[fmt.Sprintf("pc_member_%d", i+1)] = m
	}
}

// gameReleases says which releases the commands were checked for, and what differs.
func gameReleases(v map[string]string, lab *gameday.Lab) []string {
	uses := map[string]bool{}
	for _, st := range slices.Concat(lab.Before, lab.Do, lab.Undo) {
		uses[st.Where] = true
	}
	var out []string
	if r := v["ontap"]; r != "" && uses["ONTAP CLI"] {
		out = append(out, "ONTAP "+cleanONTAP(r)+": the ONTAP commands here are the same on ONTAP 9.8 to 9.16 (admin privilege, no advanced mode).")
	}
	if r := v["nxos"]; r != "" && uses["MDS CLI"] {
		out = append(out, "NX-OS "+r+": the MDS commands here are the same on NX-OS 8.2 to 9.4. zone commit is only for enhanced zoning; with basic zoning leave it out. switchport speed takes only speeds the port's module supports (32G modules: 8000, 16000, 32000, auto).")
	}
	if r := v["esxi"]; r != "" && uses["PowerCLI (vCenter)"] {
		out = append(out, "ESXi "+r+": host changes go through vCenter only (vSphere Client or PowerCLI 12/13 connected to vCenter), nothing on the host's own shell.")
	}
	return out
}

func cleanONTAP(r string) string {
	if m := reONTAPVersion.FindString(r); m != "" {
		return m
	}
	return r
}

// gamePlan is what the setup screen shows for a scenario on a VM.
type gamePlan struct {
	Scenario gameday.Scenario `json:"scenario"`
	Story    string           `json:"story"`
	Fits     bool             `json:"fits"`
	VM       string           `json:"vm"` // vc/name: the VM SANset picked, or the one asked for
	Why      string           `json:"why,omitempty"`
	Vars     []GameVar        `json:"vars"`
	Lab      *gameday.Lab     `json:"lab,omitempty"`
	Missing  []string         `json:"missing,omitempty"`
	Warnings []string         `json:"warnings,omitempty"`
	Releases []string         `json:"releases,omitempty"`
	Devices  []GameDevice     `json:"devices"`
	NAA      string           `json:"naa"`
	Fabric   string           `json:"fabric"`
	Fabrics  []string         `json:"fabrics"`
	Objects  []string         `json:"objects"`
	// shares: the candidates for the scenario's Root (what shares the VM's
	// host, volume, storage group or pool); the root is picked at start.
	shares []topology.ShareRow
	// simVars: values a simulated game's rules use that the lab plan does
	// not list (every member of the FI's port-channel, the array port's
	// page), added to the run's vars at start.
	simVars map[string]string
}

// Why a case does not fit a VM, in words that name no answer: the plan is
// read before the game, and "needs other LUNs in its NetApp volume" or
// "needs a PowerMax storage group" would say where to look.
const (
	whySim   = "This one has no simulated version: play it in the lab."
	whyLab   = "This one cannot be made safely on test gear: play it simulated."
	whyNeigh = "This case needs a VM with more neighbours around it than this one has: pick another test VM."
	whyBusy  = "SANset already sees something off on this VM's path, so a simulated problem would mix with a real one: pick a test VM whose path is quiet"
)

func (s *Server) buildPlan(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, d *topology.VMDetail, naa, fabric string, typed map[string]string, mode string) *gamePlan {
	offPlatform := ""
	if naa == "" {
		naa = platformDevice(sc, d) // a NetApp case on the VM's NetApp disk, its datastore first
		if naa == "" && platformNamed(sc) != "" {
			offPlatform = platformNamed(sc)
		}
	}
	v, devs, have := s.gameVars(ctx, t, d, naa, fabric)
	p := &gamePlan{Scenario: publicScenario(sc), Devices: devs, NAA: v["naa"], Fabric: v["fabric"], Fits: true}
	if offPlatform != "" {
		// A VM the player chose by hand with no disk on the case's platform.
		p.Fits, p.Why = false, "this VM has no disk on "+offPlatform+": pick a VM whose disk sits there"
		return p
	}
	p.simVars = map[string]string{}
	for k, x := range v {
		if strings.HasPrefix(k, "pc_member_") || k == "target_fe" || k == "target_array" {
			p.simVars[k] = x
		}
	}
	for _, r := range d.Paths {
		if r.Fabric != "" && !slices.Contains(p.Fabrics, r.Fabric) && r.NAA == v["naa"] {
			p.Fabrics = append(p.Fabrics, r.Fabric)
		}
	}
	sort.Strings(p.Fabrics)
	var lack []string
	for _, pl := range sc.Platforms {
		if !have[pl] {
			lack = append(lack, needWords[pl])
		}
	}
	if v["fi"] == "" && scenarioNames(sc, "fi") {
		lack = append(lack, needWords["ucs-fi"])
	}
	// Names the ticket and the fix use that the VM's path must give.
	for _, k := range gameday.VarNames(sc.Story + " " + sc.Fix) {
		if v[k] == "" && needWords[k] != "" {
			lack = append(lack, needWords[k])
		}
	}
	if len(lack) > 0 {
		p.Fits, p.Why = false, "This case needs "+strings.Join(lack, ", and ")+"; this VM's path has not. Let SANset pick, or pick a VM that has it."
	}
	if mode == "sim" && !sc.HasSim {
		p.Fits, p.Why = false, whySim
	}
	// A simulated problem on the VM's device (its LUN's queue, latency) needs
	// a device: a VM whose disks map to no LUN has nothing to set it on.
	if mode == "sim" && p.Fits && v["naa"] == "" && simUses(sc, "naa") {
		p.Fits, p.Why = false, "This case needs a VM disk that maps to a LUN SANset knows; this VM's disks map to none. Let SANset pick, or pick another VM."
	}
	// A case whose clues read the "ESXi latency" step (QAVG, DQLEN) sets
	// numbers on the series Aria already has: the device must be one the host
	// reports and one of the VM's own disks, or the step never shows it.
	if mode == "sim" && p.Fits && slices.ContainsFunc(sc.Clues, func(c gameday.Clue) bool { return c.Hop == "host-esx" }) && !s.esxReportsLUN(ctx, d, v["naa"]) {
		p.Fits, p.Why = false, "This case needs the host's own per-disk numbers (Aria) for the VM's disk; the host reports none for it. Let SANset pick, or pick another VM."
	}
	if mode == "lab" && sc.Lab == nil {
		p.Fits, p.Why = false, whyLab
	}
	if sc.Root != nil && p.Fits {
		p.shares = s.gameShares(ctx, t, sc.Root.Kind, v)
		k, _ := gameday.RootKindOf(sc.Root.Kind)
		if len(p.shares) < max(k.Min, 2) || !slices.ContainsFunc(p.shares, func(x topology.ShareRow) bool { return !x.NotRoot }) {
			p.Fits, p.Why = false, whyNeigh
		}
	}
	// A VM whose path SANset already finds off before the game mixes its
	// real trouble with the game's numbers: say so (unblinded diagnosis).
	// A simulated game refuses it: its ticket ("the array is idle") and
	// SANset's own verdict would be wrong from the start.
	if p.Fits {
		if off := s.pathTrouble(t, d); len(off) > 0 {
			if mode == "sim" && !allowsBusy(ctx) {
				p.Fits, p.Why = false, whyBusy+" ("+strings.Join(firstN(off, 3), "; ")+")."
			} else if mode == "sim" {
				p.Warnings = append(p.Warnings, "Every VM SANset tried here already shows something off on its path; this one has the least ("+strings.Join(firstN(off, 3), "; ")+
					"). The game's numbers come on top of it: read the times and the What changed rows.")
			} else {
				p.Warnings = append(p.Warnings, "SANset already sees something off on this VM's path ("+strings.Join(firstN(off, 3), "; ")+
					"): the game's numbers would mix with it. A VM with a quiet path makes a fairer game.")
			}
		}
	}
	// Values typed on the page, and the defaults of the ones read off the gear.
	all := map[string]string{}
	for k, x := range v {
		all[k] = x
	}
	if sc.Lab != nil {
		for _, a := range sc.Lab.Asks {
			def, _ := gameday.Fill(a.Default, v)
			val := cmp.Or(strings.TrimSpace(typed[a.Key]), v[a.Key], def)
			all[a.Key] = val
			from := "you"
			if v[a.Key] != "" && typed[a.Key] == "" {
				from = "sanset" // read by SANset (the active zoneset): the person checks it in Before
			}
			p.Vars = append(p.Vars, GameVar{Key: a.Key, Label: a.Label, Value: val, From: from, Hint: a.Hint})
		}
	}
	for k, x := range typed { // a person may correct a value SANset read
		if x = strings.TrimSpace(x); x != "" && gameVarLabels[k] != "" {
			all[k] = x
		}
	}
	keys := make([]string, 0, len(gameVarLabels))
	for k := range gameVarLabels {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return gameVarOrder(keys[i]) < gameVarOrder(keys[j]) })
	var known []GameVar
	asked := map[string]bool{}
	if sc.Lab != nil {
		for _, a := range sc.Lab.Asks {
			asked[a.Key] = true
		}
	}
	for _, k := range keys {
		if all[k] != "" && !asked[k] {
			from := "sanset"
			if typed[k] != "" && typed[k] != v[k] {
				from = "you"
			}
			known = append(known, GameVar{Key: k, Label: gameVarLabels[k], Value: all[k], From: from})
		}
	}
	p.Vars = append(known, p.Vars...)
	p.Story, _ = gameday.Fill(sc.Story, all)
	p.Objects = gameObjects(sc, all)
	if mode == "lab" && sc.Lab != nil {
		lab := *sc.Lab
		var m1, m2, m3 []string
		lab.Before, m1 = gameday.FillSteps(sc.Lab.Before, all)
		lab.Do, m2 = gameday.FillSteps(sc.Lab.Do, all)
		lab.Undo, m3 = gameday.FillSteps(sc.Lab.Undo, all)
		lab.Safety = nil
		for _, x := range sc.Lab.Safety {
			f, _ := gameday.Fill(x, all)
			lab.Safety = append(lab.Safety, f)
		}
		for _, k := range slices.Concat(m1, m2, m3) {
			if !slices.Contains(p.Missing, k) {
				p.Missing = append(p.Missing, k)
			}
		}
		for _, k := range sc.Lab.Needs {
			if all[k] == "" && !slices.Contains(p.Missing, k) {
				p.Missing = append(p.Missing, k)
			}
		}
		p.Lab = &lab
		p.Releases = gameReleases(all, sc.Lab)
	}
	// Safety: names that do not look like test gear, and what else the change touches.
	names := []string{d.Name, d.Host}
	for _, k := range []string{"na_cluster", "na_svm", "na_volume", "switch"} {
		if slices.ContainsFunc(gameObjectKeys(sc), func(x string) bool { return x == k }) && all[k] != "" {
			names = append(names, all[k])
		}
	}
	if mode == "lab" && !gameday.TestNames(names...) {
		p.Warnings = append(p.Warnings, "None of "+strings.Join(names, ", ")+" looks like test gear (test, lab, dev...). Check the names before you run anything.")
	}
	if mode == "lab" && len(d.SharedDatastoreVMs) > 0 && slices.ContainsFunc(sc.Platforms, func(x string) bool { return x == "netapp" || x == "pmax" || x == "pflex" }) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d other VMs use this LUN (%s): they feel the problem too.", len(d.SharedDatastoreVMs), strings.Join(firstN(d.SharedDatastoreVMs, 5), ", ")))
	}
	if mode == "lab" && all["switch"] != "" && slices.Contains(gameObjectKeys(sc), "port") {
		if im, err := t.Impact(ctx, "port", all["switch"]+"/"+all["port"]); err == nil {
			var others []string
			for _, x := range slices.Concat(im.LoseAccess, im.LoseRedundancy) {
				if x.Name != d.Name && !slices.Contains(others, x.Name) {
					others = append(others, x.Name)
				}
			}
			if len(others) > 0 {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Port %s on %s also carries %d other VMs (%s).", all["port"], all["switch"], len(others), strings.Join(firstN(others, 5), ", ")))
			}
		}
	}
	return p
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(slices.Clone(s[:n]), "…")
	}
	return s
}

func gameVarOrder(k string) int {
	order := []string{"vm", "vc", "vc_host", "host", "esxi", "cluster", "datastore", "naa", "na_cluster", "ontap", "na_svm", "na_volume", "na_lun", "na_path", "na_node", "na_aggr", "lif_owner_a", "lif_owner_b",
		"fabric", "switch", "nxos", "port", "vsan", "zoneset", "zone", "hba_wwpn", "target_wwpn", "array_switch", "array_port", "pc_switch", "pc_channel", "pc_member", "fi", "other_switch", "other_port", "pmax_array", "pmax_sg", "pf_system", "pf_pool", "pf_volume"}
	if i := slices.Index(order, k); i >= 0 {
		return i
	}
	return len(order)
}

// gameObjectKeys are the vars that name what the scenario touches.
func gameObjectKeys(sc gameday.Scenario) []string {
	keys := []string{"vm"}
	if sc.Lab != nil {
		for _, st := range slices.Concat(sc.Lab.Do, sc.Lab.Undo) {
			for _, k := range gameday.VarNames(st.Cmd + " " + st.Say) {
				if gameVarLabels[k] != "" && !slices.Contains(keys, k) {
					keys = append(keys, k)
				}
			}
		}
	}
	return keys
}

// gameObjects names the test objects for the practice note.
func gameObjects(sc gameday.Scenario, v map[string]string) []string {
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	add("VM " + v["vm"])
	add("host " + v["host"])
	for _, k := range gameObjectKeys(sc) {
		switch k {
		case "na_path", "na_lun":
			add("LUN " + v["na_cluster"] + ":" + v["na_path"])
		case "na_aggr":
			add("aggregate " + v["na_cluster"] + ":" + v["na_aggr"])
		case "lif_owner_a", "lif_owner_b":
			add("LIF " + v[k])
		case "port":
			add("port " + v["switch"] + " " + v["port"])
		case "pc_member":
			add("port " + cmp.Or(v["pc_switch"], v["switch"]) + " " + v["pc_member"])
		case "zone":
			add("zone " + v["zone"])
		case "naa":
			add("device " + v["naa"])
		}
	}
	return slices.DeleteFunc(out, func(s string) bool { return strings.HasSuffix(s, " ") || strings.HasSuffix(s, ":") })
}

// publicScenario hides the answer (the player sees the story and title
// only). Lab says only that a lab version exists: its Wait ("after the next
// inventory sync") tells what kind of problem it is.
func publicScenario(sc gameday.Scenario) gameday.Scenario {
	return gameday.Scenario{ID: gameday.CaseID(sc.ID), Title: gameday.Codename(sc.ID), Story: sc.Story, Level: sc.Level, Platforms: sc.Platforms, Minutes: sc.Minutes, HasSim: sc.HasSim,
		Techs: gameday.SortedTechs(sc.Techs), Teaches: sc.Teaches,
		Lab: func() *gameday.Lab {
			if sc.Lab == nil {
				return nil
			}
			return &gameday.Lab{}
		}()}
}

// gameView is a run as its player or master sees it.
type gameView struct {
	Run      GameRun        `json:"run"`
	Title    string         `json:"title"`
	Level    string         `json:"level"`
	Story    string         `json:"story"`
	Par      int            `json:"par"`
	Hints    []gameday.Clue `json:"hints"` // the clues so far; the last clue's answer stays hidden
	HintsMax int            `json:"hints_max"`
	FixOpts  []fixChoice    `json:"fix_options"`
	Reveal   *gameReveal    `json:"reveal,omitempty"`
	Lab      *gameday.Lab   `json:"lab,omitempty"` // undo steps for Stop (lab)
	IsMaster bool           `json:"is_master"`
	RootAsk  string         `json:"root_ask,omitempty"` // the question about the exact root; choices in run.roots
}

type gameReveal struct {
	Title    string   `json:"title"` // the case's real name
	Root     string   `json:"root,omitempty"`
	Cause    string   `json:"cause"`
	CauseTxt string   `json:"cause_text"`
	Where    string   `json:"where"`
	Fix      string   `json:"fix"`
	Explain  string   `json:"explain"`
	Teaches  string   `json:"teaches,omitempty"` // the skill the case trains
	Techs    []string `json:"techs,omitempty"`   // cause first
	Herrings []string `json:"herrings,omitempty"`
	// Walkthrough: every clue, page by page, to the answer.
	Walkthrough []gameday.Clue `json:"walkthrough"`
}

func (s *Server) gameViewOf(r GameRun, user string) gameView {
	sc, _ := gameday.Get(r.Scenario)
	open := r.End != nil || (r.Master != "" && r.Master == user)
	if !open { // the player sees a codename and no hint of the root until the game ends
		r.Vars = maps.Clone(r.Vars)
		for k := range r.Vars {
			if k == "root" || strings.HasPrefix(k, "root_") {
				delete(r.Vars, k)
			}
		}
	}
	if r.Lab != nil && !open && r.Master != "" { // a player set up by a master sees only that changes are on, not which
		r.Lab = &GameLabRun{UndoAt: r.Lab.UndoAt}
	}
	v := gameView{Run: r, Title: gameday.Codename(sc.ID), Level: sc.Level, Par: sc.Minutes, HintsMax: len(sc.Clues), IsMaster: r.Master != "" && r.Master == user}
	v.Story, _ = gameday.Fill(sc.Story, r.Vars)
	if sc.Root != nil {
		v.RootAsk = "Pick the exact root" // the same words for every case: the question must not say what it is
		if len(r.RootVMs) > 0 {
			v.RootAsk = "Pick the exact root, then the VM behind it"
		}
	}
	if !open { // the player sees only the VM and its host: the other test objects would point at the answer
		r.Objects = slices.DeleteFunc(slices.Clone(r.Objects), func(o string) bool {
			return !strings.HasPrefix(o, "VM ") && !strings.HasPrefix(o, "host ")
		})
		v.Run.Objects = r.Objects
	}
	clues := gameday.FillClues(sc.Clues, r.Vars)
	for i := 0; i < r.Hints && i < len(clues); i++ {
		h := clues[i]
		if i == len(clues)-1 {
			h.Means = "" // that is the answer: shown once the game ends
		}
		v.Hints = append(v.Hints, h)
	}
	v.FixOpts = fixOptions(sc, r.ID)
	if r.End != nil || v.IsMaster {
		explain, _ := gameday.Fill(sc.Explain, r.Vars)
		v.Reveal = &gameReveal{Title: sc.Title, Root: rootWas(sc, r), Cause: sc.Cause, CauseTxt: gameday.CauseName(sc.Cause), Where: sc.Where, Fix: sc.Fix, Explain: explain, Teaches: sc.Teaches, Techs: sc.Techs, Herrings: sc.Herrings, Walkthrough: clues}
	}
	if r.Mode == "lab" && sc.Lab != nil && (r.End != nil || v.IsMaster || r.Master == "") {
		lab := gameday.Lab{Wait: sc.Lab.Wait}
		lab.Undo, _ = gameday.FillSteps(sc.Lab.Undo, r.Vars)
		if v.IsMaster || r.Master == "" {
			lab.Before, _ = gameday.FillSteps(sc.Lab.Before, r.Vars)
			lab.Do, _ = gameday.FillSteps(sc.Lab.Do, r.Vars)
			for _, x := range sc.Lab.Safety {
				f, _ := gameday.Fill(x, r.Vars)
				lab.Safety = append(lab.Safety, f)
			}
		}
		v.Lab = &lab
	}
	if !open {
		hideRun(&v.Run)
	}
	return v
}

// hideRun: what a player's running game sends, seen in the browser's network
// tab, must not name the answer. The scenario shows as its case id, and of the
// values only the VM and its host stay (the device, fabric, array port, LUN,
// volume... point at the cause). The story and hints are filled before this.
// The game master, and everyone after the game ends, get the run whole.
func hideRun(r *GameRun) {
	r.Scenario = gameday.CaseID(r.Scenario)
	r.NAA, r.Fabric = "", ""
	vars := map[string]string{}
	for _, k := range []string{"vm", "vc", "host"} {
		if x, ok := r.Vars[k]; ok {
			vars[k] = x
		}
	}
	r.Vars = vars
}

// fixChoice is one fix the player picks from. Group is where the fix is
// done (the page's fix groups: "VM, ESXi host and vCenter", "Fabric,
// cabling and UCS", "NetApp", "PowerMax", "PowerFlex"), Platform the case
// platform it belongs to (netapp, pmax, pflex, fc): web/src/gdtext.ts reads both.
type fixChoice struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	Group    string `json:"group,omitempty"`
	Platform string `json:"platform,omitempty"`
}

var fixGroupNames = map[string]string{"vm": "VM, ESXi host and vCenter", "fabric": "Fabric, cabling and UCS", "netapp": "NetApp", "pmax": "PowerMax", "pflex": "PowerFlex"}

// casePlatform is a case's platform for the fix choices: its array
// (netapp, pmax, pflex), or fc for the host, fabric and UCS cases.
func casePlatform(sc gameday.Scenario) string {
	for _, p := range []string{"netapp", "pmax", "pflex"} {
		if slices.Contains(sc.Platforms, p) {
			return p
		}
	}
	return "fc"
}

// fixAt is where a case's fix is done (Scenario.FixAt, else from its layer and platform).
func fixAt(sc gameday.Scenario) string {
	if sc.FixAt != "" {
		return sc.FixAt
	}
	switch sc.Where {
	case "guest", "host":
		return "vm"
	case "fi", "switch":
		return "fabric"
	}
	if p := casePlatform(sc); p != "fc" {
		return p
	}
	return "fabric"
}

// nearCauses are the causes a case accepts besides its own (Accept, AcceptFull).
func nearCauses(sc gameday.Scenario) []string {
	return slices.Concat([]string{sc.Cause}, sc.Accept, sc.AcceptFull)
}

// fixOptions: the right fix and five others, in an order fixed per run.
// Decoys: three from the case's own platform (the two closest always, one
// more per run) and two from other platforms, so the platform alone does
// not point at the answer. A case whose cause this one accepts (its own
// cause, Accept, AcceptFull) has a fix that is fair here too: never a decoy.
// A decoy that repeats a telling word of the ticket (gameday.TicketWords)
// would pull the wrong way: never offered either.
func fixOptions(sc gameday.Scenario, seed string) []fixChoice {
	type cand struct {
		o gameday.Scenario
		w int
	}
	near := nearCauses(sc)
	plat := casePlatform(sc)
	var same, other []cand
	var fixes []string
	for _, o := range gameday.All() {
		if o.ID == sc.ID || o.Fix == sc.Fix || slices.Contains(fixes, o.Fix) || slices.Contains(near, o.Cause) || gameday.RepeatsTicket(sc.Story, o.Fix) != "" {
			continue
		}
		fixes = append(fixes, o.Fix)
		w := 0
		if o.Where == sc.Where {
			w++
		}
		if fixAt(o) == fixAt(sc) {
			w++
		}
		if slices.Contains(o.Accept, sc.Cause) || slices.Contains(o.AcceptFull, sc.Cause) {
			w += 3 // a case that takes this cause as near: its fix is the most tempting wrong one
		}
		if casePlatform(o) == plat {
			same = append(same, cand{o, w})
		} else {
			other = append(other, cand{o, w})
		}
	}
	h := fnv.New32a()
	_, _ = io.WriteString(h, seed)
	n := int(h.Sum32())
	byW := func(c []cand) { sort.SliceStable(c, func(i, j int) bool { return c[i].w > c[j].w }) }
	byW(same)
	byW(other)
	opts := []gameday.Scenario{sc}
	take := func(pool []cand, k int) []cand { // pool[k] into opts
		opts = append(opts, pool[k].o)
		return slices.Delete(slices.Clone(pool), k, k+1)
	}
	for i := 0; i < 2 && len(same) > 0; i++ {
		same = take(same, 0)
	}
	if len(same) > 0 {
		same = take(same, n%min(len(same), 4))
	}
	other = other[:min(len(other), 8)]
	for i := 0; len(opts) < 6 && len(other) > 0; i++ {
		other = take(other, (n/3+i*7)%len(other))
	}
	for len(opts) < 6 && len(same) > 0 { // few cases on this platform: more of its own
		same = take(same, 0)
	}
	// a shuffle fixed per run: no place in the list gives the right one away
	x := uint32(n)
	for i := len(opts) - 1; i > 0; i-- {
		x = x*1664525 + 1013904223
		j := int(x>>8) % (i + 1)
		opts[i], opts[j] = opts[j], opts[i]
	}
	out := make([]fixChoice, len(opts))
	for i, o := range opts {
		out[i] = fixChoice{Value: fmt.Sprint(i), Label: o.Fix, Group: fixGroupNames[fixAt(o)], Platform: casePlatform(o)}
	}
	return out
}

// Root points: the exact root is worth 35; with a second step (the VM
// behind the object) the object alone earns rootObjPts.
const (
	rootPts    = 35
	rootObjPts = 20
)

// scoreAnswer scores an answer: cause 50, where 25, fix 25, 10 off per
// hint, up to 20 more for solving inside the par time. A case with a Root:
// cause 35, where 15, root 35, fix 15. The rule is "cause = mechanism,
// root = who" (docs/gamedays.md): a cause in AcceptFull is another fair
// name for the mechanism and earns the full cause points when the root is
// right; without the right root it counts as near (half), as Accept does.
func scoreAnswer(sc gameday.Scenario, r GameRun, a GameAnswer) *GameScore {
	g := &GameScore{Max: 120, Minutes: a.At.Sub(r.Start).Minutes()}
	rootObj := sc.Root != nil && a.Root != "" && rootNamed(sc, r, a.Root)
	rootName := r.Vars["root"]
	if rootObj {
		rootName = a.Root
	}
	vmStep := sc.Root != nil && len(r.RootVMs) > 0
	g.RootVMOK = vmStep && a.RootVM != "" && (a.RootVM == r.Vars["root_vc"]+"/"+r.Vars["root_vm"] || a.RootVM == r.Vars["root_vm"])
	g.RootOK = rootObj && (!vmStep || g.RootVMOK)
	g.CauseOK = a.Cause == sc.Cause
	byRoot := !g.CauseOK && rootObj && slices.Contains(sc.AcceptFull, a.Cause)
	g.CauseOK = g.CauseOK || byRoot
	g.CauseNear = !g.CauseOK && a.Cause != "" && (slices.Contains(sc.Accept, a.Cause) || slices.Contains(sc.AcceptFull, a.Cause))
	g.WhereOK = a.Where == sc.Where || slices.Contains(sc.AcceptWhere, a.Where)
	for _, o := range fixOptions(sc, r.ID) {
		if o.Value == a.Fix || o.Label == a.Fix { // the choice's value, or its words (a scripted player)
			g.FixOK = o.Label == sc.Fix
		}
	}
	add := func(ok bool, pts int, yes, no string) {
		if ok {
			g.Points += pts
			g.Lines = append(g.Lines, fmt.Sprintf("+%d %s", pts, yes))
		} else {
			g.Lines = append(g.Lines, "+0 "+no)
		}
	}
	pc, pw, pf := 50, 25, 25
	if sc.Root != nil { // naming the exact root is worth the most
		pc, pw, pf = 35, 15, 15
	}
	switch {
	case g.CauseNear: // a symptom of the root or a vaguer name for it: half
		g.Points += pc / 2
		g.Lines = append(g.Lines, fmt.Sprintf("+%d close: %s is what you see, the root cause was %s", pc/2, gameday.CauseName(a.Cause), gameday.CauseName(sc.Cause)))
	case byRoot:
		add(true, pc, "the cause ("+gameday.CauseName(a.Cause)+" names the same mechanism, and you found who)", "")
	default:
		add(g.CauseOK, pc, "the cause", "the cause was "+gameday.CauseName(sc.Cause))
	}
	add(g.WhereOK, pw, "where it was", "it was in: "+layerName(sc.Where))
	switch {
	case sc.Root == nil:
	case !vmStep:
		add(g.RootOK, rootPts, "the exact root ("+rootName+")", "the root was "+rootWas(sc, r))
	default:
		add(rootObj, rootObjPts, "the root ("+rootName+")", "the root was "+rootWas(sc, r))
		add(rootObj && g.RootVMOK, rootPts-rootObjPts, "the VM behind it ("+r.Vars["root_vm"]+")", "the VM behind it was "+r.Vars["root_vm"])
	}
	add(g.FixOK, pf, "the fix", "the fix: "+sc.Fix)
	if r.Hints > 0 {
		g.Points -= 10 * r.Hints
		g.Lines = append(g.Lines, fmt.Sprintf("-%d for %d hint%s", 10*r.Hints, r.Hints, plural(r.Hints)))
	}
	if g.CauseOK && g.WhereOK && g.FixOK && (sc.Root == nil || g.RootOK) && sc.Minutes > 0 && g.Minutes <= float64(sc.Minutes) { // speed only counts for a full answer
		bonus := int(20 * (1 - g.Minutes/float64(sc.Minutes)))
		if bonus > 0 {
			g.Points += bonus
			took := "under a minute"
			if m := int(g.Minutes + 0.5); m >= 1 {
				took = fmt.Sprintf("%d minute%s", m, plural(m))
			}
			g.Lines = append(g.Lines, fmt.Sprintf("+%d solved in %s (par %d minutes)", bonus, took, sc.Minutes))
		}
	}
	if r.Blind {
		g.Max += 20
		if g.CauseOK {
			g.Points += 20
			g.Lines = append(g.Lines, "+20 detective: found without SANset's verdict")
		}
	}
	g.Points = max(g.Points, 0)
	return g
}

// rootNamed: the answer is the game's root, or one the scenario counts as
// the root just as well (Root.Also).
func rootNamed(sc gameday.Scenario, r GameRun, ans string) bool {
	if ans == r.Vars["root"] {
		return true
	}
	if sc.Root == nil {
		return false
	}
	for _, x := range sc.Root.Also {
		if v, miss := gameday.Fill(x, r.Vars); len(miss) == 0 && v == ans {
			return true
		}
	}
	return false
}

// rootWas names the root (and the ones that count as well) for the scorecard.
func rootWas(sc gameday.Scenario, r GameRun) string {
	names := []string{r.Vars["root"]}
	if sc.Root != nil {
		for _, x := range sc.Root.Also {
			if v, miss := gameday.Fill(x, r.Vars); len(miss) == 0 && !slices.Contains(names, v) {
				names = append(names, v)
			}
		}
	}
	return strings.Join(names, " or ")
}

func layerName(k string) string {
	for _, l := range gameday.Layers {
		if l.Value == k {
			return l.Label
		}
	}
	return k
}

// gameShares lists a root kind's candidates for the game vars v (gameVars):
// topology.GameShares, or for aggr-disk the aggregate's disks.
func (s *Server) gameShares(ctx context.Context, t *topology.Snapshot, kind string, v map[string]string) []topology.ShareRow {
	if kind == "aggr-disk" {
		return s.aggrDisks(ctx, v)
	}
	rows, _ := t.GameShares(ctx, kind, v, 60)
	return rows
}

// aggrDisks: the disks of the game's aggregate, from Harvest's disk_busy
// (labels disk and aggr, or a raid_group under it); without those, 24
// made-up shelf.bay names fixed per aggregate (the Sim adds their series
// with gameday rootAndPeers, so the per-disk table lists the same ones).
func (s *Server) aggrDisks(ctx context.Context, v map[string]string) []topology.ShareRow {
	c, a := v["na_cluster"], v["na_aggr"]
	if c == "" || a == "" {
		return nil
	}
	var names []string
	if s.Metrics != nil {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		m, err := s.instant(qctx, `max by (disk, aggr, raid_group) (last_over_time(disk_busy{cluster="`+c+`"}[2h]))`, func(l map[string]string) string {
			if l["aggr"] == a || strings.Contains(l["raid_group"], "/"+a+"/") {
				return l["disk"]
			}
			return ""
		})
		cancel()
		if err == nil {
			for k := range m {
				if k != "" {
					names = append(names, k)
				}
			}
		}
	}
	if len(names) < 3 {
		h := fnv.New32a()
		_, _ = io.WriteString(h, c+"/"+a)
		shelf := 10 + int(h.Sum32()%20)
		names = nil
		for bay := range 24 {
			names = append(names, fmt.Sprintf("1.%d.%d", shelf, bay))
		}
	}
	sort.Strings(names)
	out := make([]topology.ShareRow, 0, len(names))
	for _, n := range names {
		out = append(out, topology.ShareRow{Obj: n, Container: a, Extra: map[string]string{"root_aggr": a}})
	}
	return out
}

// pathTrouble: what SANset's own (unblinded) diagnosis of the VM already
// marks warn or bad on its path before any game ("layer: item").
func (s *Server) pathTrouble(t *topology.Snapshot, d *topology.VMDetail) (out []string) {
	if s.Metrics == nil || t == nil {
		return nil
	}
	q := s.quiet()
	if e, ok := q.known(d.VC, d.Name); ok {
		return e.Off // diagnosed for a game a few minutes ago (gameday_quiet.go)
	}
	dg, err := s.cachedDiagnosisOpt(t, fmt.Sprintf("gameplan-%p", t), d.VC, d.Name, true)
	if err != nil || dg == nil {
		return nil
	}
	defer func() {
		q.put(&quietEntry{VC: d.VC, Name: d.Name, Site: q.siteOf(t, d.VC), Cluster: d.Cluster, Busy: len(out) > 0, Off: out, Has: pathHas(d), At: time.Now()})
	}()
	for _, h := range dg.Hops {
		for _, it := range h.Items {
			if it.Status == "bad" || it.Status == "warn" {
				if x := cmp.Or(h.Layer, h.Key) + ": " + it.Name; !slices.Contains(out, x) {
					out = append(out, x)
				}
			}
		}
	}
	return out
}

// pickRoot chooses the game's exact root among the plan's candidates (a
// value typed as "root" wins when it is one of them; a NotRoot candidate is
// never the root), fills the root vars for the Sim rules and the answer
// (root, root_vm, root_vc, root_naa, root_ds, root_container, the kind's
// extras, root_peer_1..7: the other objects offered), and offers the
// player up to 8 choices with the root among them, in an order fixed per
// run. Kinds with a VM step (gameday.RootKind.VMStep) also get run.root_vms:
// the VMs on the root and on the other choices, the game VM among them.
func pickRoot(g *GameRun, kind string, shares []topology.ShareRow, typed string) {
	if len(shares) == 0 {
		return
	}
	h := fnv.New32a()
	_, _ = io.WriteString(h, g.ID)
	n := int(h.Sum32())
	var can []int
	for i, x := range shares {
		if !x.NotRoot {
			can = append(can, i)
		}
	}
	if len(can) == 0 {
		for i := range shares {
			can = append(can, i)
		}
	}
	at := can[n%len(can)]
	for _, i := range can {
		if x := shares[i]; typed != "" && (x.Obj == typed || x.VM == typed) {
			at = i
		}
	}
	root := shares[at]
	// the root VM: one of the VMs that use it (never the game's), fixed per run
	rvc, rvm := root.VC, root.VM
	if len(root.Users) > 1 {
		u := root.Users[(n/7)%len(root.Users)]
		rvc, rvm = u.VC, u.Name
	}
	for _, u := range root.Users {
		if typed != "" && u.Name == typed {
			rvc, rvm = u.VC, u.Name
		}
	}
	g.Vars["root"], g.Vars["root_vm"], g.Vars["root_vc"] = root.Obj, rvm, rvc
	g.Vars["root_naa"], g.Vars["root_ds"], g.Vars["root_container"] = root.NAA, root.Datastore, root.Container
	for k, x := range root.Extra {
		g.Vars[k] = x
	}
	for k, x := range g.Vars {
		if x == "" && strings.HasPrefix(k, "root") {
			delete(g.Vars, k)
		}
	}
	pick := []topology.ShareRow{root}
	for i := 1; len(pick) < 8 && i < len(shares); i++ { // the next ones after the root, wrapping
		pick = append(pick, shares[(at+i)%len(shares)])
	}
	// The VM's own LUN, volume or the VM itself is a choice too (never the
	// root): a list of only the others would say "it is not yours".
	own := ownShare(g.Vars, kind)
	if own.Obj != "" && !slices.ContainsFunc(pick, func(x topology.ShareRow) bool { return x.Obj == own.Obj }) {
		if len(pick) >= 8 {
			pick = pick[:7]
		}
		pick = append(pick, own)
	}
	// a shuffle fixed per run (Fisher-Yates on the run's hash): no place in the list gives the root away
	x := uint32(n)
	shuffle := func(k int, swap func(i, j int)) {
		for i := k - 1; i > 0; i-- {
			x = x*1664525 + 1013904223
			swap(i, int(x>>8)%(i+1))
		}
	}
	shuffle(len(pick), func(i, j int) { pick[i], pick[j] = pick[j], pick[i] })
	peer := 0
	for _, x := range pick {
		label := x.Obj
		switch {
		case x.Datastore != "" && x.Datastore != x.Obj:
			label += " (datastore " + x.Datastore + ")"
		case x.VM != "" && x.VM != x.Obj && kind != "array-sg" && kind != "node-volume-efficiency":
			label += " (VM " + x.VM + ")"
		}
		g.Roots = append(g.Roots, gameday.Choice{Value: x.Obj, Label: label})
		if x.Obj != root.Obj && x.Obj != own.Obj && peer < 7 {
			peer++
			g.Vars[fmt.Sprintf("root_peer_%d", peer)] = x.Obj
		}
	}
	// The second step: which VM on the root object. Its VMs, the first VM
	// of each other choice, and the game VM itself, by name only.
	if k, _ := gameday.RootKindOf(kind); k.VMStep && rvm != "" {
		var vms []gameday.Choice
		addVM := func(vc, vm string) {
			if vm == "" || len(vms) >= 8 || slices.ContainsFunc(vms, func(c gameday.Choice) bool { return c.Value == vc+"/"+vm }) {
				return
			}
			vms = append(vms, gameday.Choice{Value: vc + "/" + vm, Label: vm})
		}
		addVM(rvc, rvm)
		for _, u := range root.Users {
			addVM(u.VC, u.Name)
		}
		addVM(g.Vars["vc"], g.Vars["vm"])
		for _, x := range pick {
			if x.Obj != root.Obj && len(x.Users) > 0 {
				addVM(x.Users[0].VC, x.Users[0].Name)
			}
		}
		shuffle(len(vms), func(i, j int) { vms[i], vms[j] = vms[j], vms[i] })
		g.RootVMs = vms
	}
}

// ownShare is the game VM's own object of a root kind, as a root choice.
func ownShare(v map[string]string, kind string) topology.ShareRow {
	switch kind {
	case "host-vm", "device-vm", "arrayport-vm":
		return topology.ShareRow{Obj: v["vm"], VM: v["vm"]}
	case "volume-lun":
		return topology.ShareRow{Obj: v["na_lun"], VM: v["vm"], Datastore: v["datastore"]}
	case "aggr-volume", "node-volume-efficiency":
		return topology.ShareRow{Obj: v["na_volume"], VM: v["vm"]}
	case "pool-volume":
		return topology.ShareRow{Obj: v["pf_volume"], VM: v["vm"], Datastore: v["datastore"]}
	case "array-sg":
		return topology.ShareRow{Obj: v["pmax_sg"], VM: v["vm"]}
	}
	return topology.ShareRow{}
}

// rootObjectVars adds what is under the picked root (topology.GameRootVars:
// root_host, root_na_*, root_pmax_*, root_pf_*) to the run's vars, for
// gameday.rootLoad; a var already set stays.
func rootObjectVars(ctx context.Context, t *topology.Snapshot, g *GameRun) {
	if g.Vars["root"] == "" || t == nil {
		return
	}
	for k, x := range t.GameRootVars(ctx, g.Vars["root_naa"], g.Vars["root_vc"], g.Vars["root_vm"]) {
		if g.Vars[k] == "" {
			g.Vars[k] = x
		}
	}
}

// nvmeNS: an NVMe namespace's id (eui. or uuid.), not a SCSI LUN's naa.
func nvmeNS(id string) bool {
	return strings.HasPrefix(id, "eui.") || strings.HasPrefix(id, "uuid.")
}

// gameUsualVars reads the usual (7-day median) IOPS of the game's storage
// group, PowerFlex pool and VM into vars (pmax_sg_iops, pf_pool_wiops,
// vm_iops), for Sim rules sized to them (gameday.Rule.Of).
func (s *Server) gameUsualVars(ctx context.Context, v map[string]string) {
	if s.Metrics == nil {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	one := func(key, q string) {
		m, err := s.instant(qctx, q, func(map[string]string) string { return "" })
		if x, ok := m[""]; err == nil && ok && x > 0 && !math.IsNaN(x) && !math.IsInf(x, 0) {
			v[key] = strconv.FormatFloat(math.Round(x), 'f', -1, 64)
		}
	}
	med := func(m, sel string) string { return "max(quantile_over_time(0.5, " + m + sel + "[7d]))" }
	if v["pmax_sg"] != "" {
		one("pmax_sg_iops", med("sanset_powermax_storage_group_host_ios", "{array="+promQ(v["pmax_array"])+",id="+promQ(v["pmax_sg"])+"}"))
	}
	if v["pf_pool"] != "" {
		one("pf_pool_wiops", med("sanset_powerflex_pool_write_iops", "{system="+promQ(v["pf_system"])+",pool="+promQ(v["pf_pool"])+"}"))
	}
	vm := "{vc=" + promQ(v["vc"]) + ",vm=" + promQ(v["vm"]) + "}"
	one("vm_iops", "("+med("sanset_vm_read_iops", vm)+" + "+med("sanset_vm_write_iops", vm)+")")
}

// simUses: a simulated rule of the scenario names {{name}}.
func simUses(sc gameday.Scenario, name string) bool {
	for _, r := range sc.Sim {
		parts := append([]string{}, r.Query...)
		for _, x := range r.Labels {
			parts = append(parts, x)
		}
		for _, x := range parts {
			if slices.Contains(gameday.VarNames(x), name) {
				return true
			}
		}
	}
	return false
}

// esxHasLUN: the host reports per-LUN numbers for naa, and naa is the VM's
// datastore LUN or one of its RDMs (the devices the "ESXi latency" step shows).
// esxReportsLUN is esxHasLUN in one read: the host's per-LUN numbers for
// that one device, not the host's whole ESXi page (about 15 reads, 1 to 2 s
// at full scale, per VM the pick tries).
func (s *Server) esxReportsLUN(ctx context.Context, d *topology.VMDetail, naa string) bool {
	if naa == "" || (naa != d.DatastoreNAA && !slices.Contains(d.RDMs, naa)) {
		return false
	}
	sel := fmt.Sprintf("{vc=%s,host=%s,naa=%s}", pql(d.VC), pql(d.Host), pql(naa))
	q := "count(last_over_time(sanset_esx_lun_device_latency_ms" + sel + "[15m]) or last_over_time(sanset_esx_lun_total_latency_ms" + sel + "[15m]))"
	m, err := s.instant(ctx, q, func(map[string]string) string { return "" })
	if err != nil {
		return esxHasLUN(s.esxPathsMemo(ctx, d.VC, d.Host), d, naa)
	}
	return m[""] > 0
}

func esxHasLUN(p *ESXPaths, d *topology.VMDetail, naa string) bool {
	if p == nil || naa == "" || (naa != d.DatastoreNAA && !slices.Contains(d.RDMs, naa)) {
		return false
	}
	return slices.ContainsFunc(p.LUNs, func(l ESXLUN) bool { return l.NAA == naa })
}

// platformDevice: the VM's disk on the case's storage platform (NetApp LUN,
// PowerMax device, PowerFlex volume), the datastore before an RDM, so a
// NetApp case plays on the VM's NetApp datastore and never on a PowerMax
// disk next to it. "" when the case names no array platform (the default
// device order of gameVars then).
func platformDevice(sc gameday.Scenario, d *topology.VMDetail) string {
	var on func(p topology.PathRow) bool
	for _, pl := range sc.Platforms {
		switch pl {
		case "netapp":
			on = func(p topology.PathRow) bool { return p.NetApp != nil && !nvmeNS(p.NAA) }
		case "pmax":
			on = func(p topology.PathRow) bool { return len(p.StorageGroups) > 0 && !nvmeNS(p.NAA) }
		case "pflex":
			on = func(p topology.PathRow) bool { return p.PFVolume != "" }
		}
	}
	if on == nil {
		return ""
	}
	best := ""
	for _, p := range d.Paths {
		if p.NAA == "" || !on(p) {
			continue
		}
		if p.NAA == d.DatastoreNAA {
			return p.NAA
		}
		if best == "" {
			best = p.NAA
		}
	}
	return best
}

// platformNamed: the array platform a case plays on, in words ("" for none).
func platformNamed(sc gameday.Scenario) string {
	for _, pl := range sc.Platforms {
		switch pl {
		case "netapp":
			return "NetApp"
		case "pmax":
			return "PowerMax"
		case "pflex":
			return "PowerFlex"
		}
	}
	return ""
}

// needWords: what a case's platform asks of the VM's path, in words.
var needWords = map[string]string{
	"fc":     "a disk reached through an MDS switch port SANset reads (the host's HBA logs in there)",
	"ucs":    "a host behind a fabric interconnect, seen as a port-channel on the MDS",
	"ucs-fi": "a host on a UCS blade whose fabric interconnect SANset reads (UCS Central)",
	"netapp": "a disk on NetApp",
	"pmax":   "a disk on PowerMax",
	"pflex":  "a disk on PowerFlex",
	// vars a ticket names
	"na_igroup":    "a NetApp LUN mapped through an igroup that holds the host's HBA",
	"pmax_ig":      "a PowerMax device presented through a masking view whose initiator group holds the host's HBA",
	"array_switch": "an MDS switch port toward the array that SANset reads",
	"array_port":   "an MDS switch port toward the array that SANset reads",
}

// scenarioNames: the case's text or changes use {{name}}.
func scenarioNames(sc gameday.Scenario, name string) bool {
	tag := "{{" + name + "}}"
	if strings.Contains(sc.Story, tag) || strings.Contains(sc.Explain, tag) || strings.Contains(sc.Fix, tag) {
		return true
	}
	for _, c := range sc.Changes {
		if strings.Contains(c.Object, tag) {
			return true
		}
	}
	return false
}
