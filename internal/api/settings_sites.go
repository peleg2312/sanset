package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Settings > Sites (docs/sites.md): add, rename and delete sites, edit their
// name patterns and set each source's site, in one save. A rename carries
// every source on the old name over to the new one; a deleted site's
// sources lose their site. The topology picks the new rules up at its next
// build (the collector rebuilds when the rules change).

// sitesSetting is what the Sites tab sends.
type sitesSetting struct {
	Sites []config.Site `json:"sites"`
	// Renamed: new name -> the name the site had when the screen loaded it.
	Renamed map[string]string `json:"renamed,omitempty"`
	// Sources: source name -> its site ("" = none). Sources left out keep
	// theirs (renamed or dropped with their site).
	Sources map[string]string `json:"sources,omitempty"`
}

// setSites is the "sites" section of setSection.
func setSites(ov *config.Overlay, v json.RawMessage, reset bool, before *config.Config) (string, error) {
	if reset {
		if ov.Sites == nil {
			return "", nil
		}
		ov.Sites = nil
		return "Sites back to config.yaml", nil
	}
	var in sitesSetting
	d := json.NewDecoder(strings.NewReader(string(v)))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("sites: %w", err)
	}
	if in.Sites == nil {
		in.Sites = []config.Site{}
	}
	names := map[string]string{} // lower -> as written
	for i := range in.Sites {
		s := &in.Sites[i]
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			return "", fmt.Errorf("site %d has no name", i+1)
		}
		if strings.ContainsAny(s.Name, "/ ") {
			return "", fmt.Errorf("site %q: no spaces or slashes in a site name", s.Name)
		}
		k := strings.ToLower(s.Name)
		if names[k] != "" {
			return "", fmt.Errorf("site %q is listed twice", s.Name)
		}
		names[k] = s.Name
		var m []string
		for _, p := range s.Match {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if _, err := path.Match(p, ""); err != nil {
				return "", fmt.Errorf("site %s: bad pattern %q", s.Name, p)
			}
			m = append(m, p)
		}
		s.Match = m
	}
	oldToNew := map[string]string{}
	var renames []string
	for nw, old := range in.Renamed {
		if old != "" && !strings.EqualFold(old, nw) && names[strings.ToLower(nw)] != "" {
			oldToNew[strings.ToLower(old)] = names[strings.ToLower(nw)]
			renames = append(renames, old+" to "+nw)
		}
	}
	sort.Strings(renames)
	// Each source's site: as sent, else its old one carried over a rename,
	// else dropped with a deleted site.
	srcs := slices.Clone(before.Sources)
	moved := 0
	for i := range srcs {
		s := &srcs[i]
		want, sent := in.Sources[s.Name]
		if !sent {
			want = s.Site
			if nw, ok := oldToNew[strings.ToLower(want)]; ok {
				want = nw
			}
		}
		want = strings.TrimSpace(want)
		if want != "" {
			if n := names[strings.ToLower(want)]; n != "" {
				want = n
			} else if sent {
				return "", fmt.Errorf("source %s: site %q is not in the list", s.Name, want)
			} else {
				want = "" // its site was deleted
			}
		}
		if want != s.Site {
			s.Site = want
			moved++
		}
	}
	sameSites := len(in.Sites) == len(before.Sites)
	for i := 0; sameSites && i < len(in.Sites); i++ {
		sameSites = in.Sites[i].Name == before.Sites[i].Name && slices.Equal(in.Sites[i].Match, before.Sites[i].Match)
	}
	if sameSites && moved == 0 {
		return "", nil
	}
	ov.Sites = &in.Sites
	if moved > 0 {
		ov.Sources = &srcs
	}
	list := make([]string, len(in.Sites))
	for i, s := range in.Sites {
		list[i] = s.Name
	}
	what := "Sites: " + strings.Join(list, ", ")
	if len(list) == 0 {
		what = "Sites: none"
	}
	if len(renames) > 0 {
		what += " (renamed " + strings.Join(renames, ", ") + ")"
	}
	if moved > 0 {
		what += fmt.Sprintf("; %d source%s moved", moved, plural(moved))
	}
	return what, nil
}

// siteObjects serves GET /api/sites/objects: every object that can carry a
// site, its source and the site it has now, for the Sites tab's preview.
func (s *Server) siteObjects(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	return t.SiteObjects(r.Context())
}
