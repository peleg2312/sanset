package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
)

// TestSpeedFixesSameAnswers: the speed fixes (speed_test.go) change no
// answer. The port's load with the impact answer cached equals the one built
// cold; the game day replay's looks in parallel equal them one by one; the
// replay kept a minute equals the first; the performance profile kept per
// hour equals a fresh read.
func TestSpeedFixesSameAnswers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	s, h := demoSpeedServer(t, demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	get := inProcessGetter(h)
	tg := pickTargets(t, get)
	body := func(u string) []byte {
		t.Helper()
		code, b, _ := get(u)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", u, code, b)
		}
		return b
	}

	// Port load: cold impact (first ask) and cached (second). Its numbers
	// are read again each time: the demo's made-up curves follow the wall
	// clock (demo.PinClock), so its timeline (fixed 5-minute points) moves in
	// the last digits between two asks a second apart: numbers within 0.5 %,
	// everything else exactly.
	pl, _ := fillRoute("GET /api/fabric/port-load", tg)
	if a, b := body(pl), body(pl); !sameJSONNear(a, b) {
		t.Errorf("port load: cached impact changed the answer\n%s\n%s", a, b)
	}

	// Replay: the same look times one by one and four at a time.
	rp, _ := fillRoute("GET /api/gameday/replay", tg)
	old := timelineParallel
	timelineParallel = 1
	one := body(rp)
	if again := body(rp); !bytes.Equal(one, again) {
		t.Errorf("replay: the kept answer differs\n%s\n%s", one, again)
	}
	s.replayCache.reset()
	timelineParallel = 4
	four := body(rp)
	timelineParallel = old
	if !bytes.Equal(one, four) {
		t.Errorf("replay: parallel looks changed the answer\n%s\n%s", one, four)
	}

	// Profile: kept per hour (second CSV) equals a fresh read without the cache.
	// Its windows are whole past hours, so hold the demo curves' clock
	// (demo.HoldClock) for both reads: following the wall clock, a sample can
	// cross into the next 5 minutes' noise between them (a few % on one
	// hour's peak). The kept one is loaded here, under the held clock.
	defer demo.HoldClock()()
	exportProfiles.reset()
	first, second := body("/api/export/estate/profile.csv"), body("/api/export/estate/profile.csv")
	if !bytes.Equal(first, second) {
		t.Errorf("profile: the kept answer differs\n%s\n%s", first, second)
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	x := &exportRun{s: s, t: ref.Snap, at: time.Now()}
	// Numbers match within 0.5 % (sums in another order), names and hours exactly.
	fresh := x.loadProfile(context.Background(), x.at.Truncate(time.Hour))
	kept := x.profileCached(context.Background())
	if len(kept.rows) == 0 || len(kept.rows) != len(fresh.rows) || fmt.Sprint(kept.notes) != fmt.Sprint(fresh.notes) {
		t.Fatalf("profile: kept %d rows %v, fresh %d rows %v", len(kept.rows), kept.notes, len(fresh.rows), fresh.notes)
	}
	for i := range kept.rows {
		for j, k := range kept.rows[i] {
			f := fresh.rows[i][j]
			kf, ok1 := k.(float64)
			ff, ok2 := f.(float64)
			if ok1 && ok2 && math.Abs(kf-ff) <= 0.005*math.Max(math.Abs(kf), 1) || fmt.Sprint(k) == fmt.Sprint(f) {
				continue
			}
			t.Errorf("profile row %d: kept %v, fresh %v", i, kept.rows[i], fresh.rows[i])
			break
		}
	}
}

// sameJSONNear: a and b decode to the same JSON, numbers within 0.5 %.
func sameJSONNear(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	var near func(x, y any) bool
	near = func(x, y any) bool {
		switch x := x.(type) {
		case float64:
			y, ok := y.(float64)
			return ok && math.Abs(x-y) <= 0.005*math.Max(math.Abs(x), 1)
		case []any:
			y, ok := y.([]any)
			if !ok || len(x) != len(y) {
				return false
			}
			for i := range x {
				if !near(x[i], y[i]) {
					return false
				}
			}
			return true
		case map[string]any:
			y, ok := y.(map[string]any)
			if !ok || len(x) != len(y) {
				return false
			}
			for k, v := range x {
				if w, ok := y[k]; !ok || !near(v, w) {
					return false
				}
			}
			return true
		}
		return fmt.Sprint(x) == fmt.Sprint(y)
	}
	return near(x, y)
}
