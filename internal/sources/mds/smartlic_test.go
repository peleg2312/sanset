package mds

import "testing"

// Smart Licensing (MDS 9.x) answers show license usage with
// TABLE_show_smart_lic_usage_auth_status and TABLE_show_smart_lic_usage
// (site, v1.0.13: "keys seen TABLE_show_smart_lic_usage_auth_status,
// ROW_show_smart_lic_usage..."). Key names carry a prefix; they are read by
// suffix. The authorization row has no feature and is skipped.
func TestParseSmartLicenses(t *testing.T) {
	body := map[string]any{
		"TABLE_show_smart_lic_usage_auth_status": map[string]any{"ROW_show_smart_lic_usage_auth_status": map[string]any{"smart_lic_usage_auth_status": "Not Applicable"}},
		"TABLE_show_smart_lic_usage": map[string]any{"ROW_show_smart_lic_usage": []any{
			map[string]any{"smart_lic_usage_entitlement_tag": "MDS_64G_PORT_ACTIVATION_PKG", "smart_lic_usage_description": "MDS 64G port activation", "smart_lic_usage_count": "48", "smart_lic_usage_status": "IN USE", "smart_lic_usage_export_status": "NOT RESTRICTED", "smart_lic_usage_enforcement_type": "NOT ENFORCED"},
			map[string]any{"smart_lic_usage_entitlement_tag": "SAN_ANALYTICS_PKG", "smart_lic_usage_count": "0", "smart_lic_usage_status": "NOT IN USE"},
		}},
	}
	ls := ParseLicenses(body)
	if len(ls) != 2 || ls[0].Feature != "MDS_64G_PORT_ACTIVATION_PKG" || ls[0].Count != 48 || ls[0].Status != "IN USE" || !ls[0].Installed || ls[1].Feature != "SAN_ANALYTICS_PKG" {
		t.Fatalf("smart JSON: %+v", ls)
	}
	txt := `License Authorization:
  Status: Not Applicable

MDS 64G 48-port Port Activation (MDS_64G_PORT_ACTIVATION_PKG):
  Description: MDS 64G port activation
  Count: 48
  Version: 1.0
  Status: IN USE
  Export status: NOT RESTRICTED
  Feature Name: PORT_ACTIVATION_PKG
  Enforcement type: NOT ENFORCED

SAN Analytics (SAN_ANALYTICS_PKG):
  Count: 1
  Status: IN USE
`
	ls = parseLicensesText(txt)
	if len(ls) != 2 || ls[0].Feature != "PORT_ACTIVATION_PKG" || ls[0].Count != 48 || ls[0].Status != "IN USE" || ls[1].Feature != "SAN_ANALYTICS_PKG" {
		t.Fatalf("smart text: %+v", ls)
	}
}
