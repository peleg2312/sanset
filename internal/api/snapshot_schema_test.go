package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// The api names its schema when it asks for a snapshot; a 409 (the collector
// only has a snapshot of another schema, mid-upgrade or rollback) keeps the
// loaded one, and /healthz says which schema and snapshot it serves.
func TestFetchSendsSchemaAndKeepsSnapshotOn409(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil || len(ex) == 0 {
		t.Fatalf("fixtures: %v", err)
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(db)
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])

	conflict := false
	var gotSchema []string
	col := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSchema = append(gotSchema, r.Header.Get("X-Sanset-Schema"))
		if conflict {
			http.Error(w, "snapshot schema 999", http.StatusConflict)
			return
		}
		w.Header().Set("X-Sanset-SHA256", sha)
		w.Write(data)
	}))
	defer col.Close()

	s := &Snapshots{Dir: t.TempDir()}
	srv := &Server{Snaps: s}
	h := srv.Handler()
	health := func() (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
		return rec.Code, rec.Body.String()
	}
	if code, _ := health(); code != http.StatusServiceUnavailable {
		t.Fatalf("healthz without a snapshot: %d", code)
	}
	if err := s.fetch(context.Background(), col.URL, col.Client()); err != nil {
		t.Fatal(err)
	}
	if code, body := health(); code != 200 || !strings.Contains(body, "schema="+strconv.Itoa(topology.SchemaVersion)) || !strings.Contains(body, "snapshot="+sha[:12]) {
		t.Fatalf("healthz: %d %q", code, body)
	}
	conflict = true
	if err := s.fetch(context.Background(), col.URL, col.Client()); err == nil || !strings.Contains(err.Error(), "no snapshot of schema") {
		t.Fatalf("409: %v", err)
	}
	if got, _ := s.Info(); got != sha {
		t.Fatalf("409 replaced the snapshot: %s", got)
	}
	for _, v := range gotSchema {
		if v != strconv.Itoa(topology.SchemaVersion) {
			t.Fatalf("X-Sanset-Schema %q", v)
		}
	}
}

func TestFollowWait(t *testing.T) {
	for _, c := range []struct {
		interval time.Duration
		empty    bool
		want     time.Duration
	}{
		{30 * time.Second, false, 30 * time.Second},
		{30 * time.Second, true, 5 * time.Second},
		{2 * time.Second, true, 2 * time.Second},
	} {
		if got := followWait(c.interval, c.empty); got != c.want {
			t.Errorf("followWait(%s, %v) = %s, want %s", c.interval, c.empty, got, c.want)
		}
	}
}

// A snapshot of another schema is not downloaded; a file that cannot be
// opened is downloaded once, then skipped until the checksum changes.
func TestFetchSkipsSchemaMismatchAndRejected(t *testing.T) {
	junk := []byte("not a sqlite file")
	h := sha256.Sum256(junk)
	junkSum := hex.EncodeToString(h[:])
	tests := []struct {
		name      string
		schema    string
		wantErr   string
		wantBytes [2]bool // body sent on first and second fetch
	}{
		{"other schema: no download", strconv.Itoa(topology.SchemaVersion + 1), "snapshot has schema", [2]bool{false, false}},
		{"same schema, bad file: downloaded once", strconv.Itoa(topology.SchemaVersion), "", [2]bool{true, false}},
		{"no schema header (old collector): downloaded once", "", "", [2]bool{true, false}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			coll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Sanset-SHA256", junkSum)
				if tc.schema != "" {
					w.Header().Set("X-Sanset-Schema", tc.schema)
				}
				w.WriteHeader(http.StatusOK)
				w.Write(junk)
			}))
			defer coll.Close()
			s := &Snapshots{Dir: t.TempDir()}
			for i := range 2 {
				err := s.fetch(context.Background(), coll.URL, coll.Client())
				if err == nil {
					t.Fatalf("fetch %d: junk accepted", i)
				}
				if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("fetch %d: %v, want %q", i, err, tc.wantErr)
				}
				downloaded := !strings.Contains(err.Error(), "snapshot has schema") && !strings.Contains(err.Error(), "rejected before")
				if downloaded != tc.wantBytes[i] {
					t.Fatalf("fetch %d: downloaded %v, want %v (%v)", i, downloaded, tc.wantBytes[i], err)
				}
			}
		})
	}
}
