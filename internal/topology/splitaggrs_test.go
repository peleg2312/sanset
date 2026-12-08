package topology

import (
	"fmt"
	"testing"
)

func TestSplitAggrs(t *testing.T) {
	for in, want := range map[string]string{
		"":                "[]",
		"aggr1":           "[aggr1]",
		"aggr1,aggr2":     "[aggr1 aggr2]",
		" aggr1 , aggr2,": "[aggr1 aggr2]",
		"a1,a1,a2":        "[a1 a2]",
	} {
		if got := fmt.Sprint(SplitAggrs(in)); got != want {
			t.Errorf("SplitAggrs(%q) = %s, want %s", in, got, want)
		}
	}
}
