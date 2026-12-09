package mds

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/probe"
)

// A switch that refuses only "show zoneset active" (nxapi-reject on site:
// "% Permission denied") gives counters, logins and optics: the probe says
// CHECK naming the refused command, not FAILED as for an unreadable switch.
func TestProbeZonesetRefused(t *testing.T) {
	fs := &fakeSwitch{t: t, breaks: "show zoneset active"}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	r := c.Probe(context.Background(), time.Now())
	if r.Err != "" {
		t.Fatalf("probe failed: %s", r.Err)
	}
	probe.Summarize(r)
	if r.Status != probe.StatusCheck || !strings.Contains(r.Why, "zoneset") {
		t.Errorf("verdict %s %q", r.Status, r.Why)
	}
}
