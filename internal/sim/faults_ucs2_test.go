package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// ucsVHBAsBy sums sanset_ucs_vhbas per domain of a cycle.
func ucsVHBAsBy(r ucs.Result) map[string]float64 {
	m := map[string]float64{}
	for _, s := range r.State {
		if s.Name != "sanset_ucs_vhbas" {
			continue
		}
		for _, l := range s.Labels {
			if l.Name == "instance" {
				m[l.Value] += s.Value
			}
		}
	}
	return m
}

func TestUCSSiteFaults2(t *testing.T) {
	clean, err := ucsCollector(t, New(Small, 1)).Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := ucsVHBAs(clean)

	t.Run(FaultUCSBadXML, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSBadXML)
		if a := ucsAnswer(e, `<configResolveClass cookie="c" classId="computeSystem"/>`); !strings.Contains(a, "\xe9tage") || !strings.Contains(a, "ISO-8859-1") {
			t.Fatalf("answer not changed: %q", a[:min(len(a), 300)])
		}
		col := ucsCollector(t, e)
		r, err := col.Cycle(context.Background(), time.Now())
		if n, _ := ucsVHBAs(r); err != nil || n != want {
			t.Errorf("collector: %v, %d vHBAs, want %d", err, n, want)
		}
		if is := strings.Join(ucsIssues(col), "\n"); !strings.Contains(is, "computeSystem: ") || !strings.Contains(is, "adaptorHostFcIf: ") {
			t.Errorf("issues %s", is)
		}
	})

	t.Run(FaultUCSDomainStates, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSDomainStates)
		col := ucsCollector(t, e)
		now := time.Now()
		first, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		before := ucsVHBAsBy(first)
		if before["ucs-02"] == 0 || before["UCS-01 sys-1900"] != 0 || len(before) != 3 {
			t.Fatalf("first read %v", before)
		}
		if a := ucsAnswer(e, `<configResolveClass cookie="c" classId="computeSystem"/>`); !strings.Contains(a, `lost-visibility`) {
			t.Fatalf("answer not changed: %s", a)
		}
		for h := 1; h <= 4; h++ {
			r, err := col.Cycle(context.Background(), now.Add(time.Duration(h)*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			got := ucsVHBAsBy(r)
			if got["ucs-02"] != before["ucs-02"] || len(got) != 3 {
				t.Fatalf("hour %d: %v, want ucs-02 kept at %v", h, got, before["ucs-02"])
			}
		}
	})

	t.Run(FaultUCSDupVHBAs, func(t *testing.T) {
		e := New(Small, 1).with(FaultUCSDupVHBAs)
		if a := ucsAnswer(e, `<configResolveClass cookie="c" classId="adaptorHostFcIf"/>`); !strings.Contains(a, "chassis-9/blade-8") {
			t.Fatalf("answer not changed")
		}
		col := ucsCollector(t, e)
		r, err := col.Cycle(context.Background(), time.Now())
		n, _ := ucsVHBAs(r)
		if err != nil || n != want {
			t.Errorf("collector: %v, %d vHBAs, want %d", err, n, want)
		}
		for _, inv := range r.Changed {
			for _, v := range inv.VHBAs {
				if strings.Contains(v.Server, "chassis-9") {
					t.Errorf("profile-less copy kept: %+v", v)
				}
			}
		}
		if is := strings.Join(ucsIssues(col), "\n"); !strings.Contains(is, "answered more than once") {
			t.Errorf("issues %s", is)
		}
	})
}
