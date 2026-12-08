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
	// Stale lists clusters Harvest stopped reporting: their volumes and
	// LUNs above are the last good ones, kept up to MaxStale.
	Stale map[string]StaleCluster `json:"stale,omitempty"`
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
	b, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, File)
	if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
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

// The four reads: labels and sizes of LUNs and volumes, last value in 6 h
// (Harvest's Rest collector runs hourly; 6 h rides over a Harvest restart or
// a few missed polls without losing the cluster).
const (
	qLUNLabels = `max by (cluster, svm, volume, lun, node, serial_hex) (last_over_time(lun_labels[6h]))`
	qLUNSize   = `max by (cluster, svm, volume, lun) (last_over_time(lun_size[6h]))`
	qVolLabels = `max by (cluster, svm, volume, aggr, node, type) (last_over_time(volume_labels[6h]))`
	qVolSize   = `max by (cluster, svm, volume) (last_over_time(volume_size[6h]))`
)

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
	ll, err := read("lun_labels", qLUNLabels)
	if err != nil {
		return nil, err
	}
	ls, err := read("lun_size", qLUNSize)
	if err != nil {
		return nil, err
	}
	vl, err := read("volume_labels", qVolLabels)
	if err != nil {
		return nil, err
	}
	vs, err := read("volume_size", qVolSize)
	if err != nil {
		return nil, err
	}
	return fromSeries(ll, ls, vl, vs, now), nil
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
		l := s.Labels
		k := key(l, "lun")
		if l["cluster"] == "" || l["lun"] == "" || seen[k] {
			continue
		}
		seen[k] = true
		inv.LUNs = append(inv.LUNs, LUN{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], Name: l["lun"], Node: l["node"],
			SerialHex: strings.ToLower(l["serial_hex"]), SizeBytes: sizes["l"+k]})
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
