package probe

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// The probe connects as the collector does: a source reached by IP with
// tls_server_name (the certificate names the host) worked in the collector
// but failed in `sanset probe`, whose own transport left the name out.
func TestClockTransportKeepsSourceTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", "Wed, 09 Dec 2026 10:00:00 GMT")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ca := t.TempDir() + "/ca.pem"
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	for _, tc := range []struct {
		name string
		ok   bool
	}{{"example.com", true}, {"wrong.example.local", false}} {
		src := config.Source{Type: "aria", Name: "a1", URL: srv.URL, CAFile: ca, TLSServerName: tc.name}
		k := NewClock()
		rt, err := k.Transport(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := rt.(httpx.TransportWrapper); !ok {
			t.Fatal("the probe transport must wrap the one httpx builds")
		}
		c, err := httpx.New(httpx.Options{BaseURL: src.URL, CAFile: src.CAFile, TLSServerName: src.TLSServerName, Transport: rt})
		if err != nil {
			t.Fatal(err)
		}
		err = c.GetJSON(context.Background(), "/x", nil)
		if (err == nil) != tc.ok {
			t.Fatalf("tls_server_name %s: %v", tc.name, err)
		}
		if tc.ok && len(k.skew) != 1 {
			t.Fatalf("the clock saw no Date header: %v", k.skew)
		}
	}
}
