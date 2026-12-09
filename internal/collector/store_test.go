package collector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

func TestBreakerErr(t *testing.T) {
	conn := errors.New("connection refused")
	auth := fmt.Errorf("login: %w", &httpx.StatusError{Code: http.StatusUnauthorized})
	tests := []struct {
		name        string
		err         error
		progress    float64
		wantNil     bool
		wantPartial bool
	}{
		{"ok", nil, 1, true, false},
		{"nothing came back", conn, 0, false, false},
		{"one array failed", errors.New("000120000001 FEPort: HTTP 500"), 0.5, false, true},
		{"objects missing", errors.New("12 of 2000 volumes missing from statistics"), 0.99, false, true},
		{"auth refused even with progress", auth, 0.5, false, false},
		{"already partial", sched.Partial(conn), 0, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := breakerErr(tc.err, tc.progress)
			if (got == nil) != tc.wantNil || sched.IsPartial(got) != tc.wantPartial {
				t.Fatalf("got %v (partial %v)", got, sched.IsPartial(got))
			}
		})
	}
}

type failSink struct{ err error }

func (f failSink) Write(ctx context.Context, _ []metrics.Sample) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.err
}

// A sink error never reaches the source breaker and never commits the
// window; the write does not use the (possibly expired) cycle context.
func TestStoreCommitOnlyAfterWrite(t *testing.T) {
	tests := []struct {
		name       string
		sinkErr    error
		cycleErr   error
		expiredCtx bool
		wantCommit bool
		wantErr    bool
	}{
		{"good write commits", nil, nil, false, true, false},
		{"good write after deadline still commits", nil, nil, true, true, false},
		{"sink down: no commit, no source error", errors.New("vmagent 503"), nil, false, false, false},
		{"source error is returned", nil, errors.New("login failed"), false, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Collector{sink: failSink{tc.sinkErr}, lv: metrics.NewLastValues(time.Hour)}
			ctx := context.Background()
			if tc.expiredCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, -time.Second)
				defer cancel()
			}
			committed := false
			pull := metrics.PullResult{Source: "test", Instance: strings.ReplaceAll(tc.name, " ", "_")}
			err := c.store(ctx, []metrics.Sample{metrics.NewSample("x", 1, time.Now())}, nil, pull, tc.cycleErr, func() { committed = true })
			if committed != tc.wantCommit || (err != nil) != tc.wantErr {
				t.Fatalf("committed %v err %v", committed, err)
			}
		})
	}
}

// A cycle cut off by a stopped job (source removed, leadership lost) must not
// put the pull metrics back after ForgetInstance; one that ran out of time records.
func TestStoreSkipsPullMetricsWhenStopped(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want bool
	}{
		{"stopped", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, false},
		{"deadline", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), -time.Second)
		}, true},
	} {
		ctx, cancel := tc.ctx()
		c := &Collector{sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
		inst := "store-" + tc.name
		_ = c.store(ctx, nil, nil, metrics.PullResult{Source: "test", Instance: inst, OK: true}, nil, nil)
		cancel()
		var b strings.Builder
		metrics.WritePrometheus(&b)
		if got := strings.Contains(b.String(), `instance="`+inst+`"`); got != tc.want {
			t.Errorf("%s: pull metrics recorded %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A source removed while its cycle was writing: apply drops its last
// values (DropInstance) at once, and the cycle's store must not put them
// back, or the gone source's values are re-emitted as current.
func TestStoreKeepsNothingWhenStopped(t *testing.T) {
	c := &Collector{sink: failSink{}, lv: metrics.NewLastValues(time.Hour)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the job was stopped
	committed := false
	perf := []metrics.Sample{metrics.NewSample("x_perf", 1, time.Now(), metrics.L("instance", "gone"))}
	state := []metrics.Sample{metrics.NewSample("x_state", 1, time.Now(), metrics.L("instance", "gone"))}
	_ = c.store(ctx, perf, state, metrics.PullResult{Source: "test", Instance: "gone"}, nil, func() { committed = true })
	if n := c.lv.Len(); n != 0 || committed {
		t.Fatalf("kept %d series for re-emit (committed %v) after the job was stopped; want none", n, committed)
	}
	// A cycle that only ran out of time keeps its values.
	ctx, cancel = context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	_ = c.store(ctx, perf, state, metrics.PullResult{Source: "test", Instance: "late"}, nil, nil)
	if c.lv.Len() != 2 {
		t.Fatalf("kept %d series after a late cycle, want 2", c.lv.Len())
	}
}

// A source cycle that panics is a failed pull with a source problem, and
// the process goes on.
func TestSourceCyclePanicReported(t *testing.T) {
	src := config.Source{Name: "pmax-panic", Type: config.TypeUnisphere}
	job := panicked(src, sched.Recover(func(context.Context, time.Time) error {
		var a []int
		_ = a[3] // index out of range
		return nil
	}))
	err := job(context.Background(), time.Now())
	if !sched.IsPanic(err) {
		t.Fatalf("err %v, want a panic error", err)
	}
	var b strings.Builder
	metrics.WritePrometheus(&b)
	for _, want := range []string{
		`sanset_source_problems_total{source="unisphere",instance="pmax-panic",kind="cycle_panic"} 1`,
		`sanset_pull_failures_total{source="unisphere",instance="pmax-panic"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}
