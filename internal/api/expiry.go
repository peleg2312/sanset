package api

// Expiry tracker (docs/expiry.md): the TLS certificate of every source
// SANset reads (sanset_source_cert_expiry_timestamp, recorded by the
// collector from the handshakes it makes anyway), SANset's own HTTPS
// certificate (api.tls.cert_file) and a manual list of licences and
// support contracts (api.expiries, Settings). Warnings at 60, 30 and 7 days.

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// Expiry warning steps, in days.
const (
	expiryNote = 60
	expiryWarn = 30
	expiryCrit = 7
)

// ExpiryItem is one end date.
type ExpiryItem struct {
	Kind     string // certificate | licence | support | other
	Name     string // source name, "SANset (HTTPS)" or the manual entry's name
	Source   string `json:",omitempty"` // source type, for certificates
	Note     string `json:",omitempty"`
	Ends     time.Time
	DaysLeft int
	Level    string // crit (7 days or less, or ended) | warn (30) | note (60) | ok
	Manual   bool   `json:",omitempty"`
}

type expiryResp struct {
	Items              []ExpiryItem
	Crit, Warn, Note   int
	NoteDays, WarnDays int
	CritDays           int
	Error              string `json:",omitempty"`
}

func expiryLevel(days int) string {
	switch {
	case days <= expiryCrit:
		return "crit"
	case days <= expiryWarn:
		return "warn"
	case days <= expiryNote:
		return "note"
	}
	return "ok"
}

// SetExpiries replaces the manual end dates (Settings or config reload).
func (s *Server) SetExpiries(e []config.Expiry) {
	s.srcMu.Lock()
	s.expiries = e
	s.srcMu.Unlock()
	s.expCache.reset()
}

func (s *Server) manualExpiries() []config.Expiry {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.expiries
}

// certEnd reads the first certificate of a PEM file.
func certEnd(file string) (time.Time, string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return time.Time{}, "", err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return time.Time{}, "", fmt.Errorf("%s: no PEM certificate", file)
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return time.Time{}, "", err
	}
	return c.NotAfter, c.Subject.CommonName, nil
}

func (s *Server) loadExpiries(ctx context.Context, now time.Time) *expiryResp {
	out := &expiryResp{Items: []ExpiryItem{}, NoteDays: expiryNote, WarnDays: expiryWarn, CritDays: expiryCrit}
	add := func(it ExpiryItem) {
		it.DaysLeft = int(it.Ends.Sub(now).Hours() / 24)
		if it.Ends.Before(now) {
			it.DaysLeft = min(it.DaysLeft, -1)
		}
		it.Level = expiryLevel(it.DaysLeft)
		out.Items = append(out.Items, it)
	}
	if s.Metrics != nil {
		ser, err := s.Metrics.QueryRange(ctx, "min by (source, instance) (last_over_time(sanset_source_cert_expiry_timestamp[1d]))", now, now, time.Minute)
		if err != nil {
			out.Error = "source certificates: " + err.Error()
		}
		for _, x := range ser {
			if n := len(x.Points); n > 0 && x.Points[n-1][1] > 0 {
				add(ExpiryItem{Kind: "certificate", Name: x.Labels["instance"], Source: x.Labels["source"], Ends: time.Unix(int64(x.Points[n-1][1]), 0).UTC(),
					Note: "TLS certificate the source presents"})
			}
		}
	}
	if f := s.ownCertFile(); f != "" {
		if end, cn, err := certEnd(f); err == nil {
			add(ExpiryItem{Kind: "certificate", Name: "SANset (HTTPS)", Ends: end.UTC(), Note: cmp.Or(cn, f)})
		}
	}
	for _, e := range s.manualExpiries() {
		end, err := e.EndTime()
		if err != nil {
			continue
		}
		add(ExpiryItem{Kind: cmp.Or(e.Kind, "other"), Name: e.Name, Note: e.Note, Ends: end.UTC(), Manual: true})
	}
	slices.SortFunc(out.Items, func(a, b ExpiryItem) int { return cmp.Or(a.Ends.Compare(b.Ends), cmp.Compare(a.Name, b.Name)) })
	for _, it := range out.Items {
		switch it.Level {
		case "crit":
			out.Crit++
		case "warn":
			out.Warn++
		case "note":
			out.Note++
		}
	}
	return out
}

func (s *Server) ownCertFile() string {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.OwnCertFile
}

func (s *Server) expiriesCached() (*expiryResp, error) {
	return s.expCache.get("all", func() (*expiryResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.loadExpiries(ctx, time.Now()), nil
	})
}

// expiryList answers GET /api/expiries?all=1 (default: within 60 days).
func (s *Server) expiryList(w http.ResponseWriter, r *http.Request) {
	e, err := s.expiriesCached()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if r.URL.Query().Get("all") != "1" {
		cp := *e
		cp.Items = slices.DeleteFunc(slices.Clone(e.Items), func(it ExpiryItem) bool { return it.Level == "ok" })
		e = &cp
	}
	writeJSON(w, e)
}

// expiryText is one line for the brief and Home.
func expiryText(it ExpiryItem) string {
	what := it.Name
	switch it.Kind {
	case "certificate":
		what = "certificate of " + it.Name
	case "licence":
		what = "licence " + it.Name
	case "support":
		what = "support contract " + it.Name
	}
	if it.DaysLeft < 0 {
		return fmt.Sprintf("The %s ended on %s", what, it.Ends.Format("2 Jan 2006"))
	}
	return fmt.Sprintf("The %s ends in %d day%s (%s)", what, it.DaysLeft, plural(it.DaysLeft), it.Ends.Format("2 Jan 2006"))
}
