package api

// SANset's own health strip on Settings > System (docs/settings.md, "Own
// health"): who leads the collectors, how full each ConfigMap SANset writes
// is, and the free space on the collector and api volumes. Nothing here calls
// a polled source: the collector answers from memory, the ConfigMaps are read
// from the Kubernetes API, the volumes by statfs.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/upgrade"
	"github.com/peleg2312/sanset/internal/weakmap"
)

// ConfigMapLimit is what one ConfigMap may hold (etcd's object limit).
const ConfigMapLimit = 1 << 20

// ConfigMapMaxData is the most data bytes a write may leave in one
// ConfigMap; the rest is kept for its metadata and the JSON around it.
const ConfigMapMaxData = ConfigMapLimit - 24<<10

// Fill thresholds of a ConfigMap: warn from 75 %, critical from 95 %.
const (
	FillWarnPct = 75
	FillCritPct = 95
)

// Volume thresholds: warn under 15 % free, or under twice the topology.db.
const VolumeWarnFreePct = 15

// ConfigMapFullError: a write would take a ConfigMap past what it can hold.
// Nothing was written; the answer says what to do.
type ConfigMapFullError struct {
	Where string // "ConfigMap sanset/sanset-plans"
	Key   string
	Bytes int64 // data bytes the ConfigMap would hold
}

func (e *ConfigMapFullError) Error() string {
	return fmt.Sprintf("not saved: %s would hold %.0f KiB with this change (key %s), more than the %d KiB a ConfigMap can take. Remove old entries here (or keep them for less time) and save again; Settings > System shows how full each one is",
		e.Where, float64(e.Bytes)/1024, e.Key, ConfigMapMaxData>>10)
}

// cmDataBytes is what a ConfigMap's data counts toward its limit.
func cmDataBytes(data map[string]string) int64 {
	var n int64
	for k, v := range data {
		n += int64(len(k) + len(v))
	}
	return n
}

// checkCMRoom refuses a write that would leave data over ConfigMapMaxData.
func checkCMRoom(where, key string, data map[string]string) error {
	if n := cmDataBytes(data); n > ConfigMapMaxData {
		return &ConfigMapFullError{Where: where, Key: key, Bytes: n}
	}
	return nil
}

// FillState is the state of one store at bytes of limit (limit 0: no limit).
func FillState(bytes, limit int64) (pct float64, state string) {
	if limit <= 0 {
		return 0, "ok"
	}
	pct = float64(bytes) * 100 / float64(limit)
	switch {
	case pct >= FillCritPct:
		return pct, "crit"
	case pct >= FillWarnPct:
		return pct, "warn"
	}
	return pct, "ok"
}

// VolumeFree is the free space of one pod volume.
type VolumeFree struct {
	Pod           string  `json:"pod"`
	Role          string  `json:"role"` // collector | api
	What          string  `json:"what"` // "topology build dir", "snapshot dir"
	Path          string  `json:"path"`
	Known         bool    `json:"known"`
	Free          int64   `json:"free"`
	Total         int64   `json:"total"`
	TopologyBytes int64   `json:"topology_bytes"`
	FreePct       float64 `json:"free_pct"`
	State         string  `json:"state"` // ok | warn | unknown
	Why           string  `json:"why,omitempty"`
}

// VolumeState judges free bytes of total against the topology.db size.
func VolumeState(free, total, topo int64) (freePct float64, state, why string) {
	if total <= 0 {
		return 0, "unknown", ""
	}
	freePct = float64(free) * 100 / float64(total)
	switch {
	case freePct < VolumeWarnFreePct:
		return freePct, "warn", fmt.Sprintf("under %d%% free", VolumeWarnFreePct)
	case topo > 0 && free < 2*topo:
		return freePct, "warn", "less than twice topology.db free: the next build or download may not fit"
	}
	return freePct, "ok", ""
}

