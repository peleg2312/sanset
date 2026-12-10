package sim

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Kuparashit API fault modes (docs/simulation.md): answers as messy as a
// real in-house export, each of which failed a whole vCenter or download
// before (docs/kuparashit.md).
const (
	// FaultKupOddTypes: fields in other JSON types than the usual ones: a
	// host's pwwns as objects, a host's fi as a list, a VM's naas as
	// objects, a VM's hostname as a list and url as an object, a
	// datastore's cluster as an object; shape b also gets a null row.
	FaultKupOddTypes = "kup-odd-types"
	// FaultKupPlaceholders: VM naas "N/A" / "none" / "-", every host's luns
	// with its local boot disk (mpx.vmhba32:C0:T0:L0) and an "N/A", and one
	// RDM given as the vml id ESXi shows for it.
	FaultKupPlaceholders = "kup-placeholders"
	// FaultKupNameDrift: VMs name their host in upper case or by its short
	// name and their datastore with a trailing space or as "[ds] path"; the
	// vm download spells vCenter vc01 "VC01.corp.local".
	FaultKupNameDrift = "kup-name-drift"
	// FaultKupHTML: GET /vm answers 200 with a proxy's HTML page.
	FaultKupHTML = "kup-html"
	// FaultKupGzipRaw: GET /vm answers gzipped bytes without
	// Content-Encoding (a web server handing out vm.json.gz as it is).
	FaultKupGzipRaw = "kup-gzip-raw"
	// FaultKupVCMissing: the vm download leaves out the last vCenter (the
	// esx and ds downloads still have it), as when kuparashit's export of
	// that vCenter failed.
	FaultKupVCMissing = "kup-vc-missing"
	// FaultKupThin: the vm download has 1 in 10 of each vCenter's VMs (an
	// export job cut short behind the API, still valid JSON with 200).
	FaultKupThin = "kup-thin"
	// FaultKupETagChurn: every answer has a new ETag and Last-Modified now
	// and If-None-Match is ignored (never 304), with the same body.
	FaultKupETagChurn = "kup-etag-churn"
	// FaultKupStale: the answers carry a Last-Modified three days old: the
	// API serves an inventory that stopped updating.
	FaultKupStale = "kup-stale"
	// FaultKupPlainSizes: datastore sizes are plain numbers in GB
	// (PowerCLI CapacityGB, 1689.75), not "1.65TB" strings.
	FaultKupPlainSizes = "kup-plain-sizes"
	// FaultKupTokenHeader: the API wants the token in "X-API-Key: <token>",
	// not "Authorization: Bearer" (SANset tries the usual forms).
	FaultKupTokenHeader = "kup-token-header"
)

func init() {
	FaultModes = append(FaultModes, FaultKupOddTypes, FaultKupPlaceholders, FaultKupNameDrift, FaultKupHTML, FaultKupGzipRaw)
	FaultModes = append(FaultModes, FaultKupVCMissing, FaultKupThin, FaultKupETagChurn, FaultKupStale, FaultKupPlainSizes, FaultKupTokenHeader)
}

// KupVMLocalDisk is the local boot disk kup-placeholders adds to each host.
const KupVMLocalDisk = "mpx.vmhba32:C0:T0:L0"

// kupFault applies the kuparashit fault modes to one answer. It returns
// true when it wrote the answer itself (kup-html, kup-gzip-raw); otherwise
// it may have changed *body.
func (e *Estate) kupFault(w http.ResponseWriter, kind string, body *[]byte) bool {
	if kind == "vm" && e.Fault(FaultKupHTML) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<!DOCTYPE html>\n<html><head><title>Proxy Error</title></head><body>upstream timed out</body></html>"))
		return true
	}
	*body = e.kupLinkFault(kind, *body)
	if e.Fault(FaultKupOddTypes) || e.Fault(FaultKupPlaceholders) || e.Fault(FaultKupNameDrift) {
		*body = kupMess(*body, kind, e.Fault(FaultKupOddTypes), e.Fault(FaultKupPlaceholders), e.Fault(FaultKupNameDrift))
	}
	if kind == "vm" && (e.Fault(FaultKupVCMissing) || e.Fault(FaultKupThin)) {
		*body = kupDrop(*body, e.Fault(FaultKupVCMissing), e.Fault(FaultKupThin))
	}
	if kind == "ds" && e.Fault(FaultKupPlainSizes) {
		var v any
		if json.Unmarshal(*body, &v) == nil {
			for _, d := range kupItems(v, kind) {
				if gb, ok := kupGB(d["size"]); ok {
					d["size"] = gb
				}
			}
			if b, err := json.Marshal(v); err == nil {
				*body = b
			}
		}
	}
	if kind == "vm" && e.Fault(FaultKupGzipRaw) {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		gz.Write(*body)
		gz.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(b.Bytes())
		return true
	}
	return false
}

