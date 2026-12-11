package demo

import "testing"

// The fake store splits the object pages' rate-weighted latency into its two sides.
func TestWeightedParts(t *testing.T) {
	for _, c := range []struct{ q, lat, rate string }{
		{`sum(max by (v) (lat{a="1"}) * max by (v) (ops{a="1"})) / sum(max by (v) (ops{a="1"}))`, `max by (v) (lat{a="1"})`, `max by (v) (ops{a="1"})`},
		{`(sum(x{a="1"} * y{a="1"}) / sum(y{a="1"})) / 1000`, `x{a="1"}`, `y{a="1"}`},
	} {
		lat, rate, ok := weightedParts(c.q)
		if !ok || lat != c.lat || rate != c.rate {
			t.Errorf("%s: %q %q %v", c.q, lat, rate, ok)
		}
	}
	for _, q := range []string{`sum(x{a="1"})`, `sum(x * y) / sum(z)`, `max(x) / 1000`} {
		if _, _, ok := weightedParts(q); ok {
			t.Errorf("%s: read as weighted", q)
		}
	}
}
