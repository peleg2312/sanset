package topology

import "testing"

func TestOrderBy(t *testing.T) {
	allowed := map[string]string{"name": "v.name", "cluster": "v.cluster, v.host_name, v.name", "fab": "COALESCE(v.fabrics,0), v.name"}
	for _, c := range []struct{ sort, want string }{
		{"name", "v.name"},
		{"-name", "v.name DESC"},
		{"-cluster", "v.cluster DESC, v.host_name DESC, v.name DESC"},
		{"-fab", "COALESCE(v.fabrics,0) DESC, v.name DESC"},
		{"x; DROP TABLE vms", "v.name"},
		{"", "v.name"},
	} {
		if got := orderBy(c.sort, allowed, "v.name"); got != c.want {
			t.Errorf("orderBy(%q) = %q, want %q", c.sort, got, c.want)
		}
	}
}
