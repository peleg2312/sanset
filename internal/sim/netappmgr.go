package sim

import (
	"fmt"
	"net/http"
	"strings"
)

// Fakes of the two NetApp managers SANset can read instead of each cluster
// (docs/vendor/aiqum.md, docs/vendor/netapp-console.md), over the same
// estate as the Harvest exporters and the ONTAP REST fakes.

// AIQUM is a fake Active IQ Unified Manager managing every ONTAP cluster of
// the estate: its cluster list, the API gateway list, and the gateway
// (/api/gateways/<cluster uuid>/<ONTAP path>) passing each GET to that
// cluster's ONTAP REST fake, so a read through it equals a direct read.
// noGateway: the API gateway feature is off (the gateway answers 404).
func (e *Estate) AIQUM(clusters int, noGateway bool) http.Handler {
	fakes := map[string]http.Handler{}
	type cl struct{ name, uuid string }
	var list []cl
	for i := 0; i < clusters; i++ {
		n := ONTAPName(i)
		u := simUUID("ontap/" + n)
		list = append(list, cl{n, u})
		fakes[u] = e.ONTAPRest(i)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, `{"error":{"message":"not authorized","code":"6"}}`, http.StatusUnauthorized)
			return
		}
		p := r.URL.Path
		switch {
		case p == "/api/datacenter/cluster/clusters":
			recs := []any{}
			for i, c := range list {
				recs = append(recs, map[string]any{"key": fmt.Sprintf("%s:type=cluster,uuid=%s", c.uuid, c.uuid), "name": c.name, "uuid": c.uuid,
					"version": map[string]any{"full": "NetApp Release 9.14.1: sim", "generation": 9, "major": 14, "minor": 1}, "management_ip": fmt.Sprintf("10.9.0.%d", i+1)})
			}
			if r.URL.Query().Get("max_records") == "1" && len(recs) > 1 {
				recs = recs[:1]
			}
			writeJSON(w, map[string]any{"records": recs, "num_records": len(recs)})
		case p == "/api/gateways" && !noGateway:
			recs := []any{}
			for _, c := range list {
				recs = append(recs, map[string]any{"uuid": c.uuid, "cluster": map[string]any{"uuid": c.uuid, "name": c.name}})
			}
			writeJSON(w, map[string]any{"records": recs, "num_records": len(recs)})
		case strings.HasPrefix(p, "/api/gateways/") && !noGateway:
			rest := strings.TrimPrefix(p, "/api/gateways/")
			uuid, path, _ := strings.Cut(rest, "/")
			f := fakes[uuid]
			if f == nil {
				http.Error(w, `{"error":{"message":"cluster not found","code":"404"}}`, http.StatusNotFound)
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/api/" + path
			f.ServeHTTP(w, r2)
		default:
			http.Error(w, `{"error":{"message":"API not found","code":"3"}}`, http.StatusNotFound)
		}
	})
}

// Console is a fake NetApp Console agent (private mode) that knows every
// ONTAP cluster of the estate as an on-premises working environment and
// lists their volumes. The volume list needs the agent id (x-agent-id) the
// about page gives.
func (e *Estate) Console(clusters int) http.Handler {
	const agent = "simAgentClients"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/occm/api/occm/system/about":
			writeJSON(w, map[string]any{"version": "3.9.50", "occmId": agent, "environment": "private"})
		case "/occm/api/onprem/working-environments":
			out := []any{}
			for i := 0; i < clusters; i++ {
				n := ONTAPName(i)
				out = append(out, map[string]any{"publicId": "OnPrem-" + n, "name": n, "workingEnvironmentType": "ON_PREM",
					"ontapClusterProperties": map[string]any{"clusterName": n, "ontapVersion": "9.14.1"}})
			}
			writeJSON(w, out)
		case "/occm/api/onprem/volumes":
			if r.Header.Get("x-agent-id") != agent {
				http.Error(w, `{"message":"x-agent-id is missing or unknown"}`, http.StatusBadRequest)
				return
			}
			id := strings.TrimPrefix(r.URL.Query().Get("workingEnvironmentId"), "OnPrem-")
			idx := -1
			for i := 0; i < clusters; i++ {
				if ONTAPName(i) == id {
					idx = i
				}
			}
			if idx < 0 {
				http.Error(w, `{"message":"working environment not found"}`, http.StatusNotFound)
				return
			}
			gb := func(b int64) map[string]any { return map[string]any{"size": float64(b) / float64(sGiB), "unit": "GB"} }
			out := []any{}
			for _, v := range e.ONTAPVolumes(idx) {
				used := v.SnapUsed
				for _, l := range v.LUNs {
					used += l.Used
				}
				out = append(out, map[string]any{"name": v.Name, "svmName": v.SVM, "size": gb(v.Size), "usedSize": gb(used),
					"snapshotsUsedSize": gb(v.SnapUsed), "maxGrowSize": gb(v.Max), "aggregateName": v.Aggr, "state": "online",
					"volumeType": v.Type, "autoSizeMode": v.AutosizeMode, "isFlexGroupVolume": false})
			}
			writeJSON(w, out)
		default:
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		}
	})
}
