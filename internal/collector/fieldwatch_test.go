package collector

import (
	"bytes"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// Checked fields are exported (1 found, 0.5 empty, 0 missing); not asked ones are not.
func TestExportFields(t *testing.T) {
	scrape := func() string {
		var b bytes.Buffer
		metrics.WritePrometheus(&b)
		return b.String()
	}
	exportFields("unisphere", "unis-fields-test", []probe.FieldState{
		{Field: "systems/*/volumes: effective_wwn | wwn", Status: probe.Found, Used: "wwn"},
		{Field: "StorageGroup WriteResponseTime", Status: probe.Missing},
		{Field: "symmetrix/*/srp: srpId", Status: probe.NotAsked},
	})
	s := scrape()
	for _, want := range []string{
		`sanset_source_field_found{source="unisphere",instance="unis-fields-test",field="systems/*/volumes: effective_wwn | wwn",used="wwn"} 1`,
		`sanset_source_field_found{source="unisphere",instance="unis-fields-test",field="StorageGroup WriteResponseTime",used=""} 0`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(s, "srpId") {
		t.Error("not asked field exported")
	}
	exportFields("unisphere", "unis-fields-test", nil)
	if strings.Contains(scrape(), `instance="unis-fields-test"`) {
		t.Fatal("old series kept")
	}
}
