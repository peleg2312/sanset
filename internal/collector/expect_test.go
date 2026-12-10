package collector

import (
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestExpectSourcesIncludesPaused(t *testing.T) {
	var in topology.Inputs
	expectSources(&in, []config.Source{
		{Name: "u1", Type: config.TypeUnisphere},
		{Name: "u2", Type: config.TypeUnisphere, Disabled: true},
		{Name: "p1", Type: config.TypePowerFlex, Disabled: true},
		{Name: "m1", Type: config.TypeMDS, Disabled: true},
		{Name: "o1", Type: config.TypeOCP, Disabled: true},
		{Name: "a1", Type: config.TypeAria},
	})
	if !slices.Equal(in.PowerMaxExpected, []string{"u1", "u2"}) || !slices.Equal(in.PowerFlexExpected, []string{"p1"}) ||
		!slices.Equal(in.MDSExpected, []string{"m1"}) || !slices.Equal(in.OCPExpected, []string{"o1"}) {
		t.Errorf("%+v", in)
	}
}
