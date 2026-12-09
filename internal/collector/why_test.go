package collector

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// A failed cycle leaves its kind for the Sources page (api.sourceWhy).
func TestNoteWhyExportsKind(t *testing.T) {
	noteWhy("unisphere", "why-test", &httpx.AuthPausedError{Method: "GET", Path: "/x", Until: time.Now()})
	noteWhy("unisphere", "why-test-ok", nil)
	var b bytes.Buffer
	metrics.WritePrometheus(&b)
	if !strings.Contains(b.String(), `sanset_source_failure_timestamp{source="unisphere",instance="why-test",kind="auth_paused"}`) {
		t.Fatal("kind not exported")
	}
	if strings.Contains(b.String(), `instance="why-test-ok"`) {
		t.Fatal("a good cycle exported a failure")
	}
}
