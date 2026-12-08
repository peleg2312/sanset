package config

import (
	"fmt"
	"path"
	"strings"
)

// Site is one data center (docs/sites.md). Every source may name its site
// (sources[].site); a source that spans sites (kuparashit covers every
// vCenter, one Unisphere may manage arrays in two rooms, Harvest reads every
// ONTAP cluster) is split by Match: glob patterns on the names of the
// objects it reports. An object with no rule and no source site gets the
// site of what uses it (an array: the vCenters whose hosts see its devices),
// worked out in the topology build.
type Site struct {
	Name string `yaml:"name" json:"name"`
	// Match: patterns (shell globs, any case) on vCenter, PowerMax array id,
	// ONTAP cluster, PowerFlex system, MDS switch, OpenShift cluster and UCS
	// domain names. "vc-maof-*", "0001979005*", "fn-*".
	Match []string `yaml:"match,omitempty" json:"match,omitempty"`
}

// SiteRules is the part of the config the topology build needs to give
// each object its site: the sites in order and each source's site.
type SiteRules struct {
	Sites   []Site
	Sources map[string]string // source name -> site
}

// SiteRules collects the sites and the sources' site settings.
func (c *Config) SiteRules() SiteRules {
	r := SiteRules{Sites: append([]Site(nil), c.Sites...), Sources: map[string]string{}}
	for _, s := range c.Sources {
		if s.Site != "" {
			r.Sources[s.Name] = s.Site
		}
	}
	return r
}

// Names lists the sites in config order.
func (r SiteRules) Names() []string {
	out := make([]string, 0, len(r.Sites))
	for _, s := range r.Sites {
		out = append(out, s.Name)
	}
	return out
}

// Match is the site whose pattern matches name ("" = none). The first site
// in config order wins.
func (r SiteRules) Match(name string) string {
	n := strings.ToLower(name)
	for _, s := range r.Sites {
		for _, p := range s.Match {
			if ok, _ := path.Match(strings.ToLower(p), n); ok {
				return s.Name
			}
		}
	}
	return ""
}

// Of is an object's site: a matching pattern, else its source's site, else "".
func (r SiteRules) Of(name, source string) string {
	if s := r.Match(name); s != "" {
		return s
	}
	return r.Sources[source]
}

// Key changes whenever the rules change (the collector rebuilds then).
func (r SiteRules) Key() string {
	var b strings.Builder
	for _, s := range r.Sites {
		b.WriteString(s.Name + "=" + strings.Join(s.Match, ",") + ";")
	}
	for _, k := range sortedKeys(r.Sources) {
		b.WriteString(k + ">" + r.Sources[k] + ";")
	}
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// validateSites: names unique and set, patterns well formed, and every
// source's site is a listed one (a typo would quietly leave it unassigned).
// A source may name a site when no sites are listed: the list then comes
// from the sources.
func (c *Config) validateSites() error {
	seen := map[string]bool{}
	for _, s := range c.Sites {
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("sites: a site has no name")
		}
		k := strings.ToLower(s.Name)
		if seen[k] {
			return fmt.Errorf("sites: %q is listed twice", s.Name)
		}
		seen[k] = true
		for _, p := range s.Match {
			if _, err := path.Match(p, ""); err != nil {
				return fmt.Errorf("sites: %s: bad pattern %q", s.Name, p)
			}
		}
	}
	if len(c.Sites) == 0 {
		return nil
	}
	for _, s := range c.Sources {
		if s.Site != "" && !seen[strings.ToLower(s.Site)] {
			return fmt.Errorf("source %s: site %q is not in sites", s.Name, s.Site)
		}
	}
	return nil
}

// fillSites: with no sites listed, the sources' sites make the list (in
// source order), so `site:` on the sources alone is enough. A source's
// site takes the spelling of the listed one ("MAOF" -> "maof").
func (c *Config) fillSites() {
	if len(c.Sites) == 0 {
		seen := map[string]bool{}
		for _, s := range c.Sources {
			if k := strings.ToLower(s.Site); k != "" && !seen[k] {
				seen[k] = true
				c.Sites = append(c.Sites, Site{Name: s.Site})
			}
		}
	}
	canon := map[string]string{}
	for _, s := range c.Sites {
		canon[strings.ToLower(s.Name)] = s.Name
	}
	for i := range c.Sources {
		if n, ok := canon[strings.ToLower(c.Sources[i].Site)]; ok {
			c.Sources[i].Site = n
		}
	}
}
