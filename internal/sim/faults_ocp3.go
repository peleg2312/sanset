package sim

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
)

// Round 2 OpenShift modes (docs/simulation.md): whole clusters that cannot
// be read, API Priority and Fairness, the handle forms of the site's CSI
// drivers, Failed PVs, a Thanos that is down or answers partly.
const (
	// FaultOCPUnreachable: ocp-2 closes every connection without an answer.
	FaultOCPUnreachable = "ocp-unreachable"
	// FaultOCPTokenExpired: ocp-3 answers 401 to every list (expired token).
	FaultOCPTokenExpired = "ocp-token-expired"
	// FaultOCPRBAC: the last cluster answers 403 to storage classes, pods,
	// nodes and volume attachments (a role with PVs only).
	FaultOCPRBAC = "ocp-rbac"
	// FaultOCPAPF: every third list call of every cluster answers 429 with
	// Retry-After: 1 (API Priority and Fairness rejecting the request).
	FaultOCPAPF = "ocp-apf"
	// FaultOCPHandles: PV handles in the other forms the drivers write:
	// PowerMax SRDF Metro ("<array>:<remote>-<dev>:<dev>"), a renamed
	// PowerMax driver, a PowerMax array SANset does not read, PowerFlex
	// handles with no system id or with the system's name, Trident PVs
	// without protocol or internalName, and one NFS PV per cluster.
	FaultOCPHandles = "ocp-handles"
	// FaultOCPFailed: every 50th PV (offset 25) is Failed, and every 50th
	// (offset 40) Available still naming its old claim.
	FaultOCPFailed = "ocp-failed"
	// FaultOCPThanosDown: ocp-1's Thanos answers 503.
	FaultOCPThanosDown = "ocp-thanos-down"
	// FaultOCPThanosPartial: every Thanos answers with a partial-response warning.
	FaultOCPThanosPartial = "ocp-thanos-partial"
)

func init() {
	FaultModes = append(FaultModes, FaultOCPUnreachable, FaultOCPTokenExpired, FaultOCPRBAC, FaultOCPAPF,
		FaultOCPHandles, FaultOCPFailed, FaultOCPThanosDown, FaultOCPThanosPartial)
}

// UnknownPowerMax is the array id ocp-handles gives some PVs: no Unisphere has it.
const UnknownPowerMax = "000199990000"

var ocpAPFCalls atomic.Int64

// ocpClusterFault answers a whole-cluster fault for any OpenShift call but
// /version (which answers without a token on a real cluster): true when it
// answered.
func (e *Estate) ocpClusterFault(w http.ResponseWriter, r *http.Request, idx int) bool {
	n := max(e.Scale.OCPClusters, 1)
	status := func(code int, reason, msg string) bool {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":%q,"reason":%q,"code":%d}`, msg, reason, code)
		return true
	}
	switch {
	case e.Fault(FaultOCPUnreachable) && idx == 1%n:
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
				return true
			}
		}
		panic(http.ErrAbortHandler) // HTTP/2: the stream is reset, no answer
	case r.URL.Path == "/version":
		return false
	case e.Fault(FaultOCPTokenExpired) && idx == 2%n:
		return status(http.StatusUnauthorized, "Unauthorized", "Unauthorized")
	case e.Fault(FaultOCPRBAC) && idx == n-1 && (r.URL.Path == "/apis/storage.k8s.io/v1/storageclasses" || r.URL.Path == "/api/v1/pods" ||
		r.URL.Path == "/api/v1/nodes" || r.URL.Path == "/apis/storage.k8s.io/v1/volumeattachments"):
		res := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		return status(http.StatusForbidden, "Forbidden", fmt.Sprintf(`%s is forbidden: User "system:serviceaccount:sanset:sanset-reader" cannot list resource "%s" at the cluster scope`, res, res))
	case e.Fault(FaultOCPAPF) && r.URL.Path != "/api/v1/query" && ocpAPFCalls.Add(1)%3 == 0:
		w.Header().Set("Retry-After", "1")
		return status(http.StatusTooManyRequests, "TooManyRequests", "Too many requests, please try again later.")
	}
	return false
}