// kupItems finds the items of a decoded answer in any shape (a, b, c):
// objects carrying the kind's own field, sorted by url so "the first" is
// the same every time.
func kupItems(v any, kind string) []map[string]any {
	mark := map[string]string{"esx": "pwwns", "vm": "hostname", "ds": "size"}[kind]
	var out []map[string]any
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 3 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x[mark]; ok {
				out = append(out, x)
				return
			}
			for _, c := range x {
				walk(c, depth+1)
			}
		case []any:
			for _, c := range x {
				walk(c, depth+1)
			}
		}
	}
	walk(v, 0)
	sort.Slice(out, func(i, j int) bool { return kupStr(out[i]["url"]) < kupStr(out[j]["url"]) })
	return out
}

func kupStr(v any) string { s, _ := v.(string); return s }

// kupMess rewrites one answer for the item fault modes.
func kupMess(body []byte, kind string, odd, placeholders, drift bool) []byte {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return body
	}
	items := kupItems(v, kind)
	if len(items) == 0 {
		return body
	}
	at := func(i int) map[string]any { return items[i%len(items)] }
	if odd {
		switch kind {
		case "esx":
			h := at(0)
			var objs []any
			for _, w := range h["pwwns"].([]any) {
				objs = append(objs, map[string]any{"wwpn": w, "state": "online"})
			}
			h["pwwns"] = objs
			at(1)["fi"] = []any{at(1)["fi"], "fi-b"}
		case "vm":
			at(0)["hostname"] = []any{at(0)["hostname"]}
			at(1)["url"] = map[string]any{"href": at(1)["url"]}
			for i := range items {
				if l, ok := items[i]["naas"].([]any); ok && len(l) > 0 {
					objs := make([]any, len(l))
					for j, n := range l {
						objs[j] = map[string]any{"naa": n, "mode": "physical"}
					}
					items[i]["naas"] = objs
					break
				}
			}
		case "ds":
			at(0)["cluster"] = map[string]any{"name": at(0)["cluster"]}
		}
		if m, ok := v.(map[string]any); ok {
			if rows, ok := m["data"].([]any); ok {
				m["data"] = append(rows, nil)
			}
		}
	}
	if placeholders {
		switch kind {
		case "esx":
			for _, h := range items {
				switch l := h["luns"].(type) {
				case []any:
					h["luns"] = append(l, KupVMLocalDisk, "N/A")
				case string: // kup-joined-ids ran first: one more joined pair
					h["luns"] = strings.TrimSpace(l + " " + KupVMLocalDisk + " N/A")
				}
			}
		case "vm":
			n, vml := 0, false
			for _, x := range items {
				if l, ok := x["naas"].([]any); ok && len(l) > 0 {
					if !vml {
						if s := kupStr(l[0]); strings.HasPrefix(s, "naa.6") && len(s) == 36 {
							l[0] = "vml.0200000000" + s[4:] + "53594d4d4554" // + model
							vml = true
						}
					}
					continue
				}
				// Only a VM with no devices ("", "not found") gets a placeholder; a joined string (kup-joined-ids ran
				// first) is its RDMs, not an empty list: before, every RDM of the estate was wiped.
				if s, ok := x["naas"].(string); ok && (strings.Contains(s, "naa.") || strings.Contains(s, "eui.") || strings.Contains(s, "vml.")) {
					continue
				}
				x["naas"] = []string{"N/A", "none", "-"}[n%3]
				n++
			}
		}
	}
	if drift && kind == "vm" {
		for i, x := range items {
			h := kupStr(x["hostname"])
			switch i % 4 {
			case 0:
				x["hostname"] = strings.ToUpper(h)
			case 1:
				if h != "" && !strings.Contains(h, ".") {
					x["hostname"] = h + ".corp.local"
				}
			case 2:
				if d := kupStr(x["datastore"]); d != "" {
					x["datastore"] = d + " "
				}
			case 3:
				if d := kupStr(x["datastore"]); d != "" {
					x["datastore"] = "[" + d + "] " + "vm/vm.vmx"
				}
			}
		}
		switch m := v.(type) {
		case map[string]any:
			if x, ok := m["vc01"]; ok { // shape a
				delete(m, "vc01")
				m["VC01.corp.local"] = x
			}
		}
		for _, x := range items { // shapes b and c
			for _, k := range []string{"vc", "vcenter"} {
				if kupStr(x[k]) == "vc01" {
					x[k] = "VC01.corp.local"
				}
			}
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return body
	}
	return b
}

