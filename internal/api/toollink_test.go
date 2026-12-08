package api

import "testing"

// TestToolLinkOpensAPage: an investigation step's "open" link names a route the UI has.
// "/fabric/congestion" opened the switch page of a switch named "congestion" (Not found).
func TestToolLinkOpensAPage(t *testing.T) {
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"fabric_congestion", nil, "/congestion"},
		{"vm", map[string]any{"vcenter": "vc 01", "name": "db#1"}, "/vms/vc%2001/db%231"},
		{"lun", map[string]any{"naa": "naa.600"}, "/luns/naa.600"},
		{"incident", map[string]any{"id": "INC-1"}, "/incidents/INC-1"},
		{"recent_changes", nil, "/history"},
	} {
		if got := toolLink(c.tool, c.args); got != c.want {
			t.Errorf("toolLink(%s) = %q, want %q", c.tool, got, c.want)
		}
	}
}
