package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

func TestSetSites(t *testing.T) {
	before := &config.Config{
		Sites: []config.Site{{Name: "maof", Match: []string{"vc-maof-*"}}, {Name: "fn"}, {Name: "dr"}},
		Sources: []config.Source{
			{Name: "uni-1", Type: config.TypeUnisphere, Site: "maof"},
			{Name: "mds-a", Type: config.TypeMDS, Site: "fn"},
			{Name: "mds-b", Type: config.TypeMDS, Site: "dr"},
			{Name: "kup", Type: config.TypeKuparashit},
		},
	}
	run := func(v sitesSetting) (*config.Overlay, string, error) {
		b, _ := json.Marshal(v)
		ov := &config.Overlay{}
		what, err := setSites(ov, b, false, before)
		return ov, what, err
	}
	// Rename maof to tlv, delete dr, put kup at fn.
	ov, what, err := run(sitesSetting{
		Sites:   []config.Site{{Name: "tlv", Match: []string{"vc-maof-*", " "}}, {Name: "fn"}},
		Renamed: map[string]string{"tlv": "maof"},
		Sources: map[string]string{"kup": "FN"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range *ov.Sources {
		got[s.Name] = s.Site
	}
	if got["uni-1"] != "tlv" || got["mds-a"] != "fn" || got["mds-b"] != "" || got["kup"] != "fn" {
		t.Errorf("sources %v", got)
	}
	if len(*ov.Sites) != 2 || len((*ov.Sites)[0].Match) != 1 || !strings.Contains(what, "renamed maof to tlv") || !strings.Contains(what, "3 sources moved") {
		t.Errorf("sites %+v, %q", *ov.Sites, what)
	}
	// Nothing changed: nothing saved.
	if _, what, err := run(sitesSetting{Sites: before.Sites}); err != nil || what != "" {
		t.Errorf("same: %q %v", what, err)
	}
	for _, bad := range []sitesSetting{
		{Sites: []config.Site{{Name: "a"}, {Name: "A"}}},
		{Sites: []config.Site{{Name: ""}}},
		{Sites: []config.Site{{Name: "x y"}}},
		{Sites: []config.Site{{Name: "a", Match: []string{"[bad"}}}},
		{Sites: []config.Site{{Name: "a"}}, Sources: map[string]string{"kup": "nowhere"}},
	} {
		if _, _, err := run(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