// kupValidators gives an answer's ETag and Last-Modified and whether
// If-None-Match is honoured, for kup-etag-churn and kup-stale.
func (e *Estate) kupValidators(etag string) (string, string, bool) {
	switch {
	case e.Fault(FaultKupETagChurn):
		return fmt.Sprintf(`"%s-%d"`, strings.Trim(etag, `"`), kupChurn.Add(1)), time.Now().UTC().Format(http.TimeFormat), false
	case e.Fault(FaultKupStale):
		return etag, time.Now().Add(-72 * time.Hour).UTC().Format(http.TimeFormat), true
	}
	return etag, "", true
}

// kupDrop leaves vCenters or VMs out of a vm answer in any shape: the last
// vCenter (missing) and 9 in 10 VMs of every vCenter (thin).
func kupDrop(body []byte, missing, thin bool) []byte {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return body
	}
	items := kupItems(v, "vm")
	// The vCenter of each item: its vc/vcenter field (shapes b, c) or the
	// key it sits under (shape a).
	last := ""
	if m, ok := v.(map[string]any); ok {
		for k, x := range m {
			if _, ok := x.(map[string]any); ok && k > last && !kupHasMark(x) {
				last = k
			}
		}
	}
	for _, it := range items {
		for _, k := range []string{"vc", "vcenter"} {
			if s := kupStr(it[k]); s > last {
				last = s
			}
		}
	}
	drop := map[any]bool{}
	for i, it := range items {
		vc := kupStr(it["vc"]) + kupStr(it["vcenter"])
		if (missing && vc == last) || (thin && i%10 != 0) {
			drop[kupKey(it)] = true
		}
	}
	var walk func(x any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case map[string]any:
			if missing {
				delete(t, last)
			}
			for k, c := range t {
				if cm, ok := c.(map[string]any); ok && drop[kupKey(cm)] {
					delete(t, k)
					continue
				}
				t[k] = walk(c)
			}
			return t
		case []any:
			out := t[:0]
			for _, c := range t {
				if cm, ok := c.(map[string]any); ok && drop[kupKey(cm)] {
					continue
				}
				out = append(out, walk(c))
			}
			return out
		}
		return x
	}
	b, err := json.Marshal(walk(v))
	if err != nil {
		return body
	}
	return b
}

// kupKey identifies an item (its url is unique in the fake estate).
func kupKey(m map[string]any) any { return kupStr(m["url"]) }

func kupHasMark(x any) bool {
	m, _ := x.(map[string]any)
	_, ok := m["hostname"]
	return ok
}

var kupChurn atomic.Int64 // kup-etag-churn: a new ETag every answer

// kupGB reads a size as kupSize writes it ("1.65TB", "800.00 GB", bytes) in
// GB, two decimals.
func kupGB(v any) (float64, bool) {
	var b float64
	switch x := v.(type) {
	case float64:
		b = x
	case string:
		var n float64
		var unit string
		if _, err := fmt.Sscanf(strings.ReplaceAll(x, " ", ""), "%f%s", &n, &unit); err != nil {
			return 0, false
		}
		switch unit {
		case "TB":
			b = n * (1 << 40)
		case "GB":
			b = n * (1 << 30)
		default:
			return 0, false
		}
	default:
		return 0, false
	}
	return float64(int64(b/(1<<30)*100)) / 100, true
}
