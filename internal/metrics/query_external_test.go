package metrics

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// An external VictoriaMetrics over https with an internal CA and basic auth.
func TestNewVMClientExternal(t *testing.T) {
	var gotUser, gotPw, gotPath string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPw, _ = r.BasicAuth()
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"a":"b"},"values":[[1,"2"]]}]}}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	_ = os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	pw := filepath.Join(dir, "pw")
	_ = os.WriteFile(pw, []byte("s3cret\n"), 0o600)

	c, err := NewVMClient(srv.URL+"/", config.MetricsRead{Username: "sanset", PasswordFile: pw, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 1 || s[0].Points[0][1] != 2 {
		t.Fatalf("series %+v", s)
	}
	if gotUser != "sanset" || gotPw != "s3cret" || gotPath != "/api/v1/query_range" {
		t.Fatalf("user %q pw %q path %q", gotUser, gotPw, gotPath)
	}

	// Without the CA the internal certificate is refused.
	c2, _ := NewVMClient(srv.URL, config.MetricsRead{})
	if _, err := c2.QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Minute); err == nil {
		t.Fatal("want TLS error without ca_file")
	}
}

// A bearer token instead of basic auth, and the lab-only certificate skip.
func TestNewVMClientBearerInsecure(t *testing.T) {
	var gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	_ = os.WriteFile(tok, []byte("abc\n"), 0o600)
	c, err := NewVMClient(srv.URL, config.MetricsRead{BearerTokenFile: tok, InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Minute); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer abc" {
		t.Fatalf("auth %q", gotAuth)
	}
}
