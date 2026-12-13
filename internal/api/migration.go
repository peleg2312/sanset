package api

// Migration wave tracker (docs/migration.md): the user names old and new
// arrays; SANset shows the VMs and PVs still on the old ones, moved to the
// new, or split across both, per cluster and owner, the progress over time
// from the per-object history (docs/time-machine.md), each moved VM's path
// health on the new array and its latency before vs after the move (same VM,
// same hours of the week). Migrations are SANset's own state, kept like the
// saved change plans: a ConfigMap (<release>-migrations) or migrations.json
// next to the Settings overlay. Reads the topology and the metrics store only.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
	"github.com/peleg2312/sanset/internal/weakmap"
)

// MigArray names one array of a migration.
type MigArray struct {
	Platform string // powermax | ontap | powerflex | vast
	Name     string
}

func (a MigArray) key() string { return topology.ArrayKey(a.Platform, a.Name) }

// Migration is one saved migration.
type Migration struct {
	ID       string
	Name     string
	Old, New []MigArray
	Created  time.Time // the start: VMs on the old arrays then are the ones to move
	By       string
	Note     string `json:",omitempty"`
}

// MigrationBook keeps migrations in one small JSON document shared by every
// api replica (as PlanBook).
type MigrationBook struct {
	Store SettingsStore
	// Seed fills an empty book once (the demo's migration).
	Seed func() []Migration
	mu   sync.Mutex
	seed sync.Once
}

const (
	maxMigrations    = 50
	migTTL           = 10 * time.Minute
	migSlowRatio     = 1.5 // after / before
	migSlowMedianMs  = 1.0 // and at least this much slower (median)
	migSlowP95Ms     = 2.0 // or p95 this much and the ratio
	migWindow        = 24 * time.Hour
	migMinWindow     = 2 * time.Hour
	migStep          = 15 * time.Minute
	migLayerVMs      = 20 // slower VMs whose layer at fault is read
	migProgressMax   = 90
	migNameChunk     = 100
	migRowsMax       = 500
	migCSVMax        = 100_000
	migStateOld      = "old"
	migStateMoved    = "moved"
	migStateSplit    = "split"
	migStateGone     = "gone"
	migStateNewOnly  = "new_only"
	migPathOK        = "ok"
	migPathWarn      = "warn"
	migPathCrit      = "crit"
	migPathUnknown   = "unknown"
	migLatencyMetric = "sanset_vm_write_latency_ms"
)

type migDoc struct {
	Migrations []Migration `json:"migrations"`
}

func (b *MigrationBook) load(ctx context.Context) ([]Migration, string, error) {
	b.seed.Do(func() {
		if b.Seed == nil {
			return
		}
		if data, ver, err := b.Store.Read(ctx); err == nil && len(strings.TrimSpace(string(data))) == 0 {
			doc, _ := json.Marshal(migDoc{Migrations: b.Seed()})
			_, _ = b.Store.Write(ctx, doc, ver)
		}
	})
	data, ver, err := b.Store.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	var doc migDoc
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, "", fmt.Errorf("migrations (%s): %w", b.Store.Where(), err)
		}
	}
	return doc.Migrations, ver, nil
}

