package sim

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// The simulated switches answer the health call: switch 0 has a core file,
// switch 1 a zone lock, switch 2 is clean.
func TestMDSHealth(t *testing.T) {
	e := New(Small, 1)
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	want := map[int]map[string]string{0: {"cores": "fail", "locks": "pass"}, 1: {"cores": "pass", "locks": "fail"}, 2: {"cores": "pass", "locks": "pass"}}
	for i, w := range want {
		srv := httptest.NewServer(e.MDS(i))
		cfg, err := config.Parse([]byte("sources:\n  - {name: sw, type: mds, url: https://sw.example, username: ro, password_file: " + pw + "}\n"))
		if err != nil {
			t.Fatal(err)
		}
		src := cfg.Sources[0]
		src.URL = srv.URL
		resetMDSLogins(t) // one test's refused login must not hold the next one's
		c, err := mds.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		outs, err := c.Show(context.Background(), mds.HealthCommands...)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		h := mds.ParseHealth(outs, time.Now())
		for _, ch := range mds.Judge(h.Values, h.Details) {
			if ch.State == "unknown" {
				t.Errorf("switch %d: %s unknown", i, ch.Name)
			}
			if x := w[ch.Name]; x != "" && ch.State != x {
				t.Errorf("switch %d: %s = %s (%s), want %s", i, ch.Name, ch.State, ch.Reason, x)
			}
		}
		if h.Values["fcns_mismatch"] != 0 {
			t.Errorf("switch %d: fcns %v", i, h.Details)
		}
	}
}
