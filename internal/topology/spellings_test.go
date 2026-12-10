package topology

import (
	"context"
	"strings"
	"testing"
)

// A PowerMax port or director stored without its type ("1D:4") is found by
// "FA-1D:4", and the other way round.
func TestFEPortTypeIsNotPartOfTheMatch(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"FA-1D", "1D", true}, {"1D", "FA-1D", true}, {"fa-1d", "FA-1D", true}, {"FA-1D", "FA-2D", false}, {"1D", "2D", false},
		{"SE-1D", "FA-1D", true}, // the type is not guessed either way: the number and letter decide
	} {
		if got := sameDirector(c.a, c.b); got != c.want {
			t.Errorf("sameDirector(%q, %q) = %v", c.a, c.b, got)
		}
	}
	for in, want := range map[string]string{"FA-1D:4": "1D:4", "1D:4": "1D:4", "fa-2d:05": "2d:05", "": ""} {
		if got := noFEType(in); got != want {
			t.Errorf("noFEType(%q) = %q, want %q", in, got, want)
		}
	}
}

// The LUN page and the device API find a LUN by whatever spelling a link or
// a person carries: "NAA." in upper case, bare 32 digits, 0x, colons.
func TestLUNLookupSpellings(t *testing.T) {
	s := impactEstateMask(t, nil, nil)
	ctx := context.Background()
	rows, _, err := s.ListLUNs(ctx, LUNFilter{}, Page{Limit: 5})
	if err != nil || len(rows) == 0 {
		t.Fatalf("no LUNs: %v", err)
	}
	for _, r := range rows {
		prefix := r.NAA[:strings.IndexByte(r.NAA, '.')+1]
		h := strings.TrimPrefix(r.NAA, prefix)
		forms := []string{r.NAA, strings.ToUpper(r.NAA), prefix + strings.ToUpper(h), strings.ToUpper(prefix) + h, "0x" + h, strings.ToUpper(h), " " + r.NAA + " "}
		if prefix == "naa." {
			forms = append(forms, h)
		}
		for _, f := range forms {
			d, err := s.LUN(ctx, f)
			if err != nil || d.NAA != r.NAA {
				t.Errorf("LUN(%q): %v (want %s)", f, err, r.NAA)
			}
		}
	}
	if _, err := s.LUN(ctx, "naa.60000970ffffffffffffffffffffffff"); err == nil {
		t.Error("an unknown LUN was found")
	}
}
