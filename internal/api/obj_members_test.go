package api

import (
	"testing"
)

func TestVMOfHref(t *testing.T) {
	for _, c := range []struct {
		in, vc, vm string
		ok         bool
	}{
		{"/vms/vcsa-01/app%20one", "vcsa-01", "app one", true},
		{"/vms/vcsa-01", "", "", false},
		{"/hosts/a/b", "", "", false},
		{"", "", "", false},
	} {
		vc, vm, ok := vmOfHref(c.in)
		if vc != c.vc || vm != c.vm || ok != c.ok {
			t.Errorf("vmOfHref(%q) = %q %q %v", c.in, vc, vm, ok)
		}
	}
}

func TestMemberLine(t *testing.T) {
	l := memberLine("lun1", map[float64]float64{3: 6, 1: 2, 2: 4}, 0.5)
	if len(l.Points) != 3 || l.Points[0][0] != 1 || l.Points[2][1] != 3 {
		t.Fatalf("points %v", l.Points)
	}
	if l.Now != 3 || l.Peak != 3 || l.Avg != 2 {
		t.Fatalf("now %v peak %v avg %v", l.Now, l.Peak, l.Avg)
	}
}

func TestObjTableMembers(t *testing.T) {
	p := &ObjPage{Tables: []ObjTable{
		{Key: "other", Rows: []ObjRow{{Cells: []ObjCell{{Text: "x"}}}}},
		{Key: "luns", Rows: []ObjRow{{Cells: []ObjCell{{Text: "a", Href: "/luns/naa.1"}}}, {Cells: []ObjCell{{Text: "b"}}}, {Cells: nil}}},
	}}
	names, href := objTableMembers(p, "luns")
	if len(names) != 2 || names[0] != "a" || href["a"] != "/luns/naa.1" || href["b"] != "" {
		t.Fatalf("names %v href %v", names, href)
	}
}

func TestLatMarkOnlyOwn(t *testing.T) {
	if latMark(false, 50, 5) != "" {
		t.Fatal("a slow volume must not mark its pool")
	}
	if latMark(true, 50, 5) != "crit" || latMark(true, 6, 5) != "warn" || latMark(true, 1, 5) != "" {
		t.Fatal("an SRP's own response time marks it")
	}
}
