package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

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
