package collector

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// slowVM answers the first fails EMS reads of a window longer than max with a
// timeout, and records the window of every EMS read.
type slowVM struct {
	max     time.Duration
	windows []time.Duration
	luns    bool
}

func (s *slowVM) QueryRange(_ context.Context, q string, start, end time.Time, _ time.Duration) ([]metrics.Series, error) {
	if strings.Contains(q, "ems_events") {
		s.windows = append(s.windows, end.Sub(start))
		if end.Sub(start) > s.max {
			return nil, errors.New("metrics: VictoriaMetrics timed out")
		}
		return nil, nil
	}
	return nil, context.DeadlineExceeded
}

// The EMS first read asks 7 days; a database that cannot answer that in time
// must get a shorter ask next cycle, not the same one every 15 minutes.
func TestEmsJobShrinksWindowAfterTimeout(t *testing.T) {
	vm := &slowVM{max: 24 * time.Hour}
	job := emsJob(vm, t.TempDir())
	now := time.Now().Truncate(time.Minute)
	var errs int
	for i := range 12 {
		if err := job(context.Background(), now.Add(time.Duration(i)*15*time.Minute)); err != nil {
			errs++
		}
	}
	if errs > 4 { // the 7-day ask, then geometrically closer to what the database answers
		t.Fatalf("%d of 12 cycles timed out (windows %v)", errs, vm.windows)
	}
	if last := vm.windows[len(vm.windows)-1]; last > 24*time.Hour || vm.windows[0] != ontap.EMSKeep || vm.windows[1] > 48*time.Hour {
		t.Errorf("windows asked: %v", vm.windows)
	}
}

// A timed-out inventory read is not asked again by the 10-minute recheck
// (a shorter deadline, the same load), until the hourly read.
func TestOntapRecheckSkipsAfterTimeout(t *testing.T) {
	ontapSlowUntil.Store(0)
	defer ontapSlowUntil.Store(0)
	calls := 0
	vm := &slowVM{}
	inner := ontapJob(vm, t.TempDir())
	oj := func(ctx context.Context, now time.Time) error { calls++; return inner(ctx, now) }
	re := ontapRecheck(oj)
	now := time.Now()
	if err := oj(context.Background(), now); err == nil {
		t.Fatal("a timed-out read must fail")
	}
	_ = re(context.Background(), now.Add(10*time.Minute))
	_ = re(context.Background(), now.Add(20*time.Minute))
	if calls != 1 {
		t.Errorf("recheck asked a slow database again: %d reads, want 1", calls)
	}
	_ = re(context.Background(), now.Add(61*time.Minute))
	if calls != 2 {
		t.Errorf("recheck after the hour: %d reads, want 2", calls)
	}
}