// MeasureVolume reads the free space at dir by statfs and exports
// sanset_volume_free_bytes{role,what}. Not known outside unix or without dir.
func MeasureVolume(role, what, dir string, topo int64) VolumeFree {
	pod, _ := os.Hostname()
	v := VolumeFree{Pod: pod, Role: role, What: what, Path: dir, TopologyBytes: topo, State: "unknown"}
	if dir == "" {
		return v
	}
	free, total, err := upgrade.VolumeSpace(dir)
	if err != nil {
		return v
	}
	v.Known, v.Free, v.Total = true, free, total
	v.FreePct, v.State, v.Why = VolumeState(free, total, topo)
	metrics.Self.GetOrCreateGauge(fmt.Sprintf(`sanset_volume_free_bytes{role=%q,what=%q}`, role, what), nil).Set(float64(free))
	return v
}

// fileSize is the size of path, 0 when it cannot be read.
func fileSize(path string) int64 {
	if path == "" {
		return 0
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// CollectorSelf is the collector's answer on GET /status/self.
type CollectorSelf struct {
	Pod      string              `json:"pod"`
	Election bool                `json:"election"` // false: one collector, no Lease (dev, demo)
	Leases   []sched.LeaseStatus `json:"leases"`
	Volumes  []VolumeFree        `json:"volumes"`
}

// StoreFill is how full one store is.
type StoreFill struct {
	What  string  `json:"what"`  // "Settings overlay", "Team state part 3"
	Where string  `json:"where"` // "ConfigMap sanset/sanset-settings", "file …"
	Bytes int64   `json:"bytes"`
	Limit int64   `json:"limit"` // 0: a file, no ConfigMap limit
	Pct   float64 `json:"pct"`
	State string  `json:"state"` // ok | warn | crit | unknown
	Error string  `json:"error,omitempty"`
}

// HealthLine is one line of the strip.
type HealthLine struct {
	State string `json:"state"` // ok | warn | unknown
	Text  string `json:"text"`
}

// SelfHealth is GET /api/system/health.
type SelfHealth struct {
	Leader   HealthLine          `json:"leader"`
	Election bool                `json:"election"`
	Leases   []sched.LeaseStatus `json:"leases"`
	Stores   HealthLine          `json:"stores"`
	Fill     []StoreFill         `json:"fill"`
	Volumes  HealthLine          `json:"volume"`
	Disks    []VolumeFree        `json:"disks"`
	At       time.Time           `json:"at"`
}

// filler is a store that can say how full it is.
type filler interface {
	fill(ctx context.Context) (bytes, limit int64, err error)
}

func (c *ConfigMapStore) fill(ctx context.Context) (int64, int64, error) {
	cm, _, err := c.do(ctx, http.MethodGet, nil)
	if err != nil {
		return 0, ConfigMapLimit, err
	}
	return cmDataBytes(cm.Data), ConfigMapLimit, nil
}

func (t *TeamConfigMap) fill(ctx context.Context) (int64, int64, error) {
	cm, code, err := t.req(ctx, http.MethodGet, t.CM.url(), nil)
	if code == http.StatusNotFound {
		return 0, ConfigMapLimit, nil
	}
	if err != nil {
		return 0, ConfigMapLimit, err
	}
	return cmDataBytes(cm.Data), ConfigMapLimit, nil
}

func (s SignoutConfigMap) fill(ctx context.Context) (int64, int64, error) { return s.CM.fill(ctx) }
func (s SignoutConfigMap) Where() string                                  { return s.String() }

func (f *FileStore) fill(context.Context) (int64, int64, error) { return fileSize(f.Path), 0, nil }

// The browser demo's stores: judged as if they were ConfigMaps.
func (m *MemStore) fill(context.Context) (int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int64(len(m.data)), ConfigMapLimit, nil
}

type namedStore struct {
	what  string
	store any
}

// stateStores lists every store SANset writes its own state to.
func (s *Server) stateStores() []namedStore {
	var out []namedStore
	add := func(what string, st any) {
		if st != nil {
			out = append(out, namedStore{what, st})
		}
	}
	if s.Settings != nil {
		add("Settings overlay", s.Settings.Store)
	}
	if s.Plans != nil {
		add("Change plans", s.Plans.Store)
	}
	if s.Games != nil {
		add("Game days", s.Games.Store)
	}
	if s.Views != nil {
		add("Team views", s.Views.Store)
	}
	if v, ok := migBooks.Load(s); ok {
		add("Migrations", v.Store)
	}
	if s.Team != nil {
		for i, sh := range s.Team.Shards {
			add(fmt.Sprintf("Team state part %d", i), sh)
		}
	}
	if s.Incidents != nil && s.Incidents.Engine != nil {
		add("Incidents", s.Incidents.Engine.Store)
	}
	if s.Investigations != nil && s.Investigations.Book != nil {
		add("Investigations", s.Investigations.Book.Store)
	}
	if s.Memory != nil && s.Memory.Engine != nil {
		add("Incident memory", s.Memory.Engine.Store)
	}
	if s.Auth != nil && s.Auth.Revoked != nil && s.Auth.Revoked.Store != nil {
		add("Sign-outs", s.Auth.Revoked.Store)
	}
	if a := s.advisoryConf(); a != nil {
		add("Advisories", a.Store)
	}
	if ic := s.interopConf(); ic != nil {
		add("Interop", ic.Store)
	}
	return out
}

// storeFill measures every state store, one row per ConfigMap or file
// (stores sharing a ConfigMap are one row: the limit is per ConfigMap).
func (s *Server) storeFill(ctx context.Context) []StoreFill {
	idx := map[string]int{}
	out := []StoreFill{}
	for _, ns := range s.stateStores() {
		f, ok := ns.store.(filler)
		w, ok2 := ns.store.(interface{ Where() string })
		if !ok || !ok2 {
			continue
		}
		where, key := w.Where(), w.Where()
		if m, ok := ns.store.(*MemStore); ok {
			key = fmt.Sprintf("%p", m) // every demo store says "this browser tab"
		}
		if i, seen := idx[key]; seen {
			out[i].What += ", " + ns.what
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		b, limit, err := f.fill(cctx)
		cancel()
		row := StoreFill{What: ns.what, Where: where, Bytes: b, Limit: limit}
		if err != nil {
			row.State, row.Error = "unknown", err.Error()
		} else {
			row.Pct, row.State = FillState(b, limit)
		}
		idx[key] = len(out)
		out = append(out, row)
	}
	return out
}

func storesLine(rows []StoreFill) HealthLine {
	if len(rows) == 0 {
		return HealthLine{"unknown", "No state stores set up"}
	}
	worst, top := "ok", rows[0]
	unknown := 0
	for _, r := range rows {
		if r.State == "unknown" {
			unknown++
			continue
		}
		if r.Pct > top.Pct || top.State == "unknown" {
			top = r
		}
		if r.State == "warn" && worst == "ok" || r.State == "crit" {
			worst = r.State
		}
	}
	if unknown == len(rows) {
		return HealthLine{"unknown", "Not known: no store could be read"}
	}
	st := worst
	if st == "crit" {
		st = "warn"
	}
	text := fmt.Sprintf("%d stores; fullest is %s at %.0f%%", len(rows), top.What, top.Pct)
	if top.Limit == 0 {
		text = fmt.Sprintf("%d stores in files (no ConfigMap limit)", len(rows))
	}
	if unknown > 0 {
		text += fmt.Sprintf("; %d not readable", unknown)
	}
	return HealthLine{st, text}
}

func volumesLine(vs []VolumeFree) HealthLine {
	known := 0
	var low *VolumeFree
	for i := range vs {
		v := &vs[i]
		if !v.Known {
			continue
		}
		known++
		if low == nil || v.State == "warn" && low.State != "warn" || v.State == low.State && v.FreePct < low.FreePct {
			low = v
		}
	}
	if known == 0 {
		return HealthLine{"unknown", "Not known (not in Kubernetes, or the volumes cannot be read here)"}
	}
	t := fmt.Sprintf("Lowest: %s %s on %s, %.0f%% free", low.Role, low.What, low.Pod, low.FreePct)
	if low.Why != "" {
		t += " (" + low.Why + ")"
	}
	if known < len(vs) {
		t += fmt.Sprintf("; %d not known", len(vs)-known)
	}
	return HealthLine{low.State, t}
}

// LeaderFlapping is how many transitions in an hour make the leader line warn.
const LeaderFlapping = 3

func leaderLine(self *CollectorSelf, err error, now time.Time) HealthLine {
	switch {
	case err != nil:
		return HealthLine{"unknown", "Not known: the collector did not answer (" + err.Error() + ")"}
	case self == nil || !self.Election:
		return HealthLine{"unknown", "Not known: leader election is off (one collector, outside Kubernetes)"}
	case len(self.Leases) == 0:
		return HealthLine{"unknown", "Not known: no lease reported"}
	}
	var parts []string
	state := "ok"
	for _, l := range self.Leases {
		recent := 0
		for _, t := range l.Transitions {
			if now.Sub(t.At) <= time.Hour {
				recent++
			}
		}
		if l.Holder == "" {
			state = "warn"
			parts = append(parts, l.Lease+": no holder")
			continue
		}
		p := l.Lease + ": " + l.Holder
		if !l.Since.IsZero() {
			p += " since " + l.Since.UTC().Format("2006-01-02 15:04 UTC")
		}
		if recent >= LeaderFlapping {
			state = "warn"
			p += fmt.Sprintf(", %d changes in the last hour", recent)
		}
		parts = append(parts, p)
	}
	return HealthLine{state, strings.Join(parts, "; ")}
}

// Snapshot file in use, for the api's volume line.
func (s *Snapshots) currentPath() string {
	if s == nil {
		return ""
	}
	if c := s.cur.Load(); c != nil {
		return c.path
	}
	return ""
}

// apiVolumes is this api pod's snapshot dir.
func (s *Server) apiVolumes() []VolumeFree {
	if s.Snaps == nil {
		return nil
	}
	cur := s.Snaps.currentPath()
	dir := s.Snaps.Dir
	if dir == "" && cur != "" {
		dir = filepath.Dir(cur)
	}
	return []VolumeFree{MeasureVolume("api", "snapshot dir", dir, fileSize(cur))}
}

// WatchVolumes exports sanset_volume_free_bytes for this api pod every
// minute, so Grafana can alert without anyone opening Settings.
func (s *Server) WatchVolumes(ctx context.Context) {
	for {
		s.apiVolumes()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

type selfHealthCached struct {
	sync.Mutex
	at  time.Time
	val *SelfHealth
}

var selfHealthCaches weakmap.Map[Server, *selfHealthCached] // 30 s; not kept past its server

func (s *Server) selfHealth(ctx context.Context) *SelfHealth {
	selfHealthCache := selfHealthCaches.LoadOrStore(s, &selfHealthCached{})
	selfHealthCache.Lock()
	defer selfHealthCache.Unlock()
	now := time.Now()
	if v := selfHealthCache.val; v != nil && now.Sub(selfHealthCache.at) < 30*time.Second {
		return v
	}
	h := &SelfHealth{At: now.UTC(), Leases: []sched.LeaseStatus{}}
	var self *CollectorSelf
	var err error
	if s.CollectorURL == "" {
		err = errors.New("no api.collector_url")
	} else {
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		var cs CollectorSelf
		if err = s.collectorGet(cctx, "/status/self", nil, &cs); err == nil {
			self = &cs
		}
		cancel()
	}
	h.Leader = leaderLine(self, err, now)
	if self != nil {
		h.Election = self.Election
		if self.Leases != nil {
			h.Leases = self.Leases
		}
	}
	h.Fill = s.storeFill(ctx)
	h.Stores = storesLine(h.Fill)
	h.Disks = s.apiVolumes()
	if self != nil {
		h.Disks = append(self.Volumes, h.Disks...)
	}
	sort.SliceStable(h.Disks, func(i, j int) bool { return h.Disks[i].Role < h.Disks[j].Role })
	h.Volumes = volumesLine(h.Disks)
	if h.Disks == nil {
		h.Disks = []VolumeFree{}
	}
	selfHealthCache.at, selfHealthCache.val = now, h
	return h
}

func (s *Server) getSelfHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.selfHealth(r.Context()))
}
