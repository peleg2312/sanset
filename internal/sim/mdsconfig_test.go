package sim

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// The simulated switch answers show running-config as text with its zones;
// the config differs from one day to the next.
func TestMDSRunningConfig(t *testing.T) {
	e := New(Small, 1)
	srv := httptest.NewServer(e.MDS(0))
	defer srv.Close()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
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
	outs, err := c.ShowText(context.Background(), mds.RunningConfigCommand)
	if err != nil || outs[0].Err != nil {
		t.Fatal(err, outs)
	}
	text, _ := outs[0].Body.(string)
	if !strings.Contains(text, "zoneset activate name zs_") || !strings.Contains(text, "zone name z_") {
		t.Fatalf("config:\n%.500s", text)
	}
	name, fabric := e.SwitchName(0)
	vsan := map[string]int{"A": 10, "B": 20}[fabric]
	zs := e.zoneset(fabric, vsan)
	day1 := mds.CleanConfig(e.runningConfig(0, name, fabric, vsan, zs, 20000*86400))
	day2 := mds.CleanConfig(e.runningConfig(0, name, fabric, vsan, zs, 20001*86400))
	if d := mds.DiffConfigs(day1, day2, "1", "2"); d.Empty() {
		t.Error("config did not change from one day to the next")
	}
}
