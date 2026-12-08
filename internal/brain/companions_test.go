package brain

import (
	"os"
	"strings"
	"testing"
)

// deploy/brain/companions/mcp.json (docs/mcp-companions.md) is a fragment
// for the team's .mcp.json: it parses, and every server stays unused by
// SANset until its HOST / TOKEN placeholders are filled in.
func TestCompanionsOffUntilFilled(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/brain/companions/mcp.json")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := parseMCPJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"victoriametrics": true, "grafana": true, "kubernetes": true, "ontap": true, "harvest": true}
	for _, s := range ss {
		if !want[s.Name] {
			t.Errorf("unexpected server %s", s.Name)
		}
		delete(want, s.Name)
		if !strings.Contains(s.Unusable, "placeholder") {
			t.Errorf("%s is usable as shipped: %q", s.Name, s.Unusable)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing %v", want)
	}
}

// The companions' write tools stay hidden even if a server marked them
// read only; their read tools are offered (tool names from each project's
// documentation or source, December 2026).
func TestCompanionToolsGuard(t *testing.T) {
	ro := true
	for name, reads := range map[string]bool{
		// VictoriaMetrics MCP
		"query": true, "query_range": true, "label_values": true, "metrics_metadata": true,
		// Grafana MCP
		"search_dashboards": true, "get_dashboard_by_uid": true, "query_prometheus": true, "list_datasources": true,
		"update_dashboard": false, "create_folder": false, "create_datasource": false,
		// kubernetes-mcp-server
		"pods_list": true, "pods_log": true, "resources_get": true, "events_list": true,
		"pods_exec": false, "pods_delete": false, "resources_create_or_update": false,
		// Harvest MCP
		"metrics_query": true, "infrastructure_health": true, "get_active_alerts": true,
		"create_alert_rule": false, "delete_alert_rule": false, "reload_prometheus_rules": false,
	} {
		if got := WhyNotReadOnly(name, ToolAnnotations{ReadOnlyHint: &ro}) == ""; got != reads {
			t.Errorf("%s: offered=%v want %v", name, got, reads)
		}
	}
}
