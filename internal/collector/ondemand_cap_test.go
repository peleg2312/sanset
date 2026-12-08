package collector

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

// Live reads of one source are capped (burst, then OndemandPerMinute);
// cached answers and other sources are not affected.
func TestOndemandCapPerSource(t *testing.T) {
	var o ondemand
	calls := 0
	load := func() (any, error) { calls++; return calls, nil }
	for i := 0; i < ondemandBurst; i++ {
		if _, err := o.get(fmt.Sprint("dev", i), o.guard("u1", load)); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	// Use up the queue without sleeping through it.
	for {
		if _, ok := o.take("u1", time.Now()); !ok {
			break
		}
	}
	calls = ondemandBurst
	_, err := o.get("dev-more", o.guard("u1", load))
	var eb *errBusy
	if !errors.As(err, &eb) || eb.wait <= 0 || eb.wait > time.Minute {
		t.Fatalf("read past the burst: %v, want errBusy with a wait", err)
	}
	if calls != ondemandBurst {
		t.Fatalf("source called %d times, want %d", calls, ondemandBurst)
	}
	// A cached key still answers.
	if _, err := o.get("dev0", o.guard("u1", load)); err != nil {
		t.Fatalf("cached read refused: %v", err)
	}
	// Another source has its own allowance.
	if _, err := o.get("x", o.guard("u2", load)); err != nil {
		t.Fatal(err)
	}
	// The UI gets 429 with Retry-After.
	w := httptest.NewRecorder()
	odAnswer(w, nil, err)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("answer %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestOndemandBucketQueuesThenRefuses(t *testing.T) {
	var o ondemand
	t0 := time.Unix(1000, 0)
	for i := 0; i < ondemandBurst; i++ {
		if w, ok := o.take("s", t0); !ok || w != 0 {
			t.Fatalf("burst read %d: wait %v ok %v", i, w, ok)
		}
	}
	step := time.Minute / OndemandPerMinute
	// Past the burst, reads queue one step apart up to ondemandMaxWait.
	queued := 0
	for {
		w, ok := o.take("s", t0)
		if !ok {
			if w <= 0 {
				t.Fatalf("refused with wait %v", w)
			}
			break
		}
		queued++
		if want := time.Duration(queued) * step; w < want-time.Millisecond || w > want+time.Millisecond {
			t.Fatalf("queued read %d waits %v, want %v", queued, w, want)
		}
	}
	if want := int(ondemandMaxWait / step); queued != want {
		t.Fatalf("%d reads queued, want %d", queued, want)
	}
	// Much later the burst is back.
	if w, ok := o.take("s", t0.Add(time.Hour)); !ok || w != 0 {
		t.Fatal("no free read an hour later")
	}
}
