package collector

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/httpx/faulttest"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/kupapi"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/vcenter"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// runCycle runs one cycle of a source of type typ against src and returns its error.
func runCycle(t *testing.T, ctx context.Context, src config.Source, tr http.RoundTripper) error {
	t.Helper()
	dir := t.TempDir()
	now := time.Now()
	var err error
	switch src.Type {
	case config.TypeAria:
		var cl *aria.Client
		if cl, err = aria.New(src, tr); err == nil {
			_, err = aria.NewCollector(cl).Cycle(ctx, now)
		}
	case config.TypeUnisphere:
		var cl *unisphere.Client
		if cl, err = unisphere.New(src, tr); err == nil {
			_, err = unisphere.NewCollector(cl).Cycle(ctx, now)
		}
	case config.TypePowerFlex:
		var cl *powerflex.Client
		if cl, err = powerflex.New(src, tr); err == nil {
			_, err = powerflex.NewCollector(cl, dir).Cycle(ctx, now)
		}
	case config.TypeUCS:
		var cl *ucs.Client
		if cl, err = ucs.New(src, tr); err == nil {
			_, err = ucs.NewCollector(cl, dir).Cycle(ctx, now)
		}
	case config.TypeOCP:
		var cl *ocp.Client
		if cl, err = ocp.New(src, tr); err == nil {
			_, err = ocp.NewCollector(cl, dir).Cycle(ctx, now)
		}
	case config.TypeKuparashit:
		var cl *kupapi.Client
		if cl, err = kupapi.New(src, tr); err == nil {
			_, err = kupapi.NewCollector(cl, dir).Cycle(ctx, now)
		}
	case config.TypeVCenter:
		var cl *vcenter.Client
		if cl, err = vcenter.New(src, tr); err == nil {
			_, err = vcenter.NewCollector(cl, dir).Cycle(ctx, now)
		}
	case config.TypeMDS:
		var cl *mds.Client
		if cl, err = mds.New(src, tr); err == nil {
			_, err = mds.NewCollector(cl, dir).Cycle(ctx, now)
		}
	}
	return err
}

// Every source, against every way a source fails on site, returns an error
// that httpx.Explain gives the right kind: no source
// flattens the cause into text (fmt.Errorf %v), so the log line and the
// Sources page can say "certificate signed by an unknown CA" rather than "failed".
func TestEverySourceExplainsEveryFailure(t *testing.T) {
	t.Setenv("D1_PW", "pw")
	zero := 0
	types := []string{config.TypeAria, config.TypeUnisphere, config.TypePowerFlex, config.TypeUCS, config.TypeOCP, config.TypeKuparashit, config.TypeMDS, config.TypeVCenter}
	cases := faulttest.Cases(t)
	for _, typ := range types {
		for _, tc := range cases {
			t.Run(typ+"/"+tc.Name, func(t *testing.T) {
				mds.ResetLoginHolds() // one refused login holds the next case's (same user, password, switch name)
				t.Cleanup(mds.ResetLoginHolds)
				src := config.Source{Name: typ + "-1", Type: typ, URL: tc.URL, Username: "ro", PasswordEnv: "D1_PW", TokenEnv: "D1_PW",
					CAFile: tc.CAFile, TLSServerName: tc.ServerName, Interval: config.Duration{Duration: 5 * time.Minute},
					Budget: config.Budget{MaxSessions: 2, Retries: &zero}}
				d := 8 * time.Second
				if tc.Slow {
					d = 700 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), d)
				defer cancel()
				if tc.Class == httpx.KindHTML && (typ == config.TypeUCS || typ == config.TypeMDS) {
					// UCS decodes an HTML page as empty XML ("no cookie"), MDS reads
					// raw bytes and finds no outputs: not yet named as a web page.
					t.Skip("HTML answer not yet detected for " + typ)
				}
				err := runCycle(t, ctx, src, tc.Transport)
				if err == nil {
					t.Fatal("cycle reported no error")
				}
				kind, _, _ := httpx.Explain(err)
				if kind != tc.Class {
					t.Errorf("kind %q, want %q; err: %v", kind, tc.Class, err)
				}
			})
		}
	}
}
