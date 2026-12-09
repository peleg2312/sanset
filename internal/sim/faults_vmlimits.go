package sim

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Fault modes for a site's own VictoriaMetrics and the vmauth in front of
// it (docs/simulation.md), through the same proxy as faults_vm.go.
const (
	// FaultVMQueryLen: VictoriaMetrics' default -search.maxQueryLen (16 KiB):
	// a longer query is refused with 422 "too long query".
	FaultVMQueryLen = "vm-query-len"
	// FaultVMHTML200: a sign-in portal or proxy in front of the metrics
	// database answers every query with an HTML page and status 200.
	FaultVMHTML200 = "vm-html-200"
)

// VMMaxQueryLen is the query cap of vm-query-len.
const VMMaxQueryLen = 16 * 1024

func init() {
	FaultModes = append(FaultModes, FaultVMQueryLen, FaultVMHTML200)
}

func (e *Estate) vmLimitsOn() bool { return e.Fault(FaultVMQueryLen) || e.Fault(FaultVMHTML200) }

// vmLimitFault answers r itself when a vm-query-len or vm-html-200 fault
// applies, and reports whether it did. The query body is put back for the
// proxy otherwise.
func (e *Estate) vmLimitFault(w http.ResponseWriter, r *http.Request) bool {
	if !e.vmLimitsOn() || !strings.Contains(r.URL.Path, "/api/v1/query") {
		return false
	}
	if e.Fault(FaultVMHTML200) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<!DOCTYPE html><html><head><title>Sign in</title></head><body>Please sign in</body></html>")
		return true
	}
	q := r.URL.Query().Get("query")
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		if v, err := url.ParseQuery(string(b)); err == nil && v.Get("query") != "" {
			q = v.Get("query")
		}
	}
	if len(q) <= VMMaxQueryLen {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprintf(w, `{"status":"error","errorType":"422","error":"too long query; got %d bytes; mustn't exceed -search.maxQueryLen=%d bytes"}`, len(q), VMMaxQueryLen)
	return true
}
