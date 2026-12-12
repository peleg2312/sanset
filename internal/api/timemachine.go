package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Time machine (docs/time-machine.md): a VM, ESXi host or device "as it was"
// at a past time, for post-mortems. The path comes from the snapshot's
// per-object history (topology/timemachine*.go); around it: latency T±2h,
// incidents open at T, maintenance windows, changes in the 24 h before T and
// "who is hurting it" for the window ending at T.

func (s *Server) timeMachineRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/timemachine/{kind}/{key...}", s.snap(s.timeMachine))
}

// TimeMachinePath is the part that depends on the snapshot alone (cached per snapshot).
type TimeMachinePath struct {
	*topology.TimeView
	ChangesBefore      []topology.Change // on the path, the 24 h before T, newest first (50 at most)
	ChangesBeforeTotal int
	ChangesAfter       int // on the path between T and now: what the "now" column has on top
}

type tmLatency struct {
	Label      string
	Start, End time.Time
	Series     map[string][]Series
	Note       string `json:",omitempty"`
	Error      string `json:",omitempty"`
}

type timeMachineResp struct {
	*TimeMachinePath
	Incidents          []IncidentRow // open at T and on this path
	IncidentsElsewhere int           // open at T elsewhere
	Maintenance        []config.MaintWindow
	Latency            *tmLatency
	Diagnosis          *contentionResp `json:",omitempty"`
	DiagnosisNote      string          `json:",omitempty"`
}

// tmWindow is the latency window around T.
const tmWindow = 2 * time.Hour

// parseAt reads at= (RFC 3339, or Unix seconds). Not in the future.
func parseAt(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return time.Time{}, errors.New("at: give a time, RFC 3339 (2026-12-08T03:12:00+02:00)")
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		n, nerr := strconv.ParseInt(v, 10, 64)
		if nerr != nil {
			return t, errors.New("at: want RFC 3339 (2026-12-08T03:12:00+02:00) or Unix seconds")
		}
		t = time.Unix(n, 0)
	}
	if t.After(now.Add(time.Minute)) {
		return t, errors.New("at: in the future")
	}
	return t, nil
}

func tmKindOK(kind, key string) error {
	switch kind {
	case "vm", "host":
		if vc, name, ok := strings.Cut(key, "/"); !ok || vc == "" || name == "" {
			return fmt.Errorf("%s: key is vcenter/name", kind)
		}
	case "lun":
		if key == "" {
			return errors.New("lun: key is the device NAA")
		}
	default:
		return errors.New("kind: one of vm, host, lun")
	}
	return nil
}

func (s *Server) timeMachine(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	kind, key := r.PathValue("kind"), r.PathValue("key")
	if err := tmKindOK(kind, key); err != nil {
		return nil, httpErr{http.StatusBadRequest, err}
	}
	at, err := parseAt(r.URL.Query().Get("at"), time.Now())
	if err != nil {
		return nil, httpErr{http.StatusBadRequest, err}
	}
	return s.timeMachineAt(r.Context(), t, kind, key, at)
}

// timeMachineAt answers for one object at T (the API and the MCP tool).
func (s *Server) timeMachineAt(ctx context.Context, t *topology.Snapshot, kind, key string, at time.Time) (*timeMachineResp, error) {
	at = at.Truncate(time.Minute)
	p, err := s.tmCache.get(t, kind+"|"+key+"|"+strconv.FormatInt(at.Unix(), 10), func() (*TimeMachinePath, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return tmPath(ctx, t, kind, key, at)
	})
	if err != nil {
		return nil, err
	}
	out := &timeMachineResp{TimeMachinePath: p, Incidents: []IncidentRow{}, Maintenance: []config.MaintWindow{}}
	refs := map[string]bool{}
	for _, r := range p.ThenRefs {
		refs[r] = true
	}
	s.tmIncidents(ctx, out, refs, at)
	s.tmMaintenance(out, refs, at)
	if s.Metrics != nil {
		lctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		parallel(func() { out.Latency = s.tmLatency(lctx, t, kind, key, at, p) },
			func() { s.tmDiagnosis(t, out, kind, key, at, p) })
	} else {
		out.Latency = &tmLatency{Note: "metrics store not configured"}
	}
	return out, nil
}

