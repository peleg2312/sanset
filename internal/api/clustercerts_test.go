package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// certFor makes a self-signed certificate ending at end.
func certFor(t *testing.T, cn string, end time.Time) (tls.Certificate, []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: end.Add(-365 * 24 * time.Hour), NotAfter: end, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// tlsAt is a TLS listener presenting a certificate ending at end; it counts handshakes.
func tlsAt(t *testing.T, end time.Time, n *atomic.Int32) string {
	t.Helper()
	c, _ := certFor(t, "test", end)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{c}, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		if n != nil {
			n.Add(1)
		}
		return nil, nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestClusterCerts(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	day := 24 * time.Hour
	var apiCalls atomic.Int32
	apiAddr := tlsAt(t, now.Add(20*day+time.Hour), &apiCalls)
	kubelet := tlsAt(t, now.Add(200*day+time.Hour), nil)
	ingress := tlsAt(t, now.Add(5*day+time.Hour), nil)
	dir := t.TempDir()
	_, caLate := certFor(t, "k3s-server-ca-late", now.Add(3000*day))
	_, caSoon := certFor(t, "k3s-server-ca", now.Add(2000*day))
	ca := filepath.Join(dir, "ca.crt")
	os.WriteFile(ca, append(caLate, caSoon...), 0o600)
	_, own := certFor(t, "sanset.example.local", now.Add(45*day+time.Hour))
	ownFile := filepath.Join(dir, "tls.crt")
	os.WriteFile(ownFile, own, 0o600)

	apiHost, apiPort, _ := net.SplitHostPort(apiAddr)
	_, kport, _ := net.SplitHostPort(kubelet)
	env := map[string]string{"KUBERNETES_SERVICE_HOST": apiHost, "KUBERNETES_SERVICE_PORT": apiPort, "HOST_IP": "127.0.0.1"}

	type want struct {
		id    string
		days  int
		level string
	}
	cases := []struct {
		name   string
		cfg    config.ClusterCerts
		env    map[string]string
		want   []want
		errHas string
	}{
		{"in a pod", config.ClusterCerts{Watch: []config.CertWatch{{Name: "ingress", Address: ingress}, {Name: "typo", Address: "no-port"}}}, env,
			[]want{{"kube-apiserver", 20, "warn"}, {"cluster-ca", 2000, "ok"}, {"kubelet 127.0.0.1", 200, "ok"}, {"sanset-https", 45, "note"}, {"ingress", 5, "crit"}},
			"typo: address \"no-port\": want host:port"},
		{"outside Kubernetes", config.ClusterCerts{}, map[string]string{}, []want{{"sanset-https", 45, "note"}}, ""},
		{"off", config.ClusterCerts{Off: true}, env, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{OwnCertFile: ownFile}
			s.clusterCerts.env = func(k string) string { return c.env[k] }
			s.clusterCerts.saCA = ca
			if c.name == "outside Kubernetes" {
				s.clusterCerts.saCA = filepath.Join(dir, "none.crt")
			}
			s.clusterCerts.kubeletPort = kport
			s.SetClusterCerts(c.cfg)
			got := s.loadExpiries(context.Background(), now)
			byID := map[string]ownCert{}
			for _, oc := range s.ownCerts(context.Background(), now) {
				byID[oc.ID] = oc
			}
			own := 0
			for _, it := range got.Items {
				if it.Own {
					own++
				}
			}
			if own != len(c.want) {
				t.Fatalf("own items %d, want %d: %+v", own, len(c.want), got.Items)
			}
			for _, w := range c.want {
				oc, ok := byID[w.id]
				if !ok {
					t.Fatalf("%s missing: %+v", w.id, byID)
				}
				var it *ExpiryItem
				for i := range got.Items {
					if got.Items[i].Own && got.Items[i].Name == oc.Name {
						it = &got.Items[i]
					}
				}
				if it == nil || it.DaysLeft != w.days || it.Level != w.level || it.Kind != "certificate" {
					t.Errorf("%s: %+v, want %d days %s", w.id, it, w.days, w.level)
				}
			}
			if c.errHas != "" && !strings.Contains(got.Error, c.errHas) {
				t.Errorf("error %q, want %q", got.Error, c.errHas)
			}
			if c.errHas == "" && got.Error != "" {
				t.Errorf("error %q", got.Error)
			}
		})
	}

	// Read at most hourly; the metric has kind and name.
	s := &Server{}
	s.clusterCerts.env = func(k string) string { return env[k] }
	s.clusterCerts.saCA = ca
	s.clusterCerts.kubeletPort = kport
	apiCalls.Store(0)
	s.ownCerts(context.Background(), now)
	s.ownCerts(context.Background(), now.Add(30*time.Minute))
	if n := apiCalls.Load(); n != 1 {
		t.Errorf("API server read %d times within the hour", n)
	}
	s.ownCerts(context.Background(), now.Add(61*time.Minute))
	if n := apiCalls.Load(); n != 2 {
		t.Errorf("API server read %d times after an hour", n)
	}
	var b strings.Builder
	s.writeClusterCertMetrics(&b) // the copy read above, no wait
	if !strings.Contains(b.String(), `sanset_cert_expiry_timestamp_seconds{kind="k3s",name="kube-apiserver"} `) ||
		!strings.Contains(b.String(), `sanset_cert_expiry_timestamp_seconds{kind="k3s",name="kubelet 127.0.0.1"} `) {
		t.Errorf("metrics:\n%s", b.String())
	}
}

func TestClusterCertsDemo(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s := &Server{}
	s.SetClusterCerts(config.ClusterCerts{Demo: true})
	got := s.loadExpiries(context.Background(), now)
	var api *ExpiryItem
	for i := range got.Items {
		if got.Items[i].Own && got.Items[i].Name == "Kubernetes API server" {
			api = &got.Items[i]
		}
	}
	if api == nil || api.DaysLeft != 25 || api.Level != "warn" || api.Source != "k3s" {
		t.Fatalf("%+v", got.Items)
	}
	if txt := expiryText(*api); !strings.Contains(txt, "Kubernetes API server ends in 25 days") {
		t.Errorf("text %q", txt)
	}
}
