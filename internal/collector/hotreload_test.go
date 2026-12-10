package collector

import (
	"context"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// secretDir lays out a folder like a mounted Kubernetes Secret: the files
// are symlinks through ..data, which an update swaps to a new folder.
type secretDir struct {
	t   *testing.T
	dir string
	n   int
}

func (s *secretDir) write(files map[string]string) {
	s.t.Helper()
	s.n++
	v := filepath.Join(s.dir, "..v"+string(rune('0'+s.n)))
	if err := os.Mkdir(v, 0o755); err != nil {
		s.t.Fatal(err)
	}
	for name, body := range files {
		os.WriteFile(filepath.Join(v, name), []byte(body), 0o600)
		os.Symlink(filepath.Join("..data", name), filepath.Join(s.dir, name)) // exists after the first time
	}
	tmp := filepath.Join(s.dir, "..data_tmp")
	os.Remove(tmp)
	if err := os.Symlink(filepath.Base(v), tmp); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, "..data")); err != nil {
		s.t.Fatal(err)
	}
}

// testCAPEM is a CA file; note makes two of them differ (httptest has one certificate).
func testCAPEM(t *testing.T, note string) string {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	return note + "\n" + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

// Hot reload of credentials and CAs: a rotated Secret (same config, new
// file content) rebuilds the source's client, a password file that shows up
// late starts a source that could not start, and a removed source's live
// reads stop with it.
func TestReloadFollowsSecretFiles(t *testing.T) {
	sec := &secretDir{t: t, dir: t.TempDir()}
	sec.write(map[string]string{"ca.pem": testCAPEM(t, "old CA"), "mds-pw": "one"})
	late := filepath.Join(t.TempDir(), "late-pw")
	mk := func(name, pw string) config.Source {
		s := config.Source{Name: name, Type: config.TypeMDS, URL: "https://127.0.0.1:1", Username: "u",
			PasswordFile: pw, CAFile: filepath.Join(sec.dir, "ca.pem")}
		s.Interval.Duration = time.Hour
		s.MDS.Fabric = "A"
		return s
	}
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.Reemit.Duration = time.Hour
	cfg.Sources = []config.Source{mk("mds-a01", filepath.Join(sec.dir, "mds-pw")), mk("mds-a02", late)}
	c, _ := New(cfg, &memSink{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { c.lead(ctx); close(done) }()
	client := func(name string) *mds.Client {
		c.od.mu.RLock()
		defer c.od.mu.RUnlock()
		return c.od.mds[name]
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 400 && !ok(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if !ok() {
			t.Fatal(what)
		}
	}
	waitFor("mds-a01 did not start", func() bool { return client("mds-a01") != nil })
	if client("mds-a02") != nil {
		t.Fatal("mds-a02 started without its password file")
	}
	first := client("mds-a01")

	// The CA Secret is rotated: config.yaml did not change.
	sec.write(map[string]string{"ca.pem": testCAPEM(t, "new CA"), "mds-pw": "one"})
	c.Reload(cfg)
	waitFor("rotated CA did not rebuild mds-a01's client", func() bool { return client("mds-a01") != first })

	// The password file of mds-a02 is mounted late.
	os.WriteFile(late, []byte("pw"), 0o600)
	c.Reload(cfg)
	waitFor("mds-a02 did not start once its password file was there", func() bool { return client("mds-a02") != nil })

	// mds-a02 removed: no live read reaches it any more.
	n := *cfg
	n.Sources = n.Sources[:1]
	c.Reload(&n)
	waitFor("removed mds-a02 still answers live reads", func() bool { return client("mds-a02") == nil })

	cancel()
	<-done
	if client("mds-a01") != nil {
		t.Error("a collector that stopped leading still answers live reads for mds-a01")
	}
}

// Thresholds saved on Settings reach the collector's anomaly and surge jobs
// (Grafana's series) without a restart, as they reach the api replicas.
func TestReloadTakesThresholds(t *testing.T) {
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.API.Thresholds = config.DefaultThresholds
	c, _ := New(cfg, &memSink{})
	n := *cfg
	n.API.Thresholds.AnomalyZ = cfg.API.Thresholds.AnomalyZ + 1
	n.API.Thresholds.SurgeTB = cfg.API.Thresholds.SurgeTB + 5
	c.Reload(&n)
	if got := c.thresholds(); got.AnomalyZ != n.API.Thresholds.AnomalyZ || got.SurgeTB != n.API.Thresholds.SurgeTB {
		t.Errorf("thresholds after reload %+v, want %+v", got, n.API.Thresholds)
	}
}

// A CA file that is replaced by something unusable (empty, not a certificate)
// must not stop a source that works: the running job stays, and the next good
// file rebuilds it.
func TestReloadKeepsRunningSourceOnBadCA(t *testing.T) {
	sec := &secretDir{t: t, dir: t.TempDir()}
	sec.write(map[string]string{"ca.pem": testCAPEM(t, "old CA"), "mds-pw": "one"})
	s := config.Source{Name: "mds-a01", Type: config.TypeMDS, URL: "https://127.0.0.1:1", Username: "u",
		PasswordFile: filepath.Join(sec.dir, "mds-pw"), CAFile: filepath.Join(sec.dir, "ca.pem")}
	s.Interval.Duration = time.Hour
	s.MDS.Fabric = "A"
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.Reemit.Duration = time.Hour
	cfg.Sources = []config.Source{s}
	c, _ := New(cfg, &memSink{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { c.lead(ctx); close(done) }()
	client := func() *mds.Client {
		c.od.mu.RLock()
		defer c.od.mu.RUnlock()
		return c.od.mds["mds-a01"]
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 400 && !ok(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if !ok() {
			t.Fatal(what)
		}
	}
	waitFor("mds-a01 did not start", func() bool { return client() != nil })
	first := client()

	sec.write(map[string]string{"ca.pem": "this is not a certificate", "mds-pw": "one"})
	c.Reload(cfg)
	time.Sleep(200 * time.Millisecond)
	if client() != first {
		t.Fatal("a bad CA file replaced the working client")
	}
	sec.write(map[string]string{"ca.pem": testCAPEM(t, "newer CA"), "mds-pw": "one"})
	c.Reload(cfg)
	waitFor("the good CA did not rebuild the client", func() bool { c := client(); return c != nil && c != first })
	cancel()
	<-done
}
