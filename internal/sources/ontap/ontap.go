// Package ontap reads the NetApp ONTAP inventory SANset needs (clusters,
// SVMs, volumes, LUNs) from Harvest's label metrics in VictoriaMetrics.
// SANset does not poll ONTAP itself: Harvest does, unchanged. The collector
// saves the inventory to the inventory dir; the topology build links each
// LUN to the device ESXi sees (naa.600a0980 + the hex of the LUN serial).
package ontap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// File is the saved inventory's name in the inventory dir.
const File = "ontap-harvest.json"

// Inventory is every ONTAP LUN and volume Harvest reports.
type Inventory struct {
	Collected time.Time `json:"collected"`
	Volumes   []Volume  `json:"volumes"`
	LUNs      []LUN     `json:"luns"`
	// LIFs are the FC LIFs (array target ports) with their WWPN. Empty when
	// Harvest does not run SANset's fc_lif template: the path then falls
	// back to the LUNs seen on the same HBA.
	LIFs []LIF `json:"lifs,omitempty"`
	// Stale lists clusters Harvest stopped reporting: their volumes and
	// LUNs above are the last good ones, kept up to MaxStale.
	Stale map[string]StaleCluster `json:"stale,omitempty"`
}

// LIF is one ONTAP FC LIF (Harvest fc_lif_labels, from ONTAP REST
// GET /api/network/fc/interfaces: name, wwpn, svm.name,
// location.home_node.name, location.home_port.name, state).
type LIF struct {
	Cluster  string `json:"cluster"`
	SVM      string `json:"svm"`
	Name     string `json:"name"`
	WWPN     string `json:"wwpn"` // lower case, colon form
	HomeNode string `json:"home_node,omitempty"`
	HomePort string `json:"home_port,omitempty"`
	State    string `json:"state,omitempty"` // up, down
}

// NormWWPN writes a WWPN as eight lower-case colon-separated bytes, or "" if
// it is not 16 hex digits ("20:01:00:A0:98:5A:00:40", "2001 00a0985a0040").
func NormWWPN(w string) string {
	h := strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			return r
		case r >= 'A' && r <= 'F':
			return r + 'a' - 'A'
		case r == ':' || r == '-' || r == ' ' || r == '.':
			return -1
		}
		return 'x'
	}, w)
	if len(h) != 16 || strings.ContainsRune(h, 'x') {
		return ""
	}
	var b strings.Builder
	for i := 0; i < 16; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

// StaleCluster says when a kept cluster's data was read and since when it is missing.
type StaleCluster struct {
	Collected    time.Time `json:"collected"`
	MissingSince time.Time `json:"missing_since"`
}

// MaxStale is how long a cluster Harvest no longer reports is kept.
const MaxStale = 7 * 24 * time.Hour

// Merge keeps, from prev, every cluster that cur does not report (a Harvest
// poller down, one cluster unreachable), marked stale, so one missing
// cluster never drops its LUNs from the topology. A cluster missing longer
// than MaxStale is dropped. cur is changed and returned.
func Merge(prev, cur *Inventory, now time.Time) *Inventory {
	if prev == nil {
		return cur
	}
	have := map[string]bool{}
	for _, c := range cur.Clusters() {
		have[c] = true
	}
	keep := map[string]bool{}
	for _, c := range prev.Clusters() {
		if have[c] {
			continue
		}
		st, ok := prev.Stale[c]
		if !ok {
			st = StaleCluster{Collected: prev.Collected, MissingSince: now.UTC()}
		}
		if now.Sub(st.MissingSince) > MaxStale {
			continue
		}
		if cur.Stale == nil {
			cur.Stale = map[string]StaleCluster{}
		}
		cur.Stale[c] = st
		keep[c] = true
	}
	if len(keep) == 0 {
		return cur
	}
	for _, v := range prev.Volumes {
		if keep[v.Cluster] {
			cur.Volumes = append(cur.Volumes, v)
		}
	}
	for _, l := range prev.LUNs {
		if keep[l.Cluster] {
			cur.LUNs = append(cur.LUNs, l)
		}
	}
	for _, l := range prev.LIFs {
		if keep[l.Cluster] {
			cur.LIFs = append(cur.LIFs, l)
		}
	}
	sortInventory(cur)
	return cur
}

