package api

import (
	"context"
	"github.com/peleg2312/sanset/internal/logx"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// The QoS tier plan's daily analysis (30 days of daily numbers for every VM,
// planBaseNow) runs once a day on its own. POST /api/qos/plan/run runs it
// again now: the same 17 VictoriaMetrics reads, all at once (no source is
// called), then the limits in place, then the answers people use are
// rebuilt, so the page shows the new plan as soon as it says done.

// planRunSteps: 16 range reads + the 30-day latency read (2) + limits + answers.
const planRunSteps = 20

// QoSRunStatus is GET /api/qos/plan/run.
type QoSRunStatus struct {
	Running bool
	Step    int    // steps done of Steps while running
	Steps   int    //
	Started string `json:",omitempty"` // RFC 3339, the run going now or the last one
	BuiltAt string `json:",omitempty"` // when the plan in use was made
	TookMs  int64  // how long that took
	DataTo  string `json:",omitempty"` // the last whole day it covers (UTC midnight it ends at)
	VMs     int    // VMs with numbers
	Error   string `json:",omitempty"`
}

type planRun struct {
	mu      sync.Mutex
	running bool
	started time.Time
	built   time.Time
	took    time.Duration
	dataTo  time.Time
	vms     int
	err     string
	step    atomic.Int32
}

// loaded records a finished base load, on demand or the daily one.
func (p *planRun) loaded(b *planBase, took time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.built, p.took = time.Now(), took
	if b != nil {
		p.dataTo, p.vms = b.end, len(b.vms)
		p.err = ""
		if len(b.vms) == 0 && len(b.errs) > 0 {
			p.err = b.errs[0]
		}
	}
}

func (p *planRun) status() QoSRunStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := QoSRunStatus{Running: p.running, Steps: planRunSteps, TookMs: p.took.Milliseconds(), VMs: p.vms, Error: p.err}
	if p.running {
		st.Step = min(int(p.step.Load()), planRunSteps-1)
	}
	if !p.started.IsZero() {
		st.Started = p.started.UTC().Format(time.RFC3339)
	}
	if !p.built.IsZero() {
		st.BuiltAt = p.built.UTC().Format(time.RFC3339)
	}
	if !p.dataTo.IsZero() {
		st.DataTo = p.dataTo.UTC().Format(time.RFC3339)
	}
	return st
}

type planStepKey struct{}

// planStep counts one finished read of a run on demand.
func planStep(ctx context.Context) {
	if c, ok := ctx.Value(planStepKey{}).(*atomic.Int32); ok {
		c.Add(1)
	}
}

func (s *Server) qosRunStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.qosRun.status())
}

// qosRunStart starts a run unless one is going (then it answers that one).
func (s *Server) qosRunStart(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	p := &s.qosRun
	p.mu.Lock()
	if !p.running {
		p.running, p.started, p.err = true, time.Now(), ""
		p.step.Store(0)
		go func() {
			defer logx.Recover("qos:run")
			s.runPlan()
		}()
	}
	p.mu.Unlock()
	writeJSON(w, s.qosRun.status())
}

// runPlan loads the 30 days and the limits again, swaps them in, and
// rebuilds the answers in use (the defaults and the settings people used lately).
func (s *Server) runPlan() {
	p := &s.qosRun
	defer func() {
		p.mu.Lock()
		p.running = false
		p.mu.Unlock()
	}()
	ref, err := s.Snaps.Acquire()
	if err != nil {
		p.mu.Lock()
		p.err = err.Error()
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), planStepKey{}, &p.step), 3*time.Minute)
	defer cancel()
	t0 := time.Now()
	var base *planBase
	var all *qosAll
	parallel(
		func() { base = s.loadPlanBase(ctx, ref.Snap) },
		func() { all = s.loadQoS(ctx, ref.Snap); planStep(ctx) },
	)
	ref.Release()
	if len(base.vms) == 0 && len(base.errs) > 0 { // keep the plan in use; say why
		p.mu.Lock()
		p.err = base.errs[0]
		p.mu.Unlock()
		return
	}
	s.planC.put("all", base)
	s.qosC.put("all", all)
	s.planAns.reset() // answers built on the old days
	s.qosRun.loaded(base, time.Since(t0))
	if s.inner != nil {
		wctx, wcancel := context.WithTimeout(context.WithValue(context.Background(), warmKey{}, true), 2*time.Minute)
		defer wcancel()
		urls := append([]string{"/api/qos/plan/points?days=30&headroom=1.5&tiers=4"}, s.qosRecent.list()...)
		var wg sync.WaitGroup
		for _, u := range urls { // a handful; each spreads over the cores too
			wg.Add(1)
			go func() {
				defer logx.Recover("qos:run-warm")
				defer wg.Done()
				s.warmPath(wctx, s.inner, u)
			}()
		}
		wg.Wait()
	}
	p.step.Store(planRunSteps)
	p.mu.Lock()
	p.took = time.Since(t0) // the whole run, answers included
	p.mu.Unlock()
}