// tmPath is the snapshot part: the path then and now and the changes around T.
func tmPath(ctx context.Context, t *topology.Snapshot, kind, key string, at time.Time) (*TimeMachinePath, error) {
	v, err := t.ObjectAt(ctx, kind, key, at)
	if err != nil {
		return nil, err
	}
	out := &TimeMachinePath{TimeView: v, ChangesBefore: []topology.Change{}}
	refs := map[string]bool{}
	for _, r := range v.ThenRefs {
		refs[r] = true
	}
	if rel, err := t.RelatedRefs(ctx, kind, key); err == nil {
		for _, r := range rel {
			refs[r] = true
		}
	}
	list := make([]string, 0, len(refs))
	for r := range refs {
		list = append(list, r)
	}
	slices.Sort(list)
	v.ThenRefs = list
	atS := at.UTC().Format(time.RFC3339)
	before, err := t.Changes(ctx, topology.ChangeQuery{Refs: list, From: at.Add(-24 * time.Hour).UTC().Format(time.RFC3339), To: atS, PathOnly: true}, topology.Page{Limit: 50})
	if err != nil {
		return nil, err
	}
	out.ChangesBefore, out.ChangesBeforeTotal = before.Rows, before.Total
	if out.ChangesBefore == nil {
		out.ChangesBefore = []topology.Change{}
	}
	after, err := t.Changes(ctx, topology.ChangeQuery{Refs: list, From: at.Add(time.Second).UTC().Format(time.RFC3339), PathOnly: true}, topology.Page{Limit: 1})
	if err != nil {
		return nil, err
	}
	out.ChangesAfter = after.Total
	return out, nil
}

// tmIncidents lists the incidents open at T that touch the path.
func (s *Server) tmIncidents(ctx context.Context, out *timeMachineResp, refs map[string]bool, at time.Time) {
	if s.Incidents == nil || s.Incidents.Engine == nil {
		return
	}
	st, err := s.Incidents.Engine.Get(ctx)
	if err != nil || st == nil {
		return
	}
	for _, in := range st.Incidents {
		if in.Start.After(at) || (in.End != nil && in.End.Before(at)) {
			continue
		}
		hit := refs[in.Element]
		for _, m := range in.Members {
			if hit {
				break
			}
			hit = refs[m.Element]
			for _, e := range append(slices.Clone(m.Subjects), m.Elements...) {
				hit = hit || refs[e]
			}
		}
		if !hit {
			out.IncidentsElsewhere++
			continue
		}
		out.Incidents = append(out.Incidents, incRow(in, at))
	}
}

// tmMaintenance lists the maintenance windows that covered the path at T.
func (s *Server) tmMaintenance(out *timeMachineResp, refs map[string]bool, at time.Time) {
	_, tr := s.triageNow()
	var names []string
	for r := range refs {
		names = append(names, r)
		if _, k, ok := strings.Cut(r, ":"); ok {
			names = append(names, k)
			if _, n, ok := strings.Cut(k, "/"); ok {
				names = append(names, n)
			}
		}
	}
	for _, w := range tr.Windows {
		from, to, err := w.Times()
		if err != nil || at.Before(from) || at.After(to) {
			continue
		}
		for _, n := range names {
			if windowMatch(w.Object, n) {
				out.Maintenance = append(out.Maintenance, w)
				break
			}
		}
	}
}

