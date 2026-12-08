package topology

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// The facet table answers what the list filters would find: every count
// matches a plain SQL count over the same snapshot, for each mix of filters.
func TestFacets(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	rows, err := db.Query(`SELECT id FROM luns ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) < 5 {
		t.Fatalf("fixture has %d LUNs, want 5", len(ids))
	}
	// Two clusters in vc-a, vc-b at site east, three platforms and one LUN on no array.
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE hosts SET cluster = 'CL-TEST' WHERE name = 'esx-a2'`, nil},
		{`UPDATE vms SET cluster = 'CL-TEST' WHERE host_name = 'esx-a2'`, nil},
		{`UPDATE vcenters SET site = 'east' WHERE name = 'vc-b'`, nil},
		{`UPDATE luns SET pm_array = '', sys = '', site = ''`, nil},
		{`UPDATE luns SET pm_array = 'pm-1' WHERE id IN (?, ?)`, []any{ids[0], ids[1]}},
		{`UPDATE luns SET sys = 'na-1', site = 'east' WHERE id = ?`, []any{ids[2]}},
		{`INSERT INTO ontap_luns (cluster, svm, volume, name, lun_id) VALUES ('na-1', 'svm1', 'v1', 'l1', ?)`, []any{ids[2]}},
		{`UPDATE luns SET sys = 'pf-1' WHERE id = ?`, []any{ids[3]}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	db.Close()
	os.Remove(path + ".sha256")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	ft, err := s.FacetTable(ctx)
	if err != nil {
		t.Fatal(err)
	}

	const arr = `CASE WHEN l.pm_array != '' THEN l.pm_array ELSE l.sys END`
	count := func(q string, args ...any) int {
		var n int
		if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(q, err)
		}
		return n
	}
	// want is the same answer by plain SQL counts, one option at a time.
	want := func(f FacetFilter) Facets {
		out := Facets{VCenters: []FacetVC{}, Arrays: []FacetArray{}, Clusters: []FacetCluster{}}
		r, err := s.db.QueryContext(ctx, `SELECT name, site FROM vcenters`)
		if err != nil {
			t.Fatal(err)
		}
		type vc struct{ name, site string }
		var vcs []vc
		for r.Next() {
			var v vc
			r.Scan(&v.name, &v.site)
			vcs = append(vcs, v)
		}
		r.Close()
		for _, v := range vcs {
			if f.Site != "" && v.site != f.Site {
				continue
			}
			vms := count(`SELECT count(*) FROM vms x JOIN vcenters c ON c.id = x.vc_id WHERE c.name = ? AND (? = '' OR x.cluster = ?)
  AND (? = '' OR EXISTS (SELECT 1 FROM vm_paths p JOIN luns l ON l.id = p.lun_id WHERE p.vm_id = x.id AND `+arr+` = ?))`,
				v.name, f.Cluster, f.Cluster, f.Array, f.Array)
			hosts := count(`SELECT count(*) FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND (? = '' OR h.cluster = ?)
  AND (? = '' OR EXISTS (SELECT 1 FROM host_luns hl JOIN luns l ON l.id = hl.lun_id WHERE hl.host_id = h.id AND `+arr+` = ?))`,
				v.name, f.Cluster, f.Cluster, f.Array, f.Array)
			luns := count(`SELECT count(*) FROM luns l WHERE (? = '' OR `+arr+` = ?) AND (? = '' OR l.site = ?)
  AND EXISTS (SELECT 1 FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id
    WHERE hl.lun_id = l.id AND c.name = ? AND (? = '' OR h.cluster = ?))`,
				f.Array, f.Array, f.Site, f.Site, v.name, f.Cluster, f.Cluster)
			if vms+hosts > 0 {
				out.VCenters = append(out.VCenters, FacetVC{v.name, vms, hosts, luns})
			}
		}
		for _, a := range []FacetArray{{Name: "pm-1", Platform: "powermax"}, {Name: "na-1", Platform: "netapp"}, {Name: "pf-1", Platform: "powerflex"}} {
			a.VMs = count(`SELECT count(*) FROM vms x JOIN vcenters c ON c.id = x.vc_id WHERE (? = '' OR c.name = ?) AND (? = '' OR x.cluster = ?) AND (? = '' OR c.site = ?)
  AND EXISTS (SELECT 1 FROM vm_paths p JOIN luns l ON l.id = p.lun_id WHERE p.vm_id = x.id AND `+arr+` = ?)`,
				f.VC, f.VC, f.Cluster, f.Cluster, f.Site, f.Site, a.Name)
			a.LUNs = count(`SELECT count(*) FROM luns l WHERE `+arr+` = ? AND (? = '' OR l.site = ?)
  AND (? = '' AND ? = '' OR EXISTS (SELECT 1 FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id
    WHERE hl.lun_id = l.id AND (? = '' OR c.name = ?) AND (? = '' OR h.cluster = ?)))`,
				a.Name, f.Site, f.Site, f.VC, f.Cluster, f.VC, f.VC, f.Cluster, f.Cluster)
			if a.LUNs > 0 || a.VMs > 0 {
				out.Arrays = append(out.Arrays, a)
			}
		}
		r, err = s.db.QueryContext(ctx, `SELECT DISTINCT c.name, h.cluster, c.site FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.cluster != '' ORDER BY 1, 2`)
		if err != nil {
			t.Fatal(err)
		}
		type cl struct{ vc, name, site string }
		var cls []cl
		for r.Next() {
			var c cl
			r.Scan(&c.vc, &c.name, &c.site)
			cls = append(cls, c)
		}
		r.Close()
		for _, c := range cls {
			if (f.Site != "" && c.site != f.Site) || (f.VC != "" && c.vc != f.VC) {
				continue
			}
			vms := count(`SELECT count(*) FROM vms x JOIN vcenters c ON c.id = x.vc_id WHERE c.name = ? AND x.cluster = ?
  AND (? = '' OR EXISTS (SELECT 1 FROM vm_paths p JOIN luns l ON l.id = p.lun_id WHERE p.vm_id = x.id AND `+arr+` = ?))`,
				c.vc, c.name, f.Array, f.Array)
			hosts := count(`SELECT count(*) FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.cluster = ?
  AND (? = '' OR EXISTS (SELECT 1 FROM host_luns hl JOIN luns l ON l.id = hl.lun_id WHERE hl.host_id = h.id AND `+arr+` = ?))`,
				c.vc, c.name, f.Array, f.Array)
			if vms+hosts > 0 || f.Array == "" {
				out.Clusters = append(out.Clusters, FacetCluster{c.vc, c.name, vms, hosts})
			}
		}
		return out
	}

	for _, f := range []FacetFilter{
		{},
		{VC: "vc-a"},
		{VC: "vc-b"},
		{Array: "pm-1"},
		{Array: "na-1"},
		{Array: "pf-1"},
		{Array: "nope"},
		{Cluster: "CL-TEST"},
		{VC: "vc-a", Cluster: "CL-PROD"},
		{VC: "vc-a", Array: "pm-1"},
		{Cluster: "CL-PROD", Array: "pf-1"},
		{Site: "east"},
		{Site: "east", Array: "pm-1"},
		{Site: "east", VC: "vc-a"},
	} {
		t.Run(fmt.Sprintf("%+v", f), func(t *testing.T) {
			got, w := ft.Filter(f), want(f)
			if !reflect.DeepEqual(got, w) {
				t.Errorf("Filter(%+v)\n got %+v\nwant %+v", f, got, w)
			}
		})
	}
	// The fixture must make the filters bite, or the comparison proves little.
	if a, b := ft.Filter(FacetFilter{}), ft.Filter(FacetFilter{VC: "vc-b"}); len(a.Arrays) == len(b.Arrays) {
		t.Errorf("vc-b should narrow the arrays: all %+v, vc-b %+v", a.Arrays, b.Arrays)
	}
}

func TestNatural(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"vc2", "vc10", -1}, {"vc10", "vc2", 1}, {"vc02", "vc2", 0}, {"a", "b", -1}, {"vc1", "vc1a", -1}} {
		if got := natural(c.a, c.b); got != c.want {
			t.Errorf("natural(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
