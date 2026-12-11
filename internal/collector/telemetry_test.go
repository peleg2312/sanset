package collector

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/otlp"
)

func telCollector(t *testing.T) *Collector {
	t.Helper()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(dir, "topology.db")
	cfg.Collector.Telemetry = config.Telemetry{Listen: "127.0.0.1:0", TokenFile: tok, MaxBodyMB: 1}
	c, err := New(cfg, &memSink{})
	if err != nil {
		t.Fatal(err)
	}
	if c.tel == nil {
		t.Fatal("no hub with the receiver on")
	}
	return c
}

func push(id string) []otlp.Resource {
	return []otlp.Resource{{Attrs: map[string]string{"powermax.array.id": id}, Metrics: []otlp.Metric{{Name: "powermax.storage_group.response_time", Unit: "ms",
		Points: []otlp.DataPoint{{Attrs: map[string]string{"storage_group.id": "SG_1"}, Time: time.Now().Truncate(5 * time.Minute).UnixNano(), Value: 0.7}}},
		{Name: "powermax.storage_group.mystery", Points: []otlp.DataPoint{{Attrs: map[string]string{"storage_group.id": "SG_1"}, Time: time.Now().UnixNano(), Value: 1}}}}}}
}

func post(h http.Handler, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/metrics", bytes.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestOTLPReceiver(t *testing.T) {
	c := telCollector(t)
	h := c.otlpHandler()
	pb := otlp.EncodeProto(push("000197900123"))
	auth := map[string]string{"Authorization": "Bearer s3cret", "Content-Type": "application/x-protobuf"}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(otlp.EncodeJSON(push("000197900456")))
	zw.Close()
	big := bytes.Repeat([]byte{0}, 2<<20)

	for _, tc := range []struct {
		name string
		body []byte
		hdr  map[string]string
		code int
	}{
		{"no token", pb, map[string]string{"Content-Type": "application/x-protobuf"}, 401},
		{"wrong token", pb, map[string]string{"Authorization": "Bearer nope", "Content-Type": "application/x-protobuf"}, 401},
		{"grpc content type", pb, map[string]string{"Authorization": "Bearer s3cret", "Content-Type": "application/grpc"}, 415},
		{"protobuf", pb, auth, 200},
		{"gzip json", gz.Bytes(), map[string]string{"Authorization": "Bearer s3cret", "Content-Type": "application/json", "Content-Encoding": "gzip"}, 200},
		{"broken protobuf", []byte{0x0a, 0x09, 0x01}, auth, 400},
		{"too big", big, auth, 413},
	} {
		w := post(h, tc.body, tc.hdr)
		if w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body.String(), tc.code)
		}
		if tc.name == "gzip json" && strings.TrimSpace(w.Body.String()) != "{}" {
			t.Errorf("json answer %q", w.Body.String())
		}
	}
	for _, a := range []string{"197900123", "000197900456"} {
		st, ok := c.tel.Status(a)
		if !ok || st.Points != 1 || len(st.Unmapped) != 1 {
			t.Errorf("hub %s: %+v %v", a, st, ok)
		}
	}
	// The status route on the main port.
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/status/telemetry", nil))
	var got struct {
		On     bool
		Arrays []struct{ Array string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.On || len(got.Arrays) != 2 {
		t.Errorf("status %s", rec.Body.String())
	}
}

// A standby hands pushes to the leader; with no leader known it answers 503
// so the array retries. Only the leader's hub holds points.
func TestOTLPStandby(t *testing.T) {
	leader := telCollector(t)
	leader.leading = true
	ls := httptest.NewServer(leader.Handler()) // the leader's main port
	defer ls.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(ls.URL, "http://"))

	standby := telCollector(t)
	standby.cfg.Collector.PeerService = "0.0.1" // holder "127" + "." + this = 127.0.0.1
	standby.cfg.Collector.Listen = "127.0.0.1:" + port
	holder := ""
	standby.leading, standby.holder = false, func() string { return holder }
	h := standby.otlpHandler()
	auth := map[string]string{"Authorization": "Bearer s3cret", "Content-Type": "application/x-protobuf"}

	if w := post(h, otlp.EncodeProto(push("000197900123")), auth); w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Errorf("no leader: %d %s", w.Code, w.Body.String())
	}
	holder = "127"
	if w := post(h, otlp.EncodeProto(push("000197900123")), auth); w.Code != 200 {
		t.Fatalf("proxied: %d %s", w.Code, w.Body.String())
	}
	if _, ok := standby.tel.Status("000197900123"); ok {
		t.Error("the standby kept points")
	}
	if st, ok := leader.tel.Status("000197900123"); !ok || st.Points != 1 {
		t.Errorf("leader hub: %+v %v", st, ok)
	}
}

func TestOTLPReceiverOff(t *testing.T) {
	c, _ := New(&config.Config{}, &memSink{})
	if c.tel != nil {
		t.Fatal("hub without a receiver")
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/metrics", nil))
	if rec.Code != 404 {
		t.Errorf("receiver off: %d", rec.Code)
	}
}