// Volume is one FlexVol (Harvest volume_labels).
type Volume struct {
	Cluster   string `json:"cluster"`
	SVM       string `json:"svm"`
	Name      string `json:"name"`
	Aggr      string `json:"aggr,omitempty"`
	Node      string `json:"node,omitempty"`
	Type      string `json:"type,omitempty"` // rw, dp
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// LUN is one ONTAP LUN (Harvest lun_labels).
type LUN struct {
	Cluster   string `json:"cluster"`
	SVM       string `json:"svm"`
	Volume    string `json:"volume"`
	Name      string `json:"name"`
	Node      string `json:"node,omitempty"`
	SerialHex string `json:"serial_hex"` // lower case
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// NAAPrefix starts every ONTAP LUN's device id; the hex of the serial follows.
const NAAPrefix = "naa.600a0980"

// serialHex is the LUN serial as 24 lower-case hex digits: Harvest's
// serial_hex label, else the hex of the 12-character serial label (the
// templates and ONTAP releases that give only "serial", e.g. "wtP9x?PWlb5E").
func serialHex(hx string, serials ...string) string {
	if hx = strings.ToLower(strings.TrimSpace(hx)); hx != "" {
		return hx
	}
	for _, serial := range serials {
		if len(serial) == 12 {
			return hex.EncodeToString([]byte(serial))
		}
		// Some templates already give the 24 hex digits under a serial name.
		if t := strings.ToLower(serial); len(t) == 24 && isHex(t) {
			return t
		}
	}
	return ""
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// lunPathLabels fills lun and volume from path (/vol/<volume>/[qtree/]<lun>)
// when a Harvest template exports only the path (older Rest lun.yaml).
func lunPathLabels(l map[string]string) map[string]string {
	p := strings.Trim(l["path"], "/")
	if p == "" || l["lun"] != "" && l["volume"] != "" {
		return l
	}
	f := strings.Split(p, "/")
	if len(f) < 3 || f[0] != "vol" {
		return l
	}
	m := make(map[string]string, len(l)+2)
	for k, v := range l {
		m[k] = v
	}
	if m["volume"] == "" {
		m["volume"] = f[1]
	}
	if m["lun"] == "" {
		m["lun"] = f[len(f)-1]
	}
	return m
}

// NAA is the device id ESXi shows for the LUN, or "" without a serial.
func (l LUN) NAA() string {
	if len(l.SerialHex) != 24 {
		return ""
	}
	return NAAPrefix + strings.ToLower(l.SerialHex)
}

// Clusters lists the cluster names, sorted.
func (inv *Inventory) Clusters() []string {
	seen := map[string]bool{}
	for _, v := range inv.Volumes {
		seen[v.Cluster] = true
	}
	for _, l := range inv.LUNs {
		seen[l.Cluster] = true
	}
	for _, l := range inv.LIFs {
		seen[l.Cluster] = true
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		if c != "" {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// Hash identifies the content, not the collection time.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save merges inv with the saved file (Merge: clusters missing from inv are
// kept, marked stale) and writes dir/File atomically when the result differs.
func (inv *Inventory) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	old, err := Load(dir)
	if err != nil {
		old = nil // a broken file is replaced
	}
	Merge(old, inv, inv.Collected)
	for c := range inv.Stale {
		sources.Problem("ontap", c, "cluster_missing_kept", "Harvest reports nothing for cluster "+c+"; last good LUNs kept")
	}
	if old != nil && old.Hash() == inv.Hash() {
		return nil
	}
	return sources.SaveJSON(dir, File, inv)
}

// Load reads the saved inventory; nil, nil when there is none.
func Load(dir string) (*Inventory, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var inv Inventory
	if err := json.Unmarshal(b, &inv); err != nil {
		return nil, fmt.Errorf("%s: %w", File, err)
	}
	return &inv, nil
}

// Querier is the read side of VictoriaMetrics (metrics.VMClient).
type Querier interface {
	QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]metrics.Series, error)
}

// The reads: labels and sizes of LUNs and volumes, and the FC LIFs (SANset's
// own Harvest Rest template, docs/sources.md), last value in 6 h
// (Harvest's Rest collector runs hourly; 6 h rides over a Harvest restart or
// a few missed polls without losing the cluster).
const (
	qLIFLabels = `max by (cluster, svm, lif, wwpn, home_node, home_port, state) (last_over_time(fc_lif_labels[6h]))`
	qLUNLabels = `max by (cluster, svm, volume, lun, node, path, serial_hex, serial, serial_number, serial_number_hex) (last_over_time(lun_labels[6h]))`
	qLUNSize   = `max by (cluster, svm, volume, lun) (last_over_time(lun_size[6h]))`
	qVolLabels = `max by (cluster, svm, volume, aggr, node, type) (last_over_time(volume_labels[6h]))`
	qVolSize   = `max by (cluster, svm, volume) (last_over_time(volume_size[6h]))`
)

// recentWindow is the second, short read of each label metric. A LUN that
// was deleted and re-created with the same name (new serial), a volume that
// moved node or aggregate, or a LIF whose state changed has two series in the
// 6 h window; the one still reported in the last 2 h is the current one.
// (A portable query: Harvest may write to Prometheus, which has no
// tlast_over_time.)
const recentWindow = "[2h]"

func recent(q string) string { return strings.Replace(q, "[6h]", recentWindow, 1) }

// preferRecent orders all so the series also in recent come first (stable):
// the readers keep the first series of each object.
func preferRecent(all, rec []metrics.Series) []metrics.Series {
	if len(rec) == 0 {
		return all
	}
	id := func(l map[string]string) string {
		ks := make([]string, 0, len(l))
		for k, v := range l {
			ks = append(ks, k+"="+v)
		}
		sort.Strings(ks)
		return strings.Join(ks, "\x00")
	}
	now := make(map[string]bool, len(rec))
	for _, s := range rec {
		now[id(s.Labels)] = true
	}
	out := slices.Clone(all)
	sort.SliceStable(out, func(i, j int) bool { return now[id(out[i].Labels)] && !now[id(out[j].Labels)] })
	return out
}

// FromHarvest reads the inventory at now. An empty answer is not an error:
// the site may have no ONTAP, or Harvest may not be wired yet.
func FromHarvest(ctx context.Context, q Querier, now time.Time) (*Inventory, error) {
	read := func(name, expr string) ([]metrics.Series, error) {
		s, err := q.QueryRange(ctx, expr, now, now, time.Minute)
		if err != nil {
			return nil, fmt.Errorf("harvest %s: %w", name, err)
		}
		return s, nil
	}
	// Label reads: the 6 h answer, with the series still reported in the
	// last 2 h first (preferRecent). The short read failing is not fatal.
	readLabels := func(name, expr string) ([]metrics.Series, error) {
		all, err := read(name, expr)
		if err != nil || len(all) == 0 {
			return all, err
		}
		rec, err := read(name, recent(expr))
		if err != nil {
			return all, nil
		}
		return preferRecent(all, rec), nil
	}
	ll, err := readLabels("lun_labels", qLUNLabels)
	if err != nil {
		return nil, err
	}
	ls, err := read("lun_size", qLUNSize)
	if err != nil {
		return nil, err
	}
	vl, err := readLabels("volume_labels", qVolLabels)
	if err != nil {
		return nil, err
	}
	vs, err := read("volume_size", qVolSize)
	if err != nil {
		return nil, err
	}
	inv := fromSeries(ll, ls, vl, vs, now)
	// LIFs are optional: a site without the fc_lif template answers empty.
	fl, err := readLabels("fc_lif_labels", qLIFLabels)
	if err != nil {
		return nil, err
	}
	inv.LIFs = lifsFrom(fl)
	return inv, nil
}

// lifsFrom builds the FC LIFs from fc_lif_labels. A LIF without a valid WWPN
// is left out; a WWPN seen twice keeps its first LIF. Pure, for tests.
func lifsFrom(ss []metrics.Series) []LIF {
	var out []LIF
	seen := map[string]bool{}
	for _, s := range ss {
		l := s.Labels
		w := NormWWPN(l["wwpn"])
		if w == "" || l["cluster"] == "" || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, LIF{Cluster: l["cluster"], SVM: l["svm"], Name: l["lif"], WWPN: w, HomeNode: l["home_node"],
			HomePort: l["home_port"], State: strings.ToLower(l["state"])})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Name+"\x00"+a.WWPN < b.Cluster+"\x00"+b.SVM+"\x00"+b.Name+"\x00"+b.WWPN
	})
	return out
}

func last(s metrics.Series) (float64, bool) {
	if n := len(s.Points); n > 0 {
		return s.Points[n-1][1], true
	}
	return 0, false
}

// fromSeries builds the inventory from the four answers. Pure, for tests.
func fromSeries(lunLabels, lunSize, volLabels, volSize []metrics.Series, now time.Time) *Inventory {
	key := func(l map[string]string, name string) string {
		return l["cluster"] + "\x00" + l["svm"] + "\x00" + l["volume"] + "\x00" + l[name]
	}
	sizes := map[string]int64{}
	for _, s := range lunSize {
		if v, ok := last(s); ok {
			sizes["l"+key(s.Labels, "lun")] = int64(v)
		}
	}
	for _, s := range volSize {
		if v, ok := last(s); ok {
			sizes["v"+key(s.Labels, "")] = int64(v)
		}
	}
	inv := &Inventory{Collected: now.UTC()}
	seen := map[string]bool{}
	for _, s := range volLabels {
		l := s.Labels
		k := key(l, "")
		if l["cluster"] == "" || l["volume"] == "" || seen[k] {
			continue
		}
		seen[k] = true
		inv.Volumes = append(inv.Volumes, Volume{Cluster: l["cluster"], SVM: l["svm"], Name: l["volume"], Aggr: l["aggr"], Node: l["node"],
			Type: l["type"], SizeBytes: sizes["v"+k]})
	}
	for _, s := range lunLabels {
		l := lunPathLabels(s.Labels)
		k := key(l, "lun")
		if l["cluster"] == "" || l["lun"] == "" || seen[k] {
			continue
		}
		seen[k] = true
		inv.LUNs = append(inv.LUNs, LUN{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], Name: l["lun"], Node: l["node"],
			SerialHex: serialHex(l["serial_hex"], l["serial"], l["serial_number"], l["serial_number_hex"]), SizeBytes: sizes["l"+k]})
	}
	// LUNs Harvest sizes but has no lun_labels for (a template without
	// labels, or labels not yet exported): listed without a serial, so the
	// LUN list still shows them (topology.KindNoNAA).
	for _, s := range lunSize {
		l := lunPathLabels(s.Labels)
		k := key(l, "lun")
		if l["cluster"] == "" || l["lun"] == "" || seen[k] {
			continue
		}
		seen[k] = true
		inv.LUNs = append(inv.LUNs, LUN{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], Name: l["lun"], Node: l["node"], SizeBytes: sizes["l"+k]})
	}
	sortInventory(inv)
	return inv
}

func sortInventory(inv *Inventory) {
	sort.Slice(inv.Volumes, func(i, j int) bool {
		a, b := inv.Volumes[i], inv.Volumes[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Name < b.Cluster+"\x00"+b.SVM+"\x00"+b.Name
	})
	sort.Slice(inv.LUNs, func(i, j int) bool {
		a, b := inv.LUNs[i], inv.LUNs[j]
		return a.Cluster+"\x00"+a.SVM+"\x00"+a.Volume+"\x00"+a.Name < b.Cluster+"\x00"+b.SVM+"\x00"+b.Volume+"\x00"+b.Name
	})
}
