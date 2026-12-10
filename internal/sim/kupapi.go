package sim

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// Kuparashit API shapes the fake can answer in (docs/kuparashit.md):
// a = {"<vc>": {"<name>": {...}}}, b = [{"vc", "name", ...}], c = {"<name>": {"vc", ...}}.
var KupShapes = []string{"a", "b", "c"}

// KuparashitAPI serves the estate as the kuparashit HTTP API: GET /esx, /vm
// and /ds, each covering every vCenter, in shape a, b or c. A request without
// "Authorization: Bearer <token>" gets 401. Answers are gzipped when asked.
func (e *Estate) KuparashitAPI(shape, token string) (http.Handler, error) {
	switch shape {
	case "a", "b", "c":
	default:
		return nil, fmt.Errorf("kuparashit shape %q: use a, b or c", shape)
	}
	ex := e.kupExports()
	vcs := make([]string, 0, len(ex))
	for vc := range ex {
		vcs = append(vcs, vc)
	}
	sort.Strings(vcs)
	// items returns vc -> name -> item for one kind.
	items := func(kind string) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, vc := range vcs {
			m := map[string]any{}
			x := ex[vc]
			switch kind {
			case "esx":
				for n, h := range x.ESX {
					m[n] = h
				}
			case "vm":
				for n, v := range x.VMs {
					m[n] = v
				}
			case "ds":
				for n, d := range x.DS {
					m[n] = d
				}
			}
			out[vc] = m
		}
		return out
	}
	// asMap turns an item into a map so a vCenter and name can be added.
	asMap := func(v any) map[string]any {
		b, _ := json.Marshal(v)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}
	answer := func(kind string) any {
		byVC := items(kind)
		switch shape {
		case "b":
			rows := []map[string]any{}
			for _, vc := range vcs {
				names := sortedKeys(byVC[vc])
				for _, n := range names {
					m := asMap(byVC[vc][n])
					m["vcenter"], m["name"] = vc, n
					rows = append(rows, m)
				}
			}
			return map[string]any{"data": rows, "count": len(rows)}
		case "c":
			out := map[string]any{}
			for _, vc := range vcs {
				for n, it := range byVC[vc] {
					m := asMap(it)
					m["vc"] = vc
					out[n] = m // a name in two vCenters: the last one wins, like the real API might
				}
			}
			return out
		}
		return byVC
	}
	mux := http.NewServeMux()
	for _, kind := range []string{"esx", "vm", "ds"} {
		mux.HandleFunc("GET /"+kind, func(w http.ResponseWriter, r *http.Request) {
			if !kupTokenOK(e, r, token) {
				http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
				return
			}
			body, _ := json.Marshal(answer(kind))
			if e.kupFault(w, kind, &body) {
				return
			}
			// Like a web server serving the latest snapshot file: an ETag
			// from the content, and 304 when the client already has it.
			sum := sha256.Sum256(body)
			etag := `"` + hex.EncodeToString(sum[:8]) + `"`
			etag, lastMod, honour := e.kupValidators(etag)
			w.Header().Set("ETag", etag)
			if lastMod != "" {
				w.Header().Set("Last-Modified", lastMod)
			}
			if honour && r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				gz := gzip.NewWriter(w)
				defer gz.Close()
				gz.Write(body)
				return
			}
			w.Write(body)
		})
	}
	return mux, nil
}

// kupTokenOK checks the token: "Authorization: Bearer <t>", or with the
// kup-token-header fault only "X-API-Key: <t>".
func kupTokenOK(e *Estate, r *http.Request, token string) bool {
	if e.Fault(FaultKupTokenHeader) {
		return r.Header.Get("X-API-Key") == token
	}
	return r.Header.Get("Authorization") == "Bearer "+token
}
