package unisphere

import (
	"strings"
)

// NormFEPort turns every form of a front-end port or director id into one
// key: "fa-1d:4", "FA-1D:04", " FA-1D : 4 " -> "FA-1D:4"; "1D:4" -> "FA-1D:4"
// when pre knows the director ("1D" -> "FA-1D", from the array's own port
// list); a director alone ("FA-1D", "1D") stays a director. A short form with
// an unknown director stays short ("1D:4"): the type letters are not guessed.
// Used for the FEPort and FEDirector metric ids, the port list and the
// masking port groups, so the joins to each other and to the MDS logins
// (by WWPN) do not depend on which form Unisphere answered.
func NormFEPort(s string, pre map[string]string) string {
	s = strings.ToUpper(strings.Join(strings.Fields(s), ""))
	dir, port, has := strings.Cut(s, ":")
	if has {
		port = strings.TrimLeft(port, "0")
		if port == "" {
			port = "0"
		}
	}
	if !strings.Contains(dir, "-") {
		if full := pre[dir]; full != "" {
			dir = full
		}
	}
	if !has {
		return dir
	}
	return dir + ":" + port
}

// dirPrefixes maps "1D" -> "FA-1D" for the directors of an array's ports.
func dirPrefixes(ports []Port) map[string]string {
	m := map[string]string{}
	for _, p := range ports {
		d := strings.ToUpper(p.Director())
		if _, short, ok := strings.Cut(d, "-"); ok && short != "" {
			m[short] = d
		}
	}
	return m
}

// normFEIDs rewrites the instance ids of an FEPort or FEDirector answer.
func normFEIDs(category string, m *CategoryMetrics, ports []Port) {
	if category != "FEPort" && category != "FEDirector" {
		return
	}
	pre := dirPrefixes(ports)
	for i := range m.MetricInstances {
		m.MetricInstances[i].ID = NormFEPort(m.MetricInstances[i].ID, pre)
	}
}

// normArrayIDs gives the Array category's instance id (the array's own
// serial) its 12 digits: some releases print it without the leading zeros,
// and every series, key and join uses the 12-digit one.
func normArrayIDs(category string, m *CategoryMetrics) {
	if category != "Array" {
		return
	}
	for i := range m.MetricInstances {
		id := strings.TrimSpace(m.MetricInstances[i].ID)
		if n := len(id); n > 0 && n < 12 && strings.Trim(id, "0123456789") == "" {
			m.MetricInstances[i].ID = strings.Repeat("0", 12-n) + id
		}
	}
}