// ocpHandleFault rewrites PV p's CSI part for ocp-handles / ocp-failed.
func (e *Estate) ocpHandleFault(idx, p int, m map[string]any) {
	spec, _ := m["spec"].(map[string]any)
	csi, _ := spec["csi"].(map[string]any)
	if e.Fault(FaultOCPFailed) {
		st, _ := m["status"].(map[string]any)
		switch p % 50 {
		case 25:
			st["phase"] = "Failed"
		case 40:
			st["phase"] = "Available"
		}
	}
	if !e.Fault(FaultOCPHandles) || csi == nil {
		return
	}
	h, _ := csi["volumeHandle"].(string)
	attrs, _ := csi["volumeAttributes"].(map[string]string)
	switch {
	case p == 6:
		csi["driver"], csi["volumeHandle"] = "nfs.csi.k8s.io", fmt.Sprintf("nas01#/export/ocp%d#pv6", idx)
	case ocpBackend(p) == "pmax" && len(h) > 19:
		arr, dev := h[len(h)-18:len(h)-6], h[len(h)-5:]
		base := h[:len(h)-19]
		switch p % 11 {
		case 1: // SRDF Metro: the remote side after a colon
			csi["volumeHandle"] = base + "-" + arr + ":" + UnknownPowerMax + "-" + dev + ":" + dev
		case 5:
			csi["driver"] = "csi-pmax-site.example.local"
		case 9:
			csi["volumeHandle"] = base + "-" + UnknownPowerMax + "-" + dev
		}
	case ocpBackend(p) == "pflex":
		sys, vol, _ := strings.Cut(h, "-")
		switch p % 12 {
		case 4:
			csi["volumeHandle"] = vol
		case 8:
			csi["volumeHandle"] = "pflex-site-" + sys[:4] + "-" + vol
		}
	case attrs != nil && attrs["protocol"] == "block":
		a := map[string]string{}
		for k, v := range attrs {
			a[k] = v
		}
		switch p % 20 {
		case 3:
			delete(a, "protocol")
		case 13:
			delete(a, "internalName")
		}
		csi["volumeAttributes"] = a
	}
}

// ocpStorageClasses is the cluster's storage class list.
func ocpStorageClasses() map[string]any {
	sc := func(name, prov string, params map[string]string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name}, "provisioner": prov, "parameters": params}
	}
	return map[string]any{"kind": "StorageClassList", "metadata": map[string]any{}, "items": []any{
		sc("sc-csi-power", "csi-powermax.dellemc.com", map[string]string{"SRP": "SRP_1"}),
		sc("sc-csi-vxfle", "csi-vxflexos.dellemc.com", map[string]string{"storagepool": "SP1"}),
		sc("ontap-san-nvme", "csi.trident.netapp.io", map[string]string{"backendType": "ontap-san", "sanType": "nvme"}),
		sc("ontap-nas", "csi.trident.netapp.io", map[string]string{"backendType": "ontap-nas"}),
		// VAST CSI: a 2.0 PV names nothing but its handle; the class holds the root export.
		sc("vast-nfs", "csi.vastdata.com", map[string]string{"root_export": "/k8s", "vip_pool_name": "vippool-1"}),
		sc("vast-block", "block.csi.vastdata.com", map[string]string{"subsystem": "ss", "vip_pool_name": "vippool-blk"}),
	}}
}

// ocpThanosFault3 answers or rewrites a Thanos query: 503 for
// ocp-thanos-down; a writer that adds a partial-response warning for
// ocp-thanos-partial. done: it answered.
func (e *Estate) ocpThanosFault3(w http.ResponseWriter, idx int) (http.ResponseWriter, bool) {
	if e.Fault(FaultOCPThanosDown) && idx == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"status":"error","errorType":"unavailable","error":"no store matched"}`)
		return w, true
	}
	if e.Fault(FaultOCPThanosPartial) {
		return &warnWriter{ResponseWriter: w}, false
	}
	return w, false
}

// warnWriter puts a Thanos partial-response warning in a JSON answer.
type warnWriter struct {
	http.ResponseWriter
	done bool
}

func (w *warnWriter) Write(b []byte) (int, error) {
	if !w.done && bytes.HasPrefix(b, []byte("{")) {
		w.done = true
		n := len(b)
		_, err := w.ResponseWriter.Write(append([]byte(`{"warnings":["receive-0: rpc error: code = Unavailable desc = store unavailable"],`), b[1:]...))
		return n, err
	}
	return w.ResponseWriter.Write(b)
}