func (b *MigrationBook) update(ctx context.Context, fn func([]Migration) ([]Migration, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for try := 0; ; try++ {
		ms, ver, err := b.load(ctx)
		if err != nil {
			return err
		}
		if ms, err = fn(ms); err != nil {
			return err
		}
		doc, _ := json.Marshal(migDoc{Migrations: ms})
		if _, err = b.Store.Write(ctx, doc, ver); err == nil || !errors.Is(err, ErrSettingsConflict) || try == 3 {
			return err
		}
	}
}

var migBooks weakmap.Map[Server, *MigrationBook] // not kept past its server

// SetMigrations sets where migrations are kept (main, the demos). Without
// it they live in this replica's memory.
func (s *Server) SetMigrations(b *MigrationBook) { migBooks.Store(s, b) }

func (s *Server) migBook() *MigrationBook {
	return migBooks.LoadOrStore(s, &MigrationBook{Store: &MemStore{}})
}

var migCaches weakmap.Map[Server, *cache[*migFull]] // not kept past its server

func (s *Server) migCache() *cache[*migFull] {
	return migCaches.LoadOrStore(s, &cache[*migFull]{})
}

// MigCounts sums a migration.
type MigCounts struct {
	VMs, Old, Moved, Split, Gone int
	NewOnly                      int // on the new arrays, never seen on the old ones: not counted as moved
	PVs, PVOld, PVNew            int
	Slower, PathBad, Compared    int
}

// MigGroup is one vSphere cluster (or OpenShift cluster) of a migration.
type MigGroup struct {
	Cluster                        string // vc/cluster, or the OpenShift cluster
	Owner, By                      string
	Kind                           string // vms | pvs
	Total, Old, Moved, Split, Gone int
	Slower, PathBad                int
	Done                           float64 // moved share of the cluster's VMs (0..1)
}

// MigPoint is the migration on one day.
type MigPoint struct {
	At                      time.Time
	Old, Moved, Split, Gone int
}

// LatStats is a VM's latency over a window.
type LatStats struct {
	Median, P95 float64
	Samples     int
	From, To    time.Time
}

// MigVMRow is one VM of a migration.
type MigVMRow struct {
	VC, Name, Cluster, Host string
	Owner                   string
	State                   string // old | moved | split | gone
	OldDevices, NewDevices  int
	MovedAt                 *time.Time        `json:",omitempty"` // the build that first saw it off the old arrays
	MovedAfter              *time.Time        `json:",omitempty"` // the build before: the move happened between the two
	Path                    *topology.MigPath `json:",omitempty"`
	PathState               string            `json:",omitempty"`
	PathNote                string            `json:",omitempty"`
	Before, After           *LatStats         `json:",omitempty"`
	LatNote                 string            `json:",omitempty"`
	Slower                  bool              `json:",omitempty"`
	Layer                   string            `json:",omitempty"` // layer at fault after the move (docs/latency-budget.md)
	LayerText               string            `json:",omitempty"`
}

// MigPVRow is one OpenShift PV on the old or new arrays.
type MigPVRow struct {
	Cluster, Name, Claim, Namespace string
	Array, State, Owner             string
}

// migFull is everything about one migration for one snapshot.
type migFull struct {
	M           Migration
	Start       time.Time
	HistoryFrom string
	Counts      MigCounts
	Groups      []MigGroup
	Progress    []MigPoint
	Rows        []MigVMRow
	PVs         []MigPVRow
	Notes       []string
	Errors      []string
	At          time.Time
}

// MigStatus is the answer of GET /api/migrations/{id}.
type MigStatus struct {
	Migration   Migration
	Start       time.Time
	HistoryFrom string `json:",omitempty"`
	Counts      MigCounts
	Groups      []MigGroup
	Progress    []MigPoint
	Rows        []MigVMRow
	Total       int
	PVs         []MigPVRow
	PVTotal     int
	Notes       []string
	Errors      []string
	SlowRatio   float64
	At          time.Time
}

// MigRow is one migration in the list.
type MigRow struct {
	Migration
	Counts MigCounts
	Error  string `json:",omitempty"`
}

func (s *Server) migrationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/migrations", func(w http.ResponseWriter, r *http.Request) {
		ms, _, err := s.migBook().load(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		ref, err := s.Snaps.Acquire()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer ref.Release()
		rows := make([]MigRow, 0, len(ms))
		for _, m := range ms {
			row := MigRow{Migration: m}
			if f, err := s.migStatus(ref.Snap, m); err != nil {
				row.Error = err.Error()
			} else {
				row.Counts = f.Counts
			}
			rows = append(rows, row)
		}
		writeJSON(w, map[string]any{"Migrations": rows, "Where": s.migBook().Store.Where()})
	})
	mux.HandleFunc("POST /api/migrations", func(w http.ResponseWriter, r *http.Request) {
		var in Migration
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("send {Name, Old: [{Platform, Name}], New: [{Platform, Name}]}"))
			return
		}
		ref, err := s.Snaps.Acquire()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer ref.Release()
		m, err := s.checkMigration(ref.Snap, in)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		m.ID, m.By, m.Created = newPlanID(), s.planUser(r), time.Now().UTC()
		err = s.migBook().update(r.Context(), func(ms []Migration) ([]Migration, error) {
			if len(ms) >= maxMigrations {
				return nil, fmt.Errorf("at most %d migrations: delete a finished one first", maxMigrations)
			}
			return append(ms, m), nil
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		slog.Info("migration saved", "name", m.Name, "user", m.By)
		writeJSON(w, m)
	})
	mux.HandleFunc("DELETE /api/migrations/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, found := r.PathValue("id"), false
		err := s.migBook().update(r.Context(), func(ms []Migration) ([]Migration, error) {
			return slices.DeleteFunc(ms, func(m Migration) bool {
				found = found || m.ID == id
				return m.ID == id
			}), nil
		})
		switch {
		case err != nil:
			writeErr(w, http.StatusInternalServerError, err)
		case !found:
			writeErr(w, http.StatusNotFound, errors.New("no such migration"))
		default:
			slog.Info("migration deleted", "id", id, "user", s.planUser(r))
			writeJSON(w, map[string]string{"Deleted": id})
		}
	})
	mux.HandleFunc("GET /api/migrations/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, code, err := s.MigrationStatus(r.Context(), r.PathValue("id"), r.URL.Query(), page(r))
		if err != nil {
			writeErr(w, code, err)
			return
		}
		writeJSON(w, st)
	})
	mux.HandleFunc("GET /api/migrations/{id}/csv", func(w http.ResponseWriter, r *http.Request) {
		f, code, err := s.migFullByID(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, code, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="sanset-migration-%s.csv"`, safeFile(f.M.Name)))
		_, _ = w.Write([]byte(migCSV(f)))
	})
}

var reSafeFile = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeFile(s string) string {
	return cmp.Or(strings.Trim(reSafeFile.ReplaceAllString(s, "-"), "-"), "migration")
}

// checkMigration validates a new migration against the arrays SANset knows.
func (s *Server) checkMigration(t *topology.Snapshot, in Migration) (Migration, error) {
	out := Migration{Name: strings.TrimSpace(in.Name), Note: strings.TrimSpace(in.Note)}
	if out.Name == "" || len(out.Name) > 80 {
		return out, errors.New("give the migration a name (up to 80 characters)")
	}
	if len(out.Note) > 500 {
		return out, errors.New("the note is at most 500 characters")
	}
	if len(in.Old) == 0 || len(in.New) == 0 || len(in.Old)+len(in.New) > 20 {
		return out, errors.New("name at least one old and one new array (at most 20 in all)")
	}
	seen := map[string]bool{}
	fix := func(list []MigArray) ([]MigArray, error) {
		var res []MigArray
		for _, a := range list {
			row, err := s.findArray(t, strings.TrimSpace(a.Name), a.Platform)
			if err != nil {
				return nil, err
			}
			x := MigArray{Platform: row.Platform, Name: row.Name}
			if seen[x.key()] {
				return nil, fmt.Errorf("%s is named twice", x.Name)
			}
			seen[x.key()] = true
			res = append(res, x)
		}
		return res, nil
	}
	var err error
	if out.Old, err = fix(in.Old); err != nil {
		return out, err
	}
	if out.New, err = fix(in.New); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Server) migFullByID(ctx context.Context, id string) (*migFull, int, error) {
	ms, _, err := s.migBook().load(ctx)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	i := slices.IndexFunc(ms, func(m Migration) bool { return m.ID == id || strings.EqualFold(m.Name, id) })
	if i < 0 {
		return nil, http.StatusNotFound, toolErr{"no migration " + id + "; list them with GET /api/migrations"}
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, http.StatusServiceUnavailable, err
	}
	defer ref.Release()
	f, err := s.migStatus(ref.Snap, ms[i])
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	return f, 0, nil
}

// MigrationStatus is one migration with its VM rows filtered and paged:
// show (old, moved, split, gone, slower, paths, all), cluster, q, sort.
func (s *Server) MigrationStatus(ctx context.Context, id string, q map[string][]string, p topology.Page) (*MigStatus, int, error) {
	f, code, err := s.migFullByID(ctx, id)
	if err != nil {
		return nil, code, err
	}
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	rows := filterMigRows(f.Rows, get("show"), get("cluster"), get("q"))
	sortMigRows(rows, p.Sort)
	st := &MigStatus{Migration: f.M, Start: f.Start, HistoryFrom: f.HistoryFrom, Counts: f.Counts, Groups: f.Groups, Progress: f.Progress,
		Rows: []MigVMRow{}, Total: len(rows), PVs: f.PVs, PVTotal: len(f.PVs), Notes: f.Notes, Errors: f.Errors, SlowRatio: migSlowRatio, At: f.At}
	if p.Offset < len(rows) {
		st.Rows = rows[p.Offset:min(len(rows), p.Offset+p.Limit)]
	}
	if len(st.PVs) > migRowsMax {
		st.PVs = st.PVs[:migRowsMax]
	}
	return st, 0, nil
}

func filterMigRows(all []MigVMRow, show, cluster, text string) []MigVMRow {
	text = strings.ToLower(strings.TrimSpace(text))
	var out []MigVMRow
	for _, r := range all {
		switch show {
		case "", "all":
		case "slower":
			if !r.Slower {
				continue
			}
		case "paths":
			if r.PathState != migPathWarn && r.PathState != migPathCrit {
				continue
			}
		default:
			if r.State != show {
				continue
			}
		}
		if cluster != "" && r.VC+"/"+r.Cluster != cluster && r.Cluster != cluster {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(r.VC+"/"+r.Name+" "+r.Cluster+" "+r.Host+" "+r.Owner), text) {
			continue
		}
		out = append(out, r)
	}
	return out
}

var migStateRank = map[string]int{migStateSplit: 0, migStateOld: 1, migStateMoved: 2, migStateGone: 3}

// sortMigRows: default puts slower VMs and bad paths first, then split, old, moved.
func sortMigRows(rows []MigVMRow, by string) {
	desc := strings.HasPrefix(by, "-")
	key := strings.TrimLeft(by, "+-")
	slices.SortStableFunc(rows, func(a, b MigVMRow) int {
		var c int
		switch key {
		case "name":
			c = cmp.Compare(a.Name, b.Name)
		case "cluster":
			c = cmp.Compare(a.VC+"/"+a.Cluster, b.VC+"/"+b.Cluster)
		case "state":
			c = cmp.Compare(migStateRank[a.State], migStateRank[b.State])
		case "moved":
			c = cmp.Compare(migTimeOr(a.MovedAt), migTimeOr(b.MovedAt))
		case "after":
			c = cmp.Compare(latOr(a.After), latOr(b.After))
		default:
			c = cmp.Or(cmp.Compare(b2i(b.Slower), b2i(a.Slower)), cmp.Compare(pathRank(a.PathState), pathRank(b.PathState)),
				cmp.Compare(migStateRank[a.State], migStateRank[b.State]))
		}
		if desc {
			c = -c
		}
		return cmp.Or(c, cmp.Compare(a.VC+"/"+a.Name, b.VC+"/"+b.Name))
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func pathRank(s string) int {
	switch s {
	case migPathCrit:
		return 0
	case migPathWarn:
		return 1
	}
	return 2
}

func migTimeOr(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

func latOr(l *LatStats) float64 {
	if l == nil {
		return -1
	}
	return l.Median
}

// migStatus builds (or takes from the cache) one migration's whole answer.
func (s *Server) migStatus(t *topology.Snapshot, m Migration) (*migFull, error) {
	sha, _ := s.Snaps.Info()
	def, _ := json.Marshal(m)
	return s.migCache().getTTL(sha+"|"+string(def), migTTL, held(s.Snaps, t, func() (*migFull, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return s.loadMigration(ctx, t, m)
	}))
}

// devArrays is the NAA -> array map, kept per snapshot.
func (s *Server) devArrays(t *topology.Snapshot) (map[string]string, error) {
	v, err := s.pageCache.get(t, "dev-arrays", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return t.DeviceArrays(ctx)
	})
	if err != nil {
		return nil, err
	}
	return v.(map[string]string), nil
}

// migVMState is one VM's devices on the old and new arrays in one state.
func migVMState(st topology.ObjState, devArr map[string]string, old, nw map[string]bool) (state string, nOld, nNew int) {
	if !topology.MigExists(st) {
		return migStateGone, 0, 0
	}
	for _, n := range topology.MigDevices(st) {
		a := devArr[n]
		switch {
		case old[a]:
			nOld++
		case nw[a]:
			nNew++
		}
	}
	switch {
	case nOld > 0 && nNew > 0:
		return migStateSplit, nOld, nNew
	case nOld > 0:
		return migStateOld, nOld, nNew
	case nNew > 0:
		return migStateMoved, nOld, nNew
	}
	return migStateGone, 0, 0
}

// migTrack is one VM's states from the start of a migration to now.
type migTrack struct {
	inScope    bool   // on the old arrays at the start, or at any build since
	movedAt    string // the build that first saw it off the old arrays (the newest such change); "" none seen
	movedAfter string // the build before it
	start      string // its state at the start
}

// trackVM walks a VM's deltas (newest first) back to start and says whether
// it belongs to the migration and when it left the old arrays. Pure, for tests.
func trackVM(now topology.ObjState, deltas []topology.Delta, start string, devArr map[string]string, old, nw map[string]bool) migTrack {
	var tr migTrack
	cur := now
	curState, _, _ := migVMState(cur, devArr, old, nw)
	if curState == migStateOld || curState == migStateSplit {
		tr.inScope = true
	}
	ds := append([]topology.Delta(nil), deltas...)
	sort.SliceStable(ds, func(i, j int) bool { return ds[i].Until > ds[j].Until })
	for _, d := range ds {
		if d.Until <= start {
			break
		}
		prev, _ := topology.ReverseApply(cur, []topology.Delta{d}, d.Since)
		ps, _, _ := migVMState(prev, devArr, old, nw)
		if ps == migStateOld || ps == migStateSplit {
			tr.inScope = true
			if tr.movedAt == "" && (curState == migStateMoved || curState == migStateGone) {
				tr.movedAt, tr.movedAfter = d.Until, d.Since
			}
		}
		cur, curState = prev, ps
	}
	if curState == migStateOld || curState == migStateSplit {
		tr.inScope = true
	}
	tr.start = curState
	return tr
}

// migStateAt is a VM's state at time at (RFC 3339 UTC).
func migStateAt(now topology.ObjState, deltas []topology.Delta, at string, devArr map[string]string, old, nw map[string]bool) string {
	st, _ := topology.ReverseApply(now, deltas, at)
	x, _, _ := migVMState(st, devArr, old, nw)
	return x
}

func (s *Server) loadMigration(ctx context.Context, t *topology.Snapshot, m Migration) (*migFull, error) {
	now := evalAt(ctx)
	f := &migFull{M: m, Rows: []MigVMRow{}, PVs: []MigPVRow{}, Groups: []MigGroup{}, Progress: []MigPoint{}, Notes: []string{}, Errors: []string{}, At: now}
	devArr, err := s.devArrays(t)
	if err != nil {
		return nil, err
	}
	old, nw := map[string]bool{}, map[string]bool{}
	for _, a := range m.Old {
		old[a.key()] = true
	}
	for _, a := range m.New {
		nw[a.key()] = true
	}
	var naas, newNAAs []string
	for n, a := range devArr {
		if old[a] || nw[a] {
			naas = append(naas, n)
		}
		if nw[a] {
			newNAAs = append(newNAAs, n)
		}
	}
	sort.Strings(naas)
	sort.Strings(newNAAs)
	start := m.Created.UTC()
	vms, hist, err := t.MigrationVMs(ctx, naas, start.Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	f.HistoryFrom = hist
	if ht, err := time.Parse(time.RFC3339, hist); err == nil && ht.After(start) {
		start = ht
		f.Notes = append(f.Notes, "SANset's history starts "+ht.Local().Format("2 Jan 15:04")+", after the migration was created: VMs moved before that, and no longer on the old arrays, are not counted as moved.")
	} else if hist == "" {
		f.Notes = append(f.Notes, "This topology keeps no per-object history yet: moved VMs are those on the new arrays now, and progress over time is not known.")
	}
	f.Start = start
	startS := start.Format(time.RFC3339)
	rules := compileOwners(s.owners())
	tracks := map[string]migTrack{}
	var keys []string
	for k, v := range vms {
		tr := trackVM(v.Now, v.Deltas, startS, devArr, old, nw)
		st, _, _ := migVMState(v.Now, devArr, old, nw)
		if !tr.inScope && hist != "" {
			if st == migStateMoved {
				f.Counts.NewOnly++
			}
			continue
		}
		if !tr.inScope && st != migStateMoved {
			continue
		}
		tracks[k] = tr
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var onNew []string
	for _, k := range keys {
		v := vms[k]
		st, nOld, nNew := migVMState(v.Now, devArr, old, nw)
		vc, name := splitVMKey(k)
		cl := topology.MigField(v.Now, "cluster")
		if cl == "" {
			// gone: its last known cluster
			for _, d := range v.Deltas {
				if c := d.Old["cluster"]; c != "" {
					cl = c
					break
				}
			}
		}
		row := MigVMRow{VC: vc, Name: name, Cluster: cl, Host: topology.MigField(v.Now, "host"), State: st, OldDevices: nOld, NewDevices: nNew}
		row.Owner, _ = ownerOf(rules, &topology.Holding{Cluster: cl})
		if tr := tracks[k]; tr.movedAt != "" && st != migStateOld {
			if at, err := time.Parse(time.RFC3339, tr.movedAt); err == nil {
				row.MovedAt = &at
			}
			if af, err := time.Parse(time.RFC3339, tr.movedAfter); err == nil {
				row.MovedAfter = &af
			}
		}
		if st == migStateMoved || st == migStateSplit {
			onNew = append(onNew, k)
		}
		f.Rows = append(f.Rows, row)
	}
	// Path health on the new arrays.
	var ports []string
	for _, a := range m.New {
		if inv, err := t.DecomInventory(ctx, a.Platform, a.Name); err == nil {
			for _, p := range inv.Ports {
				ports = append(ports, p.WWPN)
			}
		}
	}
	paths, err := t.MigrationPaths(ctx, onNew, newNAAs, ports)
	if err != nil {
		f.Errors = append(f.Errors, "path health: "+err.Error())
	}
	byKey := map[string]int{}
	for i := range f.Rows {
		r := &f.Rows[i]
		byKey[r.VC+"/"+r.Name] = i
		if r.State == migStateMoved || r.State == migStateSplit {
			r.Path = paths[r.VC+"/"+r.Name]
			r.PathState, r.PathNote = migPathVerdict(r.Path)
		}
	}
	// Latency before vs after.
	if s.Metrics == nil {
		f.Notes = append(f.Notes, "Latency before and after is not compared: the metrics store is not configured.")
	} else if err := s.migLatency(ctx, t, f.Rows, now); err != nil {
		f.Errors = append(f.Errors, "latency: "+err.Error())
	}
	// Counts and groups.
	groups := map[string]*MigGroup{}
	var gOrder []string
	for _, r := range f.Rows {
		f.Counts.VMs++
		k := r.VC + "/" + r.Cluster
		g := groups[k]
		if g == nil {
			g = &MigGroup{Cluster: k, Kind: "vms"}
			g.Owner, g.By = ownerOf(rules, &topology.Holding{Cluster: r.Cluster})
			groups[k] = g
			gOrder = append(gOrder, k)
		}
		g.Total++
		switch r.State {
		case migStateOld:
			f.Counts.Old++
			g.Old++
		case migStateMoved:
			f.Counts.Moved++
			g.Moved++
		case migStateSplit:
			f.Counts.Split++
			g.Split++
		default:
			f.Counts.Gone++
			g.Gone++
		}
		if r.Slower {
			f.Counts.Slower++
			g.Slower++
		}
		if r.Before != nil && r.After != nil {
			f.Counts.Compared++
		}
		if r.PathState == migPathWarn || r.PathState == migPathCrit {
			f.Counts.PathBad++
			g.PathBad++
		}
	}
	// PVs: where they are now (the history keeps no PVs).
	if pvs, err := s.pvArrays(t, devArr); err != nil {
		f.Errors = append(f.Errors, "OpenShift PVs: "+err.Error())
	} else {
		for _, p := range pvs {
			st := ""
			switch {
			case old[p.Array]:
				st = migStateOld
				f.Counts.PVOld++
			case nw[p.Array]:
				st = migStateMoved
				f.Counts.PVNew++
			default:
				continue
			}
			f.Counts.PVs++
			owner, _ := ownerOf(rules, &topology.Holding{OCP: p.Cluster, Namespace: p.Namespace})
			f.PVs = append(f.PVs, MigPVRow{Cluster: p.Cluster, Name: p.Name, Claim: p.Claim, Namespace: p.Namespace, Array: p.Array, State: st, Owner: owner})
			k := "ocp:" + p.Cluster
			g := groups[k]
			if g == nil {
				g = &MigGroup{Cluster: p.Cluster, Kind: "pvs", Owner: p.Cluster, By: "use"}
				groups[k] = g
				gOrder = append(gOrder, k)
			}
			g.Total++
			if st == migStateOld {
				g.Old++
			} else {
				g.Moved++
			}
		}
		if f.Counts.PVs > 0 {
			f.Notes = append(f.Notes, "OpenShift PVs are shown as they are now: SANset keeps no history of PVs, so they have no progress line.")
		}
		slices.SortStableFunc(f.PVs, func(a, b MigPVRow) int {
			return cmp.Or(cmp.Compare(migStateRank[a.State], migStateRank[b.State]), cmp.Compare(a.Cluster+a.Claim+a.Name, b.Cluster+b.Claim+b.Name))
		})
	}
	for _, k := range gOrder {
		g := groups[k]
		if g.Total > 0 {
			g.Done = float64(g.Moved) / float64(g.Total)
		}
		f.Groups = append(f.Groups, *g)
	}
	slices.SortStableFunc(f.Groups, func(a, b MigGroup) int {
		return cmp.Or(cmp.Compare(b.Old+b.Split, a.Old+a.Split), cmp.Compare(a.Cluster, b.Cluster))
	})
	// Progress: one point a day from the start, and now.
	if hist != "" {
		f.Progress = migProgress(vms, keys, start, now, devArr, old, nw)
	}
	_ = byKey
	return f, nil
}

func (s *Server) pvArrays(t *topology.Snapshot, devArr map[string]string) ([]topology.PVPlace, error) {
	v, err := s.pageCache.get(t, "pv-arrays", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return t.PVArrays(ctx, devArr)
	})
	if err != nil {
		return nil, err
	}
	return v.([]topology.PVPlace), nil
}

// migProgress counts the VMs per state on each day since start.
func migProgress(vms map[string]*topology.MigVM, keys []string, start, now time.Time, devArr map[string]string, old, nw map[string]bool) []MigPoint {
	step := 24 * time.Hour
	if n := now.Sub(start) / step; n > migProgressMax {
		step = now.Sub(start) / migProgressMax
	}
	var times []time.Time
	for at := start; at.Before(now); at = at.Add(step) {
		times = append(times, at)
	}
	times = append(times, now)
	out := make([]MigPoint, 0, len(times))
	for _, at := range times {
		p := MigPoint{At: at}
		as := at.UTC().Format(time.RFC3339)
		for _, k := range keys {
			v := vms[k]
			switch migStateAt(v.Now, v.Deltas, as, devArr, old, nw) {
			case migStateOld:
				p.Old++
			case migStateMoved:
				p.Moved++
			case migStateSplit:
				p.Split++
			default:
				p.Gone++
			}
		}
		out = append(out, p)
	}
	return out
}

// migPathVerdict judges a VM's paths to its devices on the new arrays. Pure, for tests.
func migPathVerdict(p *topology.MigPath) (string, string) {
	if p == nil {
		return migPathUnknown, "no FC path to its new devices in the topology (an IP device, or the host's HBAs are not known)"
	}
	var bad, warn []string
	if p.Unseen > 0 {
		bad = append(bad, fmt.Sprintf("its host does not see %s", dplural(p.Unseen, "new device")))
	}
	if p.Dead > 0 {
		bad = append(bad, dplural(p.Dead, "dead path"))
	}
	if p.MinPaths != nil && *p.MinPaths < 2 {
		warn = append(warn, fmt.Sprintf("only %s to a new device", dplural(*p.MinPaths, "path")))
	}
	if p.FC && p.Zoning && len(p.Fabrics) < 2 {
		if len(p.Fabrics) == 0 {
			bad = append(bad, "no HBA of its host is zoned and logged in with a new array port")
		} else {
			warn = append(warn, "zoned to the new array on fabric "+p.Fabrics[0]+" only")
		}
	}
	switch {
	case len(bad) > 0:
		return migPathCrit, upFirst(strings.Join(append(bad, warn...), "; "))
	case len(warn) > 0:
		return migPathWarn, upFirst(strings.Join(warn, "; "))
	}
	var parts []string
	if p.MinPaths != nil {
		parts = append(parts, fmt.Sprintf("at least %s per device", dplural(*p.MinPaths, "path")))
	} else {
		parts = append(parts, "path counts not in the export")
	}
	if p.FC && p.Zoning {
		parts = append(parts, "fabrics "+strings.Join(p.Fabrics, " and "))
	} else if p.FC {
		parts = append(parts, "fabrics not read")
	}
	if p.MinPaths == nil && !(p.FC && p.Zoning) {
		return migPathUnknown, upFirst(strings.Join(parts, ", "))
	}
	return migPathOK, upFirst(strings.Join(parts, ", "))
}

// latStats is the median and 95th percentile of samples. Pure, for tests.
func latStats(vals []float64) *LatStats {
	if len(vals) == 0 {
		return nil
	}
	v := append([]float64(nil), vals...)
	sort.Float64s(v)
	q := func(p float64) float64 {
		i := p * float64(len(v)-1)
		lo := int(math.Floor(i))
		hi := min(lo+1, len(v)-1)
		return v[lo] + (v[hi]-v[lo])*(i-float64(lo))
	}
	return &LatStats{Median: math.Round(q(0.5)*100) / 100, P95: math.Round(q(0.95)*100) / 100, Samples: len(v)}
}

// slowerAfter: the VM runs slower after the move than before. Pure, for tests.
func slowerAfter(before, after *LatStats) bool {
	if before == nil || after == nil {
		return false
	}
	med := after.Median >= before.Median*migSlowRatio && after.Median-before.Median >= migSlowMedianMs
	p95 := after.P95 >= before.P95*migSlowRatio && after.P95-before.P95 >= migSlowP95Ms
	return med || p95
}

// migWindows is the after window of a VM moved at moved (from the move or a
// day ago, the later, to now) and the before window: the same hours of the
// week, whole weeks back, ending before the move. ok false: under
// migMinWindow since the move.
func migWindows(moved, now time.Time) (after, before [2]time.Time, weeks int, ok bool) {
	from := moved
	if now.Sub(from) > migWindow {
		from = now.Add(-migWindow)
	}
	if now.Sub(from) < migMinWindow {
		return after, before, 0, false
	}
	after = [2]time.Time{from, now}
	week := 7 * 24 * time.Hour
	weeks = int(math.Ceil(float64(now.Sub(moved)) / float64(week)))
	weeks = max(weeks, 1)
	before = [2]time.Time{from.Add(-time.Duration(weeks) * week), now.Add(-time.Duration(weeks) * week)}
	return after, before, weeks, true
}

// migLatency reads latency before and after for every moved or split VM
// with a known move time: one range read per vCenter, week shift and chunk
// of VMs, then the layer at fault for the slowest few.
func (s *Server) migLatency(ctx context.Context, t *topology.Snapshot, rows []MigVMRow, now time.Time) error {
	type want struct {
		i             int
		after, before [2]time.Time
	}
	type grp struct {
		vc    string
		shift int
	}
	groups := map[grp][]want{}
	for i := range rows {
		r := &rows[i]
		if r.State != migStateMoved && r.State != migStateSplit {
			continue
		}
		if r.MovedAt == nil {
			r.LatNote = "moved before SANset's history starts: no time to compare around"
			continue
		}
		a, b, wk, ok := migWindows(*r.MovedAt, now)
		if !ok {
			r.LatNote = "moved less than 2 hours ago: too soon to compare"
			continue
		}
		groups[grp{r.VC, wk}] = append(groups[grp{r.VC, wk}], want{i, a, b})
	}
	var gs []grp
	for g := range groups {
		gs = append(gs, g)
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].vc < gs[j].vc || gs[i].vc == gs[j].vc && gs[i].shift < gs[j].shift })
	read := func(vc string, names []string, from, to time.Time) (map[string][][2]float64, error) {
		q := fmt.Sprintf(`max by (vc, vm) (%s{vc=%q,vm=~%s})`, migLatencyMetric, vc, metricRE(names))
		ser, err := s.Metrics.QueryRange(ctx, q, from, to, migStep)
		if err != nil {
			return nil, err
		}
		out := map[string][][2]float64{}
		for _, x := range ser {
			out[x.Labels["vm"]] = maxPts(out[x.Labels["vm"]], x.Points)
		}
		return out, nil
	}
	inWin := func(pts [][2]float64, w [2]time.Time) []float64 {
		var v []float64
		for _, p := range pts {
			if p[0] >= float64(w[0].Unix()) && p[0] <= float64(w[1].Unix()) && !math.IsNaN(p[1]) {
				v = append(v, p[1])
			}
		}
		return v
	}
	var firstErr error
	for _, g := range gs {
		ws := groups[g]
		for i := 0; i < len(ws); i += migNameChunk {
			chunk := ws[i:min(i+migNameChunk, len(ws))]
			var names []string
			from := now
			for _, w := range chunk {
				names = append(names, rows[w.i].Name)
				if w.after[0].Before(from) {
					from = w.after[0]
				}
			}
			shift := time.Duration(g.shift) * 7 * 24 * time.Hour
			after, err := read(g.vc, names, from, now)
			if err == nil {
				var before map[string][][2]float64
				if before, err = read(g.vc, names, from.Add(-shift), now.Add(-shift)); err == nil {
					for _, w := range chunk {
						r := &rows[w.i]
						r.After, r.Before = latStats(inWin(after[r.Name], w.after)), latStats(inWin(before[r.Name], w.before))
						if r.After != nil {
							r.After.From, r.After.To = w.after[0], w.after[1]
						}
						if r.Before != nil {
							r.Before.From, r.Before.To = w.before[0], w.before[1]
						}
						switch {
						case r.Before == nil && r.After == nil:
							r.LatNote = "no latency numbers for it"
						case r.Before == nil:
							r.LatNote = "no latency numbers from before the move"
						case r.After == nil:
							r.LatNote = "no latency numbers since the move"
						}
						r.Slower = slowerAfter(r.Before, r.After)
					}
				}
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	// The layer at fault, for the slowest few.
	var slow []int
	for i := range rows {
		if rows[i].Slower {
			slow = append(slow, i)
		}
	}
	sort.Slice(slow, func(a, b int) bool {
		ra, rb := rows[slow[a]], rows[slow[b]]
		return ra.After.Median-ra.Before.Median > rb.After.Median-rb.Before.Median
	})
	for n, i := range slow {
		r := &rows[i]
		if n >= migLayerVMs {
			r.LayerText = "not read (only the slowest " + fmt.Sprint(migLayerVMs) + " are)"
			continue
		}
		vm, err := s.vmDetail(t, r.VC, r.Name)
		if err != nil || vm == nil {
			continue
		}
		rng := r.After.To.Sub(r.After.From).Round(time.Hour)
		h, err := s.budgetHistory(ctx, t, vm, max(rng, time.Hour), "write")
		if err != nil {
			continue
		}
		r.Layer, r.LayerText = h.Owner, h.Text
	}
	return firstErr
}

// migCSV is every VM and PV row of a migration as CSV for Excel (as the UI
// exports: BOM, CRLF, quoted cells, formula-like text made text).
func migCSV(f *migFull) string {
	var b strings.Builder
	b.WriteString("\uFEFF")
	cell := func(v string) string {
		if v != "" && strings.ContainsAny(v[:1], "=+-@") {
			v = "'" + v
		}
		return `"` + strings.ReplaceAll(v, `"`, `""`) + `"`
	}
	row := func(cells ...string) {
		for i, c := range cells {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(cell(c))
		}
		b.WriteString("\r\n")
	}
	num := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	tm := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Local().Format("2006-01-02 15:04:05")
	}
	row("kind", "vcenter_or_ocp", "name", "cluster", "host", "owner", "state", "old_devices", "new_devices", "moved_at", "path", "path_note",
		"before_median_ms", "before_p95_ms", "after_median_ms", "after_p95_ms", "slower", "layer", "note")
	for n, r := range f.Rows {
		if n >= migCSVMax {
			break
		}
		var bm, bp, am, ap string
		if r.Before != nil {
			bm, bp = num(r.Before.Median), num(r.Before.P95)
		}
		if r.After != nil {
			am, ap = num(r.After.Median), num(r.After.P95)
		}
		slower := ""
		if r.Slower {
			slower = "yes"
		}
		row("vm", r.VC, r.Name, r.Cluster, r.Host, r.Owner, r.State, fmt.Sprint(r.OldDevices), fmt.Sprint(r.NewDevices), tm(r.MovedAt),
			r.PathState, r.PathNote, bm, bp, am, ap, slower, r.Layer, strings.Join(slices.DeleteFunc([]string{r.LayerText, r.LatNote}, func(v string) bool { return v == "" }), "; "))
	}
	for _, p := range f.PVs {
		row("pv", p.Cluster, cmp.Or(p.Claim, p.Name), p.Namespace, "", p.Owner, p.State, "", "", "", "", "", "", "", "", "", "", "", p.Array)
	}
	return b.String()
}
