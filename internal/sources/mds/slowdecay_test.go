package mds

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Slow mode (one command per call) is not kept until a restart: after a day
// of clean split calls one joined call is tried again; a timed-out trial
// keeps the switch split for another day, a good one ends slow mode.
func TestSlowModeDecays(t *testing.T) {
	fs := &fakeSwitch{t: t}
	var slowNow atomic.Bool
	var joined atomic.Int32
	slowNow.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		if bytes.Contains(b, []byte(" ;")) {
			joined.Add(1)
			if slowNow.Load() {
				time.Sleep(600 * time.Millisecond)
			}
		}
		fs.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	src.MDS.AnswerTimeout.Duration = 200 * time.Millisecond
	c, _ := New(src, nil)
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	now := t0
	c.now = func() time.Time { return now }
	cmds := []string{"show version", "show flogi database"}
	steps := []struct {
		name       string
		at         time.Duration
		fast       bool
		wantJoined int32
		wantSlow   bool
	}{
		{"joined call times out: split", 0, false, 1, true},
		{"23 h later: still split", 23 * time.Hour, false, 0, true},
		{"25 h: one trial, still slow", 25 * time.Hour, false, 1, true},
		{"26 h: day restarted, split", 26 * time.Hour, false, 0, true},
		{"50 h: switch fast again, trial ends slow mode", 50 * time.Hour, true, 1, false},
		{"51 h: joined", 51 * time.Hour, true, 1, false},
	}
	for _, s := range steps {
		now = t0.Add(s.at)
		slowNow.Store(!s.fast)
		joined.Store(0)
		outs, err := c.Show(context.Background(), cmds...)
		if err != nil || len(outs) != 2 || outs[0].Err != nil {
			t.Fatalf("%s: %v %+v", s.name, err, outs)
		}
		if joined.Load() != s.wantJoined || c.Slow() != s.wantSlow {
			t.Fatalf("%s: %d joined calls, slow %v; want %d, %v", s.name, joined.Load(), c.Slow(), s.wantJoined, s.wantSlow)
		}
	}
}
