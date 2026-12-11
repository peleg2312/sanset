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
	"slices"
	"sort"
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
	Start   time.Time         `json:"start"`
	End     *time.Time        `json:"end,omitempty"`
	Status  string            `json:"status"` // running | solved | gave-up | stopped
	Hints   int               `json:"hints"`
	Blind   bool              `json:"blind,omitempty"` // detective game (simulated): SANset's verdict hidden
	Answer  *GameAnswer       `json:"answer,omitempty"`
	Score   *GameScore        `json:"score,omitempty"`
	Lab     *GameLabRun       `json:"lab_run,omitempty"` // lab mode: what it changed (gamelab.go)
}

// GameAnswer is what the player says it was.
type GameAnswer struct {
	Cause string    `json:"cause"`
	Root  string    `json:"root,omitempty"` // the exact thing behind it (scenarios with a Root)
	Where string    `json:"where"`
	Fix   string    `json:"fix"`
	At    time.Time `json:"at"`
}

// GameScore is the player's score.
type GameScore struct {
	Points  int  `json:"points"`
	Max     int  `json:"max"`
	CauseOK bool `json:"cause_ok"`
	WhereOK bool `json:"where_ok"`
	FixOK   bool `json:"fix_ok"`
	RootOK  bool `json:"root_ok"`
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

var gameVarLabels = map[string]string{
	"vm": "Test VM", "vc": "vCenter", "vc_host": "vCenter address", "host": "ESXi host", "cluster": "ESXi cluster", "datastore": "Datastore", "naa": "Device (NAA)",
	"na_cluster": "NetApp cluster", "na_svm": "SVM", "na_volume": "Volume", "na_lun": "LUN", "na_path": "LUN path", "na_node": "Node owning the LUN", "na_aggr": "Aggregate",
	"lif_owner_a": "LIF on the owning node, fabric A", "lif_owner_b": "LIF on the owning node, fabric B",
	"switch": "MDS switch (host side)", "port": "Switch port (host side)", "vsan": "VSAN", "zone": "Zone", "hba_wwpn": "Host HBA WWPN", "target_wwpn": "Array port WWPN",
	"array_switch": "MDS switch (array side)", "array_port": "Switch port (array side)", "fabric": "Fabric", "fi": "Fabric interconnect", "pc_member": "Port-channel member (MDS side)", "pc_switch": "MDS switch the FI uplinks land on",
	"other_switch": "Switch in the other fabric", "other_port": "Port in the other fabric",
	"pmax_array": "PowerMax array", "pmax_sg": "Storage group", "pf_system": "PowerFlex system", "pf_pool": "PowerFlex pool", "pf_volume": "PowerFlex volume",
	"nxos": "NX-OS release (switch)", "zoneset": "Active zoneset", "ontap": "ONTAP release (cluster)", "esxi": "ESXi build (host)",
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
		if main.UCSDomain != "" {
			v["fi"] = main.UCSDomain + " " + main.FISide
			if main.FIPortChannel != "" || len(main.FIUplinks) > 0 {
				have["ucs"] = true
			}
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
			}
		}
		for _, p := range rows {
			if p.Switch != "" && p.Fabric != main.Fabric && v["other_switch"] == "" {
				v["other_switch"], v["other_port"] = p.Switch, p.SwitchPort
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
		if len(p.StorageGroups) > 0 && v["pmax_sg"] == "" {
			have["pmax"] = true
			v["pmax_array"], v["pmax_sg"] = p.Array, p.StorageGroups[0]
		}
		if p.PFVolume != "" && v["pf_volume"] == "" {
			have["pflex"] = true
			v["pf_system"], v["pf_pool"], v["pf_volume"] = p.PFSystem, p.PFPool, p.PFVolume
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
	for k, x := range v {
		if x == "" {
			delete(v, k)
		}
	}
	return v, devs, have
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
}

var rootWords = map[string]string{"host-vm": "other VMs on its ESXi host", "volume-lun": "other LUNs in its NetApp volume", "aggr-volume": "other volumes on its NetApp aggregate",
	"sg-device": "other devices in its PowerMax storage group", "pool-volume": "other volumes in its PowerFlex pool", "own-disk": "several disks of its own"}

var platformWords = map[string]string{"netapp": "a NetApp LUN read through Harvest", "fc": "an FC path through a polled MDS switch",
	"pmax": "a PowerMax storage group", "pflex": "a PowerFlex volume", "ucs": "a UCS fabric interconnect port-channel"}

func (s *Server) buildPlan(ctx context.Context, t *topology.Snapshot, sc gameday.Scenario, d *topology.VMDetail, naa, fabric string, typed map[string]string, mode string) *gamePlan {
	v, devs, have := s.gameVars(ctx, t, d, naa, fabric)
	p := &gamePlan{Scenario: publicScenario(sc), Devices: devs, NAA: v["naa"], Fabric: v["fabric"], Fits: true}
	for _, r := range d.Paths {
		if r.Fabric != "" && !slices.Contains(p.Fabrics, r.Fabric) && r.NAA == v["naa"] {
			p.Fabrics = append(p.Fabrics, r.Fabric)
		}
	}
	sort.Strings(p.Fabrics)
	for _, pl := range sc.Platforms {
		if !have[pl] {
			p.Fits, p.Why = false, "This game needs "+platformWords[pl]+", and this VM's disk has none: pick a test VM that has one, or another device."
		}
	}
	if mode == "sim" && !sc.HasSim {
		p.Fits, p.Why = false, "This one has no simulated version (SANset reads it from inventory, not numbers): play it in the lab."
	}
	if mode == "lab" && sc.Lab == nil {
		p.Fits, p.Why = false, "This one cannot be made safely on test gear: play it simulated."
	}
	if sc.Root != nil && p.Fits {
		p.shares, _ = t.GameShares(ctx, sc.Root.Kind, d.VC, d.Name, v["naa"], 60)
		if len(p.shares) < 3 {
			p.Fits, p.Why = false, "This one needs neighbours to hide the culprit among ("+rootWords[sc.Root.Kind]+"): pick a test VM that has several."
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
		"fabric", "switch", "nxos", "port", "vsan", "zoneset", "zone", "hba_wwpn", "target_wwpn", "array_switch", "array_port", "pc_switch", "pc_member", "fi", "other_switch", "other_port", "pmax_array", "pmax_sg", "pf_system", "pf_pool", "pf_volume"}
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

// publicScenario hides the answer (the player sees the story and title only).
func publicScenario(sc gameday.Scenario) gameday.Scenario {
	return gameday.Scenario{ID: gameday.CaseID(sc.ID), Title: gameday.Codename(sc.ID), Story: sc.Story, Level: sc.Level, Platforms: sc.Platforms, Minutes: sc.Minutes, HasSim: sc.HasSim,
		Lab: func() *gameday.Lab {
			if sc.Lab == nil {
				return nil
			}
			return &gameday.Lab{Wait: sc.Lab.Wait}
		}()}
}

// gameView is a run as its player or master sees it.
type gameView struct {
	Run      GameRun          `json:"run"`
	Title    string           `json:"title"`
	Level    string           `json:"level"`
	Story    string           `json:"story"`
	Par      int              `json:"par"`
	Hints    []gameday.Clue   `json:"hints"` // the clues so far; the last clue's answer stays hidden
	HintsMax int              `json:"hints_max"`
	FixOpts  []gameday.Choice `json:"fix_options"`
	Reveal   *gameReveal      `json:"reveal,omitempty"`
	Lab      *gameday.Lab     `json:"lab,omitempty"` // undo steps for Stop (lab)
	IsMaster bool             `json:"is_master"`
	RootAsk  string           `json:"root_ask,omitempty"` // the question about the exact root; choices in run.roots
}

type gameReveal struct {
	Title    string   `json:"title"` // the case's real name
	Root     string   `json:"root,omitempty"`
	Cause    string   `json:"cause"`
	CauseTxt string   `json:"cause_text"`
	Where    string   `json:"where"`
	Fix      string   `json:"fix"`
	Explain  string   `json:"explain"`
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
		v.Reveal = &gameReveal{Title: sc.Title, Root: r.Vars["root"], Cause: sc.Cause, CauseTxt: gameday.CauseName(sc.Cause), Where: sc.Where, Fix: sc.Fix, Explain: explain, Herrings: sc.Herrings, Walkthrough: clues}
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

// fixOptions: the right fix and three others, in an order fixed per run.
func fixOptions(sc gameday.Scenario, seed string) []gameday.Choice {
	// Decoys from the same platform and layer first, so the right fix does
	// not stand out as the only one that fits the gear.
	type cand struct {
		fix string
		w   int
	}
	var others []cand
	for _, o := range gameday.All() {
		if o.ID == sc.ID || o.Fix == sc.Fix || slices.ContainsFunc(others, func(c cand) bool { return c.fix == o.Fix }) {
			continue
		}
		w := 0
		for _, p := range o.Platforms {
			if slices.Contains(sc.Platforms, p) {
				w += 2
			}
		}
		if len(o.Platforms) == 0 && len(sc.Platforms) == 0 {
			w += 2
		}
		if o.Where == sc.Where {
			w++
		}
		// a fix for a cause next to this one (its symptom, or the other way
		// round) is the most tempting wrong answer
		if slices.Contains(sc.Accept, o.Cause) || slices.Contains(o.Accept, sc.Cause) {
			w += 3
		}
		others = append(others, cand{o.Fix, w})
	}
	h := fnv.New32a()
	_, _ = io.WriteString(h, seed)
	n := int(h.Sum32())
	sort.SliceStable(others, func(i, j int) bool { return others[i].w > others[j].w })
	pool := others[:min(len(others), 9)] // the closest ones: the 3 closest always, then 2 more per run
	opts := []string{sc.Fix}
	for i := 0; i < 3 && len(pool) > 0; i++ {
		opts = append(opts, pool[0].fix)
		pool = slices.Delete(slices.Clone(pool), 0, 1)
	}
	for i := 0; i < 2 && len(pool) > 0; i++ {
		k := (n + i*7) % len(pool)
		opts = append(opts, pool[k].fix)
		pool = slices.Delete(slices.Clone(pool), k, k+1)
	}
	rot := n % len(opts)
	opts = append(opts[rot:], opts[:rot]...)
	out := make([]gameday.Choice, len(opts))
	for i, o := range opts {
		out[i] = gameday.Choice{Value: fmt.Sprint(i), Label: o}
	}
	return out
}

// scoreAnswer scores an answer: cause 50, where 25, fix 25, 10 off per
// hint, up to 20 more for solving inside the par time.
func scoreAnswer(sc gameday.Scenario, r GameRun, a GameAnswer) *GameScore {
	g := &GameScore{Max: 120, Minutes: a.At.Sub(r.Start).Minutes()}
	g.CauseOK = a.Cause == sc.Cause
	g.CauseNear = !g.CauseOK && a.Cause != "" && slices.Contains(sc.Accept, a.Cause)
	g.WhereOK = a.Where == sc.Where || slices.Contains(sc.AcceptWhere, a.Where)
	for _, o := range fixOptions(sc, r.ID) {
		if o.Value == a.Fix {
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
		g.RootOK = a.Root != "" && a.Root == r.Vars["root"]
	}
	if g.CauseNear { // a symptom of the root or a vaguer name for it: half
		g.Points += pc / 2
		g.Lines = append(g.Lines, fmt.Sprintf("+%d close: %s is what you see, the root cause was %s", pc/2, gameday.CauseName(a.Cause), gameday.CauseName(sc.Cause)))
	} else {
		add(g.CauseOK, pc, "the cause", "the cause was "+gameday.CauseName(sc.Cause))
	}
	add(g.WhereOK, pw, "where it was", "it was in: "+layerName(sc.Where))
	if sc.Root != nil {
		add(g.RootOK, 35, "the exact root ("+r.Vars["root"]+")", "the root was "+r.Vars["root"])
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

func layerName(k string) string {
	for _, l := range gameday.Layers {
		if l.Value == k {
			return l.Label
		}
	}
	return k
}

// pickRoot chooses the game's exact root among the plan's candidates (a
// value typed as "root" wins when it is one of them), fills the root vars
// for the Sim rules and the answer, and offers the player up to 8 choices
// with the root among them, in an order fixed per run.
func pickRoot(g *GameRun, kind string, shares []topology.ShareRow, typed string) {
	if len(shares) == 0 {
		return
	}
	h := fnv.New32a()
	_, _ = io.WriteString(h, g.ID)
	n := int(h.Sum32())
	at := n % len(shares)
	for i, x := range shares {
		if typed != "" && (x.Obj == typed || x.VM == typed) {
			at = i
		}
	}
	root := shares[at]
	g.Vars["root"], g.Vars["root_vm"], g.Vars["root_vc"] = root.Obj, root.VM, root.VC
	g.Vars["root_naa"], g.Vars["root_ds"], g.Vars["root_container"] = root.NAA, root.Datastore, root.Container
	pick := []topology.ShareRow{root}
	for i := 1; len(pick) < 8 && i < len(shares); i++ { // the next ones after the root, wrapping
		pick = append(pick, shares[(at+i)%len(shares)])
	}
	// The VM's own LUN, volume or the VM itself is a choice too (never the
	// root): a list of only the others would say "it is not yours".
	if own := ownShare(g.Vars, kind); own.Obj != "" && !slices.ContainsFunc(pick, func(x topology.ShareRow) bool { return x.Obj == own.Obj }) {
		if len(pick) >= 8 {
			pick = pick[:7]
		}
		pick = append(pick, own)
	}
	// a shuffle fixed per run (Fisher-Yates on the run's hash): no place in the list gives the root away
	x := uint32(n)
	for i := len(pick) - 1; i > 0; i-- {
		x = x*1664525 + 1013904223
		j := int(x>>8) % (i + 1)
		pick[i], pick[j] = pick[j], pick[i]
	}
	for _, x := range pick {
		label := x.Obj
		switch {
		case x.Datastore != "" && x.Datastore != x.Obj:
			label += " (datastore " + x.Datastore + ")"
		case x.VM != "" && x.VM != x.Obj:
			label += " (VM " + x.VM + ")"
		}
		g.Roots = append(g.Roots, gameday.Choice{Value: x.Obj, Label: label})
	}
}

// ownShare is the game VM's own object of a root kind, as a root choice.
func ownShare(v map[string]string, kind string) topology.ShareRow {
	switch kind {
	case "host-vm":
		return topology.ShareRow{Obj: v["vm"], VM: v["vm"]}
	case "volume-lun":
		return topology.ShareRow{Obj: v["na_lun"], VM: v["vm"], Datastore: v["datastore"]}
	case "aggr-volume":
		return topology.ShareRow{Obj: v["na_volume"], VM: v["vm"]}
	case "pool-volume":
		return topology.ShareRow{Obj: v["pf_volume"], VM: v["vm"], Datastore: v["datastore"]}
	}
	return topology.ShareRow{}
}

// nvmeNS: an NVMe namespace's id (eui. or uuid.), not a SCSI LUN's naa.
func nvmeNS(id string) bool {
	return strings.HasPrefix(id, "eui.") || strings.HasPrefix(id, "uuid.")
}
