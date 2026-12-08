package aieval

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// Env is the demo estate the suite runs on: a topology file and fake
// metrics, all in this process (nothing is read from a real source).
type Env struct {
	estate *demo.Estate
	snaps  *api.Snapshots
	dm     *demo.Metrics
	dir    string
}

// NewEnv builds the demo estate at sc in a temporary folder (about 5 s at the default size).
func NewEnv(ctx context.Context, sc Scale) (*Env, error) {
	dir, err := os.MkdirTemp("", "sanset-ai-eval-")
	if err != nil {
		return nil, err
	}
	e := demo.Build(demo.Scale{VCenters: max(sc.VCenters, 1), Hosts: sc.Hosts, VMs: sc.VMs})
	db := filepath.Join(dir, "topology.db")
	if _, err := topology.Build(ctx, db, e.Exports, e.Inputs); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("demo topology: %w", err)
	}
	snaps := &api.Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return &Env{estate: e, snaps: snaps, dm: &demo.Metrics{E: e}, dir: dir}, nil
}

// Close removes the estate's files.
func (e *Env) Close() { os.RemoveAll(e.dir) }

// Planted is the cause the demo plants on vm ("" if none).
func (e *Env) Planted(vm string) string {
	for _, s := range e.estate.Scenarios {
		if s.VM == vm {
			return s.Cause
		}
	}
	return ""
}

// Handler is SANset's API over the estate, answering with m (nil: SANset's own answers).
func (e *Env) Handler(m api.ModelClient) http.Handler {
	s := &api.Server{
		Snaps:           e.snaps,
		Metrics:         &api.VMClient{URL: "http://metrics.eval", Direct: e.dm},
		CollectorURL:    "http://collector.eval",
		CollectorClient: &http.Client{Transport: local{&demo.OnDemand{M: e.dm}}},
		Owners:          demo.OwnerRules,
	}
	if m != nil {
		s.AI = api.NewAssistant(m)
	}
	return s.Handler()
}

// local answers HTTP requests in process.
type local struct{ h http.Handler }

func (l local) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	l.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}
