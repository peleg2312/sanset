package sim

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// Fault modes for the metrics database (docs/simulation.md). They need the
// VictoriaMetrics in front of which sansim puts VMFaults: the config then
// points SANset at the proxy, as at a site's own VictoriaMetrics.
const (
	// FaultVMPartial: a VictoriaMetrics cluster with a storage node down,
	// on a vmselect too old for deny_partial_response: every query answer
	// carries "isPartial": true.
	FaultVMPartial = "vm-partial"
	// FaultVMInf: every query_range series gets a +Inf and a NaN point
	// (a ratio over zero I/O).
	FaultVMInf = "vm-inf"
	// FaultVMWrite413: a proxy in front of the write path refuses bodies
	// over VMWriteLimit with 413 (nginx's client_max_body_size).
	FaultVMWrite413 = "vm-write-413"
)

// VMWriteLimit is the body cap of vm-write-413.
var VMWriteLimit int64 = 64 << 10

func init() {
	FaultModes = append(FaultModes, FaultVMPartial, FaultVMInf, FaultVMWrite413)
}

// VMFaultsOn reports whether any metrics database fault is on.
func (e *Estate) VMFaultsOn() bool {
	return e.Fault(FaultVMPartial) || e.Fault(FaultVMInf) || e.Fault(FaultVMWrite413) ||
		e.vmLimitsOn() || e.Fault(FaultVMWrite429) || e.Fault(FaultVMRead401)
}

// VMFaults is a proxy to the VictoriaMetrics at target that applies the
// metrics database fault modes that are on.
func (e *Estate) VMFaults(target string) (http.Handler, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	rp.ModifyResponse = func(resp *http.Response) error {
		p := resp.Request.URL.Path
		if !strings.HasSuffix(p, "/api/v1/query_range") && !strings.HasSuffix(p, "/api/v1/query") {
			return nil
		}
		if !e.Fault(FaultVMPartial) && !e.Fault(FaultVMInf) {
			return nil
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		b = MangleVMAnswer(b, e.Fault(FaultVMPartial), e.Fault(FaultVMInf))
		resp.Body = io.NopCloser(bytes.NewReader(b))
		resp.ContentLength = int64(len(b))
		resp.Header.Del("Content-Length")
		resp.Header.Del("Content-Encoding")
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Accept-Encoding") // answers are rewritten as plain JSON
		if e.vmauthFault(w, r) {
			return
		}
		if e.Fault(FaultVMWrite413) && strings.Contains(r.URL.Path, "/import") {
			b, err := io.ReadAll(io.LimitReader(r.Body, VMWriteLimit+1))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if int64(len(b)) > VMWriteLimit {
				http.Error(w, "<html><body><h1>413 Request Entity Too Large</h1></body></html>", http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			r.ContentLength = int64(len(b))
		}
		if e.vmLimitFault(w, r) {
			return
		}
		rp.ServeHTTP(w, r)
	}), nil
}

// MangleVMAnswer applies vm-partial and vm-inf to one query answer. An
// answer it cannot read is returned as is.
func MangleVMAnswer(b []byte, partial, inf bool) []byte {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return b
	}
	if partial {
		m["isPartial"] = true
	}
	if inf {
		if d, ok := m["data"].(map[string]any); ok {
			if res, ok := d["result"].([]any); ok {
				for i, r := range res {
					s, ok := r.(map[string]any)
					if !ok {
						continue
					}
					if vs, ok := s["values"].([]any); ok && len(vs) > 0 {
						if p, ok := vs[0].([]any); ok && len(p) == 2 {
							vs[0] = []any{p[0], "+Inf"}
						}
						if p, ok := vs[len(vs)-1].([]any); ok && len(p) == 2 && len(vs) > 1 {
							vs[len(vs)-1] = []any{p[0], "NaN"}
						}
					}
					// One instant value in five: the rest stay real, so the
					// pages still have data to show around the bad points.
					if v, ok := s["value"].([]any); ok && len(v) == 2 && i%5 == 0 {
						s["value"] = []any{v[0], "+Inf"}
					}
				}
			}
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return b
	}
	return out
}