// tmLatency reads the object's latency and IOPS from T-2h to T+2h (or now).
func (s *Server) tmLatency(ctx context.Context, t *topology.Snapshot, kind, key string, at time.Time, p *TimeMachinePath) *tmLatency {
	start, end := at.Add(-tmWindow), at.Add(tmWindow)
	if now := time.Now(); end.After(now) {
		end = now
	}
	const step = 5 * time.Minute
	l := &tmLatency{Start: start, End: end, Series: map[string][]Series{}}
	qs := map[string]string{}
	vc, name, _ := strings.Cut(key, "/")
	switch kind {
	case "vm":
		l.Label = "VM latency (ms) and IOPS"
		sel := s.vmNameIndex(t).sel1(vc, name)
		for k, m := range map[string]string{"write": "sanset_vm_write_latency_ms", "read": "sanset_vm_read_latency_ms",
			"write_iops": "sanset_vm_write_iops", "read_iops": "sanset_vm_read_iops"} {
			qs[k] = vmSeriesQuery(m, sel, step)
		}
	case "host":
		l.Label = "ESXi HBA latency (ms) and IOPS, worst HBA"
		sel := esxSel(vc, name)
		for k, m := range map[string]string{"write": "sanset_esx_hba_write_latency_ms", "read": "sanset_esx_hba_read_latency_ms",
			"write_iops": "sanset_esx_hba_write_iops", "read_iops": "sanset_esx_hba_read_iops"} {
			if strings.HasSuffix(k, "_iops") {
				qs[k] = "sum(" + m + sel + ")"
			} else {
				qs[k] = "max(" + m + sel + ")"
			}
		}
	case "lun":
		d, err := t.LUN(ctx, key)
		if err != nil {
			l.Note = "device not in the current snapshot: no latency series to read"
			return l
		}
		// The storage group then, when it moved: its latency is what the device saw.
		if d.PowerMax != nil {
			for _, sec := range p.Sections {
				for _, f := range sec.Fields {
					if sec.Kind == "lun" && f.Field == "storage groups" && f.Changed && f.Then != "" {
						c := *d.PowerMax
						c.StorageGroups = strings.Split(f.Then, ", ")
						d2 := *d
						d2.PowerMax = &c
						d = &d2
					}
				}
			}
		}
		o, ok := deviceLatObj(d)
		if dev, dok := deviceOwnObj(d); dok {
			o, ok = dev, true
		}
		if !ok {
			l.Note = "no latency series for this device"
			return l
		}
		l.Label = o.Label + " " + o.ID + " latency (ms)"
		qs["write"], qs["read"] = o.write, o.read
	}
	keys := make([]string, 0, len(qs))
	for k := range qs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	res := make([][]Series, len(keys))
	errs := make([]error, len(keys))
	loads := make([]func(), len(keys))
	for i, k := range keys {
		loads[i] = func() { res[i], errs[i] = s.Metrics.QueryRange(ctx, qs[k], start, end, step) }
	}
	parallel(loads...)
	for i, k := range keys {
		if errs[i] != nil {
			l.Error = "metrics not readable: " + errs[i].Error()
			continue
		}
		l.Series[k] = res[i]
	}
	return l
}

// tmDiagnosis runs "who is hurting it" for the 3 h ending at T (VMs, and
// PowerMax devices by their storage group then).
func (s *Server) tmDiagnosis(t *topology.Snapshot, out *timeMachineResp, kind, key string, at time.Time, p *TimeMachinePath) {
	if time.Since(at) > 30*24*time.Hour {
		out.DiagnosisNote = "older than 30 days: the metrics window for who was hurting it is not kept"
		return
	}
	var c contReq
	switch kind {
	case "vm":
		vc, name, _ := strings.Cut(key, "/")
		c = contReq{kind: "vm", vc: vc, name: name}
	case "lun":
		for _, sec := range p.Sections {
			arr, sgs := "", ""
			for _, f := range sec.Fields {
				switch f.Field {
				case "array":
					if rest, ok := strings.CutPrefix(f.Then, "PowerMax "); ok {
						arr, _, _ = strings.Cut(rest, " ")
					}
				case "storage groups":
					sgs = f.Then
				}
			}
			if arr != "" && sgs != "" {
				sg, _, _ := strings.Cut(sgs, ", ")
				c = contReq{kind: "sg", array: arr, sg: sg}
			}
		}
		if c.kind == "" {
			out.DiagnosisNote = "who was hurting it is read for PowerMax storage groups and VMs"
			return
		}
	default:
		out.DiagnosisNote = "who was hurting it is read for VMs and devices; open a VM of this host"
		return
	}
	c.window = 3 * time.Hour
	if time.Since(at) > 5*time.Minute {
		c.end = at
	}
	d, err := s.contentionFor(t, c)
	if err != nil {
		out.DiagnosisNote = "who was hurting it: " + err.Error()
		return
	}
	if d != nil && d.Verdict != "nodata" {
		out.Diagnosis = d
	} else {
		out.DiagnosisNote = "no metrics for the 3 h before then"
	}
}
