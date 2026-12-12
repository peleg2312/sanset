package sim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PFIsGen2 says whether PowerFlex system idx answers like 5.x (PFGen2).
func (e *Estate) PFIsGen2(idx int) bool {
	switch e.PFGen2 {
	case "all":
		return true
	case "some":
		return idx%3 == 2
	}
	return false
}

// powerFlex5 serves system idx like a PowerFlex 5.x (Gen2) gateway: the same
// /api/types inventory with genType "EC", storage nodes instead of SDSs, disks
// in a device group, pools with spHealthState, NVMe/TCP hosts next to SDCs,
// querySelectedStatistics refused for EC objects, numbers from
// POST /dtapi/rest/v1/metrics/query. Same volumes, ids and load as Gen1.
func (e *Estate) powerFlex5(idx int, sysID, pool string, vols []pfVol, unmapped map[string]bool) http.Handler {
	const group = "39a898be00000001"
	nodeID := func(s int) string { return fmt.Sprintf("5n0d%04x%08x", idx, s) }
	nvmeID := func(h int) string { return fmt.Sprintf("nvme%04x%08x", idx, h) }
	mux := http.NewServeMux()
	mux.HandleFunc("POST /rest/auth/login", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"access_token": "sim-token"})
	})
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, "5.0") })
	mux.HandleFunc("GET /api/types/System/instances", func(w http.ResponseWriter, r *http.Request) {
		if plain := e.pf5PlainSystem(idx, sysID); plain != nil {
			writeJSON(w, plain)
			return
		}
		v := "DellEMC PowerFlex Version: R5_0.0.1"
		writeJSON(w, []any{map[string]any{"id": sysID, "name": e.pfSystemName(idx), "systemVersionName": v, "genType": "EC",
			"mdmCluster": map[string]any{"master": map[string]any{"versionInfo": "R5_0.0.1"}}}})
	})
	mux.HandleFunc("GET /api/types/StoragePool/instances", func(w http.ResponseWriter, r *http.Request) {
		st := "Protected"
		if e.rebuilding(idx) {
			st = "Degraded"
		}
		raw := pflexRawKb / 1024 / 1024
		writeJSON(w, []any{map[string]any{"id": pool, "name": "SP-SSD-1", "protectionDomainId": "pd01", "sparePercentage": pflexSparePct,
			"deviceGroupId": group, "protectionScheme": "TwoPlusTwo", "spHealthState": st, "genType": "EC",
			"rawSizeGB": raw, "physicalSizeGB": raw * (100 - pflexSparePct) / 100 / 2}})
	})
	mux.HandleFunc("GET /api/types/ProtectionDomain/instances", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "pd01", "name": "PD1", "protectionDomainState": "Active", "genType": "EC"}})
	})
	mux.HandleFunc("GET /api/types/Volume/instances", func(w http.ResponseWriter, r *http.Request) {
		if idx == 0 && e.Fault(FaultEmptyList) {
			writeJSON(w, []any{})
			return
		}
		var list []any
		for n, v := range vols {
			if e.pfDeleted(v.id) { // -fault pflex-delete
				continue
			}
			var maps []any
			if !unmapped[v.id] {
				maps = []any{map[string]any{"sdcId": fmt.Sprintf("sdc%04x%08x", idx, n%40), "sdcIp": fmt.Sprintf("10.2.%d.%d", idx, n%40+1), "hostType": "SdcHost"}}
				maps = append(maps, e.pfESXiMaps(idx, n, "SdcHost")...)
				e.pfAddLimit(idx, n, maps)
				if n%10 == 5 { // also reached over NVMe/TCP
					maps = append(maps, map[string]any{"sdcId": nvmeID(n % 4), "hostType": "NVMeHost"})
				}
			}
			m := map[string]any{"id": v.id, "name": v.name, "sizeInKb": 104857600, "storagePoolId": pool, "volumeType": "ThinProvisioned",
				"genType": "EC", "mappedSdcInfo": maps}
			if v.ancestor != "" {
				m["volumeType"], m["ancestorVolumeId"] = "Snapshot", v.ancestor
			}
			list = append(list, m)
		}
		writeJSON(w, list)
	})
	mux.HandleFunc("GET /api/types/Sdc/instances", func(w http.ResponseWriter, r *http.Request) {
		var list []any
		for s := 0; s < 40; s++ {
			list = append(list, map[string]any{"id": fmt.Sprintf("sdc%04x%08x", idx, s), "name": fmt.Sprintf("lnx%02d%02d", idx, s), "sdcIp": fmt.Sprintf("10.2.%d.%d", idx, s+1),
				"osType": "Linux", "mdmConnectionState": "Connected", "hostType": "SdcHost"})
		}
		list = append(list, e.pfESXiSDCs(idx)...)
		for h := 0; h < 4; h++ {
			list = append(list, map[string]any{"id": nvmeID(h), "name": fmt.Sprintf("nvme%02d%02d", idx, h), "hostType": "NVMeHost",
				"nqn": fmt.Sprintf("nqn.2014-08.org.nvmexpress:uuid:sim-%04x-%04x", idx, h)})
		}
		writeJSON(w, list)
	})
	// 8 storage nodes with 6 disks each, all in the one device group.
	mux.HandleFunc("GET /api/types/Node/instances", func(w http.ResponseWriter, r *http.Request) {
		var list []any
		for s := 0; s < 8; s++ {
			list = append(list, map[string]any{"id": nodeID(s), "name": fmt.Sprintf("sn-%02d-%02d", idx+1, s+1), "protectionDomainId": "pd01"})
		}
		writeJSON(w, list)
	})
	mux.HandleFunc("GET /api/types/Device/instances", func(w http.ResponseWriter, r *http.Request) {
		var list []any
		for s := 0; s < 8; s++ {
			for d := 0; d < 6; d++ {
				list = append(list, map[string]any{"id": fmt.Sprintf("dev%04x%04x%04x", idx, s, d), "name": fmt.Sprintf("/dev/nvme%dn1", d),
					"nodeId": nodeID(s), "deviceGroupId": group, "maxCapacityInKb": pflexRawKb / 48})
			}
		}
		writeJSON(w, list)
	})
	ec := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"message": "Object of type Volume with id " + vols[0].id + " has GenType EC, which is not supported by this API", "httpStatusCode": 400, "errorCode": 0})
	}
	mux.HandleFunc("POST /api/instances/querySelectedStatistics", ec)
	mux.HandleFunc("POST /api/types/{type}/instances/action/querySelectedStatistics", ec)
	mux.HandleFunc("POST /dtapi/rest/v1/metrics/query", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Type    string   `json:"resource_type"`
			IDs     []string `json:"ids"`
			Metrics []string `json:"metrics"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Type == "" {
			http.Error(w, `{"message":"bad request"}`, http.StatusBadRequest)
			return
		}
		if q.Type == "volume" && e.pfRefuseGone(w, idx, q.IDs, true) {
			return
		}
		if e.pf5Strict(w, q.Type, &q.Metrics) {
			return
		}
		now := time.Now().UTC().Truncate(20 * time.Second)
		reb := e.rebuilding(idx)
		type metric struct {
			Name   string `json:"name"`
			Values []any  `json:"values"`
		}
		type res struct {
			ID      string   `json:"id"`
			Metrics []metric `json:"metrics"`
		}
		rs := make([]res, 0, len(q.IDs))
		for _, id := range q.IDs {
			x := res{ID: id, Metrics: []metric{}}
			for _, m := range q.Metrics {
				v, ok := pf5Value(idx, q.Type, id, m, now.Unix()/60, reb, unmapped[id])
				if q.Type == "volume" && (m == "host_read_iops" || m == "host_write_iops") {
					if f, isF := v.(float64); isF {
						v = e.pfCoolIOPS(idx, id, f)
					}
				}
				if lim, hot := e.PFQoSHot(idx, id); hot && q.Type == "volume" && (m == "host_read_iops" || m == "host_write_iops") {
					v = pfQoSHotIOPS(lim)
				}
				if ok {
					x.Metrics = append(x.Metrics, metric{m, []any{v}})
				}
			}
			rs = append(rs, x)
		}
		if odd := e.pf5Nulls(q.Type, now, rs); odd != nil {
			writeJSON(w, odd)
			return
		}
		writeJSON(w, map[string]any{"format": "ID_TIMESTAMP_METRIC", "resource_type": q.Type,
			"timestamps": []string{now.Format(time.RFC3339)}, "resources": rs})
	})
	return mux
}

// pf5Value is one metric value, the same load as the Gen1 sim (iops 200 to
// 1000, 8 to 408 µs, slow while rebuilding). Capacity in bytes, bandwidth
// KB/s, latency µs (the units SANset assumes for 5.x).
func pf5Value(idx int, typ, id, m string, minute int64, reb, unmapped bool) (any, bool) {
	switch typ {
	case "volume":
		iops := func(dir string) float64 {
			if unmapped {
				return 0
			}
			return (1000 + 4000*noise(id+"userData"+dir+"Bwc", minute)) / 5
		}
		lat := func(dir string) float64 {
			if reb {
				return 3000 + 6000*noise(id+"userDataSdc"+dir+"Latency", minute)
			}
			return 8 + 400*noise(id, 0)
		}
		switch m {
		case "host_read_iops":
			return iops("Read"), true
		case "host_write_iops":
			return iops("Write"), true
		case "host_read_bandwidth":
			return iops("Read") * 16, true
		case "host_write_bandwidth":
			return iops("Write") * 32, true
		case "avg_host_read_latency":
			return lat("Read"), true
		case "avg_host_write_latency":
			return fmt.Sprintf("%.1f", lat("Write")), true // some answers carry strings
		case "logical_used", "logical_provisioned":
			return 104857600 * 1024 * (10 + int64(fnvIdx(id, 61))) / 100, true
		}
	case "storage_pool":
		kb := func(p string) float64 { v, _ := pflexPoolKb(idx, id, p); return float64(v) * 1024 }
		switch m {
		case "physical_used":
			return kb("netCapacityInUseInKb"), true
		case "physical_free":
			return kb("netUnusedCapacityInKb"), true
		case "physical_total":
			return kb("netCapacityInUseInKb") + kb("netUnusedCapacityInKb"), true
		case "raw_used":
			return kb("capacityInUseInKb"), true
		case "logical_used":
			return kb("netCapacityInUseInKb") * 1.6, true
		case "host_read_iops", "host_write_iops":
			return 40000 + 80000*noise(id+m, minute), true
		case "rebuild_bandwidth":
			if reb {
				return 500000 + 500000*noise(id+m, minute), true
			}
			return 0, true
		case "rebalance_bandwidth":
			return 0, true
		}
	case "storage_node":
		if strings.HasPrefix(m, "avg_device_") && strings.HasSuffix(m, "_latency") {
			if reb {
				return 3000 + 6000*noise(id+m, minute), true
			}
			return 150 + 300*noise(id+m, minute), true
		}
	}
	return nil, false
}
