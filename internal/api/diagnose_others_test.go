package api

import "testing"

// TestOthersOK: the line that clears the rest of a PowerMax path names a part
// over its limit instead of clearing it. The bad day had "Front end, pool and
// fabric are within limits" with the pool's cache write pending at 87%.
func TestOthersOK(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	port := DiagHop{Key: "host-port", Items: []DiagItem{{Name: "mds-a05 fc9/27", Checks: []Check{{Label: "Utilisation", Unit: "%", Now: v(5), State: "ok"}}}}}
	fe := DiagHop{Key: "fe", Items: []DiagItem{{Name: "FA-2D", Checks: []Check{{Label: "Busy", Unit: "%", Now: v(36), State: "ok"}}}}}
	feBusy := DiagHop{Key: "fe", Items: []DiagItem{{Name: "FA-2D", Checks: []Check{{Label: "Busy", Unit: "%", Now: v(96), State: "bad"}}}}}
	pool := DiagHop{Key: "pool", Items: []DiagItem{{Name: "SRP", Checks: []Check{{Label: "Pool response time", Unit: "ms", Now: v(0.4), State: "ok"}, {Label: "Cache write pending", Unit: "%", Now: v(87), State: "ok"}}}}}
	poolWP := DiagHop{Key: "pool", Items: []DiagItem{{Name: "SRP", Checks: []Check{{Label: "Pool response time", Unit: "ms", Now: v(0.4), State: "ok"}, {Label: "Cache write pending", Unit: "%", Now: v(87), State: "bad"}}}}}
	for _, c := range []struct {
		hops []DiagHop
		want string
	}{
		{[]DiagHop{port, fe, pool}, "Front end, pool and fabric are within limits."},
		{[]DiagHop{fe, pool}, "Front end and pool are within limits; the switch ports are not read."},
		{[]DiagHop{port, fe, poolWP}, "Front end and fabric are within limits; also over its limit: SRP cache write pending " + pctText(v(87)) + "."},
		{[]DiagHop{fe, poolWP}, "Front end is within limits; the switch ports are not read; also over its limit: SRP cache write pending " + pctText(v(87)) + "."},
		{[]DiagHop{port, feBusy, poolWP}, "Fabric is within limits; also over its limit: FA-2D busy " + pctText(v(96)) + ", SRP cache write pending " + pctText(v(87)) + "."},
	} {
		if got := othersOK(&Diagnosis{Hops: c.hops}); got != c.want {
			t.Errorf("got  %q\nwant %q", got, c.want)
		}
	}
}
