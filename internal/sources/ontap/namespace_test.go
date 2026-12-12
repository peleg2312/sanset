package ontap

import (
	"slices"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
)

func TestNamespaceForms(t *testing.T) {
	const u = "00112233-4455-6677-8899-aabbccddeeff"
	for _, tc := range []struct {
		name  string
		ns    Namespace
		want  string // an eui.<hex> that must be offered
		form  string
		first string
	}{
		{"uuid plain", Namespace{UUID: u}, "00112233445566778899aabbccddeeff", "uuid", "00112233445566778899aabbccddeeff"},
		{"uuid byte-swapped", Namespace{UUID: u}, "33221100554477668899aabbccddeeff", "uuid byte-swapped", ""},
		{"uuid reversed", Namespace{UUID: u}, "ffeeddccbbaa99887766554433221100", "uuid reversed", ""},
		{"uuid EUI-64 half", Namespace{UUID: u}, "8899aabbccddeeff", "uuid EUI-64", ""},
		{"nguid label with dashes, wins", Namespace{UUID: u, Extra: []string{"EUI.AABBCCDD-0011-2233-4455-66778899AABB"}}, "aabbccdd00112233445566778899aabb", "label", "aabbccdd00112233445566778899aabb"},
		{"ascii serial of 8 characters", Namespace{Extra: []string{"ZZ123456"}}, "5a5a313233343536", "serial", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := tc.ns.Forms()
			ok := false
			for _, f := range fs {
				if f.Hex == tc.want && f.Form == tc.form {
					ok = true
				}
			}
			if !ok {
				t.Errorf("forms %v lack %s (%s)", fs, tc.want, tc.form)
			}
			if tc.first != "" && fs[0].Hex != tc.first {
				t.Errorf("first form %v, want %s", fs[0], tc.first)
			}
		})
	}
	if got := (Namespace{UUID: "not-a-uuid"}).Forms(); len(got) != 0 {
		t.Errorf("bad uuid gave %v", got)
	}
}

func TestNamespacesFrom(t *testing.T) {
	got := namespacesFrom([]metrics.Series{
		ser(1, "cluster", "c1", "svm", "s1", "path", "/vol/v1/ns1", "uuid", "AAAAAAAA-0000-0000-0000-000000000001", "node", "n1", "nsid", "1", "subsystem", "ss1"),
		ser(1, "cluster", "c1", "svm", "s1", "path", "/vol/v1/ns1", "uuid", "AAAAAAAA-0000-0000-0000-000000000001"), // twice
		ser(1, "cluster", "c1", "vserver", "s1", "path", "/vol/v2/q/ns2", "nguid", "0123456789abcdef0123456789abcdef"),
		ser(1, "cluster", "", "path", "/vol/v/x"), // no cluster
	}, []metrics.Series{ser(1<<30, "cluster", "c1", "svm", "s1", "uuid", "aaaaaaaa-0000-0000-0000-000000000001", "path", "/vol/v1/ns1")})
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	a, b := got[0], got[1]
	if a.Volume != "v1" || a.Name != "ns1" || a.Node != "n1" || a.NSID != "1" || a.Subsystem != "ss1" || a.UUID != "aaaaaaaa-0000-0000-0000-000000000001" || a.SizeBytes != 1<<30 {
		t.Errorf("a = %+v", a)
	}
	if b.SVM != "s1" || b.Volume != "v2" || b.Name != "ns2" || b.Qtree != "q" || !slices.Equal(b.Extra, []string{"0123456789abcdef0123456789abcdef"}) {
		t.Errorf("b = %+v", b)
	}
}

// Namespaces without a uuid label take their size by path, never from another
// uuid-less namespace's size series.
func TestNamespaceSizeWithoutUUID(t *testing.T) {
	ns := namespacesFrom(
		[]metrics.Series{
			ser(1, "cluster", "c", "svm", "s", "volume", "v", "path", "/vol/v/ns1"),
			ser(1, "cluster", "c", "svm", "s", "volume", "v", "path", "/vol/v/ns2"),
		},
		[]metrics.Series{ser(500, "cluster", "c", "svm", "s", "path", "/vol/v/ns1")})
	got := map[string]int64{}
	for _, n := range ns {
		got[n.Name] = n.SizeBytes
	}
	if got["ns1"] != 500 || got["ns2"] != 0 {
		t.Errorf("sizes %v", got)
	}
}
