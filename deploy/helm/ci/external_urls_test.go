package ci

import (
	"strings"
	"testing"
)

// victoriametrics.external URLs that cannot work stop the install with the
// fix. A writeURL with no path: VictoriaMetrics answers 400 "unsupported
// path requested" (v1.158.0, measured) and vmagent drops every block
// answered 400 (docs.victoriametrics.com/vmagent): all data silently lost.
// A readURL with /api/v1: every query 400s. Cluster URLs pass.
func TestExternalVMURLs(t *testing.T) {
	ext := []string{"--set", "victoriametrics.external.enabled=true", "--set", "credentials.existingSecret=c"}
	for _, tc := range []struct {
		write, read, wantErr string
	}{
		{"http://vm01:8428/api/v1/write", "http://vm01:8428", ""},
		{"http://vminsert:8480/insert/0/prometheus/api/v1/write", "http://vmselect:8481/select/0/prometheus/", ""},
		{"http://vm01:8428", "http://vm01:8428", "has no path"},
		{"http://vm01:8428/", "http://vm01:8428", "has no path"},
		{"http://vm01:8428/api/v1/write", "http://vm01:8428/api/v1/query", "without /api/v1"},
	} {
		args := append([]string{}, ext...)
		args = append(args, "--set", "victoriametrics.external.writeURLs={"+tc.write+"}", "--set", "victoriametrics.external.readURL="+tc.read)
		_, err := render(t, "../sanset", args...)
		if tc.wantErr == "" && err != nil {
			t.Errorf("%s %s: %v", tc.write, tc.read, err)
		}
		if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s %s: err %v, want %q", tc.write, tc.read, err, tc.wantErr)
		}
	}
}
