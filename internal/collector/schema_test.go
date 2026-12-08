package collector

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// A topology.db of another schema on the new leader's volume (left by the
// release before an upgrade, or after a rollback) is useless to its own API
// replicas: it builds at once instead of waiting for the warm-up, and an API
// replica that names its schema gets 409 rather than a file it cannot open.
func TestNewLeaderWithOtherSchemaFile(t *testing.T) {
	dir := t.TempDir()
	src, _ := os.ReadFile("../sources/kuparashit/testdata/vc-a.json")
	os.WriteFile(filepath.Join(dir, "vc-a.json"), src, 0o644)
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.RefillMax.Duration = time.Hour
	cfg.Collector.TopologyGap.Duration = 5 * time.Minute
	cfg.Collector.TopologyWarmup.Duration = 6 * time.Minute
	sink := &memSink{}
	c, err := New(cfg, sink)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	if err := c.topologyJob(dir, t.TempDir())(ctx, now); err != nil {
		t.Fatal(err)
	}
	// Make it the file of another release.
	other := topology.SchemaVersion + 1
	db, err := sql.Open("sqlite", cfg.Collector.TopologyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE meta SET value=? WHERE key='schema_version'", strconv.Itoa(other)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if v, err := topology.FileSchema(cfg.Collector.TopologyPath); err != nil || v != other {
		t.Fatalf("FileSchema: %d %v", v, err)
	}
	c.mu.Lock()
	c.termBuilt = false // a new term
	c.mu.Unlock()

	srv := httptest.NewServer(c.Handler())
	defer srv.Close()
	get := func(schema, etag string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/topology.db", nil)
		if schema != "" {
			req.Header.Set("X-Sanset-Schema", schema)
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	ours := strconv.Itoa(topology.SchemaVersion)
	for _, c := range []struct {
		name, schema, etag string
		want               int
	}{
		{"replica of this release without a snapshot", ours, "", http.StatusConflict},
		{"replica of the file's release without a snapshot", strconv.Itoa(other), "", http.StatusOK},
		{"replica with a snapshot keeps it", ours, `"x"`, http.StatusNotModified},
		{"older replica that names no schema", "", "", http.StatusOK},
	} {
		if got := get(c.schema, c.etag); got != c.want {
			t.Errorf("before the build, %s: %d, want %d", c.name, got, c.want)
		}
	}

	job := c.topologyJob(dir, t.TempDir()) // the new term's job
	n := len(sink.s)
	if err := job(ctx, now.Add(time.Minute)); err != nil || len(sink.s) == n {
		t.Fatalf("did not build at once over a file of another schema: %v", err)
	}
	if got := get(ours, `"x"`); got != http.StatusOK {
		t.Errorf("after the build, this release: %d, want 200", got)
	}
	if got := get(strconv.Itoa(other), `"x"`); got != http.StatusConflict {
		t.Errorf("after the build, a replica of the other schema: %d, want 409 (it keeps its snapshot)", got)
	}
}
