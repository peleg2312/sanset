package httpx

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
)

// The source's certificate end is exported from the handshake of an
// ordinary call (docs/expiry.md).
func TestCertExpiryExported(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Transport: srv.Client().Transport, Source: "unisphere", Instance: "unis-cert-test"})
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := c.GetJSON(context.Background(), "/x", &v); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	metrics.WritePrometheus(&buf)
	want := fmt.Sprintf(`sanset_source_cert_expiry_timestamp{source="unisphere",instance="unis-cert-test"} %d`, srv.Certificate().NotAfter.Unix())
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("no %s in\n%s", want, buf.String())
	}
}
