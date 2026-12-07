package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestDefaultOwnerFromName(t *testing.T) {
	rules := compileOwners(defaultOwners)
	for _, c := range []struct{ group, want string }{
		{"SG_ORA_PROD", "ORA_PROD"},
		{"SG_ORA_PROD_RDM", "ORA_PROD"},
		{"SG_ORA_PROD_02_RDM", "ORA_PROD_02"},
		{"SG_CL-001", "CL-001"},
		{"sg-web-03", "web-03"},
		{"HANA_PRD_SG", "HANA_PRD"},
		{"SG_OCP_PROD02", "OCP_PROD02"},
		{"EXCH", "EXCH"},
	} {
		got, by := ownerOf(rules, &topology.Holding{Platform: "powermax", Groups: []string{c.group}})
		if got != c.want || by != "name" {
			t.Errorf("%s: got %q (%s), want %q", c.group, got, by, c.want)
		}
	}
}

func TestOwnerFallsBackToUse(t *testing.T) {
	rules := compileOwners([]config.OwnerRule{{Match: `^SG_(ORA)_`}, {Match: `^ocp-(dev)`, On: "cluster", Owner: "Dev team"}})
	for _, c := range []struct {
		h        topology.Holding
		want, by string
	}{
		{topology.Holding{Platform: "powermax", Groups: []string{"SG_ORA_RAC"}, Cluster: "CL1"}, "ORA", "name"},
		{topology.Holding{Platform: "powermax", Groups: []string{"SG_GEN"}, Cluster: "CL1"}, "CL1", "use"},
		{topology.Holding{Platform: "powerflex", Groups: []string{"SG_ORA_x"}, OCP: "ocp-prod", Namespace: "pay"}, "ocp-prod / pay", "use"},
		{topology.Holding{Platform: "powerflex", OCP: "ocp-dev-01", Namespace: "x"}, "Dev team", "name"},
		{topology.Holding{Platform: "powerflex", OtherHost: true}, "Other hosts", "use"},
		{topology.Holding{Platform: "powermax", Groups: []string{"SG_X"}}, notInUse, "none"},
	} {
		got, by := ownerOf(rules, &c.h)
		if got != c.want || by != c.by {
			t.Errorf("%+v: got %q (%s), want %q (%s)", c.h, got, by, c.want, c.by)
		}
	}
}

func TestBuildBreakdown(t *testing.T) {
	const g = 1 << 30
	hs := []topology.Holding{
		// a cascaded pair: the parent holds both children's devices
		{Platform: "powermax", Array: "A", Groups: []string{"SG_APP", "SG_APP_DB"}, Bytes: 100 * g, Cluster: "CL1"},
		{Platform: "powermax", Array: "A", Groups: []string{"SG_APP", "SG_APP_LOG"}, Bytes: 100 * g, Cluster: "CL1"},
		{Platform: "powermax", Array: "A", Groups: []string{"SG_OLD"}, Bytes: 50 * g},
		{Platform: "powerflex", Array: "pf1", Groups: []string{"pool1"}, Bytes: 20 * g, OCP: "ocp1", Namespace: "ns"},
	}
	f := func(v float64) *float64 { return &v }
	alloc := map[string][2]*float64{
		"A/SG_APP":     {f(120 * g), f(100 * g)},
		"A/SG_APP_DB":  {f(80 * g), f(60 * g)},
		"A/SG_APP_LOG": {f(40 * g), nil},
	}
	b := buildBreakdown(hs, compileOwners([]config.OwnerRule{{Match: `^SG_(APP)`}}), alloc)
	if len(b.groups) != 5 || len(b.owners) != 3 {
		t.Fatalf("groups %d owners %d", len(b.groups), len(b.owners))
	}
	if b.groups[0].Group != "SG_APP" || b.groups[0].Bytes != 200*g || b.groups[0].Devices != 2 || *b.groups[0].Growth != 20*g {
		t.Errorf("biggest group: %+v", b.groups[0])
	}
	app := b.owners[0]
	// Devices counted once; used from the child groups (80 + 40), growth only where known (20).
	if app.Owner != "APP" || app.Bytes != 200*g || app.Devices != 2 || app.Groups != 3 || *app.Used != 120*g || *app.Growth != 20*g || app.UsedOf != 200*g {
		t.Errorf("APP owner: %+v used %v growth %v", app, *app.Used, *app.Growth)
	}
	s := b.summary
	if s.Bytes != 270*g || s.NotInUse.Bytes != 50*g || len(s.Top) != 2 || s.Top[1].Owner != "ocp1 / ns" || s.Top[1].Used != nil {
		t.Errorf("summary: %+v", s)
	}
	if len(s.Growers) != 2 || s.Growers[0].Group != "SG_APP" {
		t.Errorf("growers: %+v", s.Growers)
	}
	rows := slicesClone(b.groups)
	sortGroups(rows, "-pct")
	if rows[0].Group != "SG_APP_DB" { // 80 of 100
		t.Errorf("pct sort: %s first", rows[0].Group)
	}
}

func slicesClone[T any](s []T) []T { return append([]T(nil), s...) }
