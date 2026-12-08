package main

import (
	"crypto/sha256"
	"crypto/tls"
	"log/slog"
	"os"
	"sync"
	"time"
)

// certReloader serves the api's HTTPS certificate and picks up a renewed
// one (the tls Secret updated in place) without a restart: the files are
// looked at again at most every `every`. A bad new pair keeps the old one.
type certReloader struct {
	certFile, keyFile string
	every             time.Duration
	now               func() time.Time

	mu      sync.Mutex
	cert    *tls.Certificate
	sum     [32]byte
	checked time.Time
}

func newCertReloader(certFile, keyFile string) (*certReloader, error) {
	r := &certReloader{certFile: certFile, keyFile: keyFile, every: 30 * time.Second, now: time.Now}
	if err := r.load(); err != nil {
		return nil, err
	}
	r.checked = r.now()
	return r, nil
}

func (r *certReloader) load() error {
	cb, err := os.ReadFile(r.certFile)
	if err != nil {
		return err
	}
	kb, err := os.ReadFile(r.keyFile)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(append(append(cb, 0), kb...))
	if r.cert != nil && sum == r.sum {
		return nil
	}
	c, err := tls.X509KeyPair(cb, kb)
	if err != nil {
		return err
	}
	if r.cert != nil {
		slog.Info("api: HTTPS certificate changed; using the new one", "file", r.certFile)
	}
	r.cert, r.sum = &c, sum
	return nil
}

func (r *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := r.now(); now.Sub(r.checked) >= r.every {
		r.checked = now
		if err := r.load(); err != nil {
			// Mid-update (cert written, key not yet) or a bad file: keep serving the old one.
			slog.Warn("api: HTTPS certificate files cannot be used; keeping the current one", "err", err)
		}
	}
	return r.cert, nil
}
