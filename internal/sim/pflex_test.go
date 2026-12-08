package sim

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
)

// The sim answers the per-type statistics query, and with PFNoBulk only that,
// so the collector's fallback can be seen end to end.
func TestSimPowerFlexPerType(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	for _, tc := range []struct {
		name   string
		noBulk bool
		want   string
	}{{"bulk", false, "bulk"}, {"no bulk", true, "per-type"}} {
		t.Run(tc.name, func(t *testing.T) {
			e := New(Small, 1)
			e.PFNoBulk = tc.noBulk
			srv := httptest.NewServer(e.PowerFlex(1))
			defer srv.Close()
			src := config.Source{Name: "pf", Type: config.TypePowerFlex, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
			src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
			src.Interval.Duration = 5 * time.Minute
			c, err := powerflex.New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := c.Probe(context.Background(), time.Now())
			if r.Err != "" || r.Notes["statistics query"] != tc.want || r.Notes["samples"] == "0" {
				t.Fatalf("err %q notes %v", r.Err, r.Notes)
			}
		})
	}
}
