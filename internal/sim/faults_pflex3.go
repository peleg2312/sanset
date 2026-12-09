package sim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// PowerFlex fault modes, third round: shapes and answers from Dell's own
// clients (goscaleio types/v1, csi-vxflexos, PyPowerFlex; docs/vendor/powerflex.md).
const (
	// FaultPFMapAll: pflex-01 volume 10 is mapped to every SDC the old
	// ScaleIO way (mappingToAllSdcsEnabled true) with mappedSdcInfo null.
	FaultPFMapAll = "pflex-map-all"
	// FaultPFGen2PlainSystem: 5.x systems send the System object as
	// goscaleio's types show it: no genType, no mdmCluster, and a version
	// string SANset cannot read. genType "EC" is only on pools, protection
	// domains and volumes (csi-vxflexos decides Gen2 from those).
	FaultPFGen2PlainSystem = "pflex-gen2-plain-system"
	// FaultPFErrorDetails: with pflex-delete, a 4.x gateway refuses a call
	// naming a deleted volume with "Error with details" and only the MDM
	// code VOL_NOT_FOUND (goscaleio types/v1 Error.ErrorDetails).
	FaultPFErrorDetails = "pflex-error-details"
	// FaultPFGen2StrictMetrics: 5.x /dtapi refuses (400) a query naming a
	// metric the resource type does not have. Pools only know the names Dell's
	// clients use; raw_used is not one. Without a metric list every metric of
	// the type comes back (the form goscaleio GetMetrics uses).
	FaultPFGen2StrictMetrics = "pflex-gen2-strict-metrics"
)

func init() {
	FaultModes = append(FaultModes, FaultPFMapAll, FaultPFGen2PlainSystem, FaultPFErrorDetails, FaultPFGen2StrictMetrics)
}

// pfMapAllVolume is the volume index pflex-map-all maps to all SDCs: a
// tenth volume, so mapped to nothing otherwise.
const pfMapAllVolume = 10

// pfOddVolume3 changes one Gen1 volume object (pflex-map-all); n is its index.
func (e *Estate) pfOddVolume3(idx, n int, m map[string]any) {
	if idx == 0 && n == pfMapAllVolume && e.Fault(FaultPFMapAll) {
		m["mappingToAllSdcsEnabled"] = true
		m["mappedSdcInfo"] = nil
	}
}

// pf5PlainSystem is the 5.x System list under pflex-gen2-plain-system; nil when off.
func (e *Estate) pf5PlainSystem(idx int, sysID string) []any {
	if !e.Fault(FaultPFGen2PlainSystem) {
		return nil
	}
	return []any{map[string]any{"id": sysID, "name": fmt.Sprintf("pflex-%02d", idx+1), "systemVersionName": "PowerFlex", "mdmMode": "FiveNodes"}}
}

// pfDetailsGone answers a refused deleted-volume call as "Error with
// details" (pflex-error-details) and reports true; false when off.
func (e *Estate) pfDetailsGone(w http.ResponseWriter) bool {
	if !e.Fault(FaultPFErrorDetails) {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	json.NewEncoder(w).Encode(map[string]any{"message": "Error with details", "httpStatusCode": 500, "errorCode": 0,
		"details": []any{map[string]any{"error": "VOL_NOT_FOUND", "rc": 65, "errorMessage": ""}}})
	return true
}

// pf5Metrics are the metric names each 5.x resource type has in Dell's own
// clients (PyPowerFlex VolumeConstantsGen2 and StorageNodeConstants, trimmed
// to what the sim serves; csi-vxflexos for pools), plus the pool names the
// sim always served.
var pf5Metrics = map[string][]string{
	"volume": {"host_read_iops", "host_write_iops", "host_read_bandwidth", "host_write_bandwidth",
		"avg_host_read_latency", "avg_host_write_latency", "logical_used", "logical_provisioned"},
	"storage_pool": {"physical_total", "physical_used", "physical_free", "raw_used", "logical_used",
		"host_read_iops", "host_write_iops", "rebuild_bandwidth", "rebalance_bandwidth"},
	"storage_node": {"avg_device_read_latency", "avg_device_write_latency"},
}

// pf5Strict fills in every metric of the type when none is named (always),
// and under pflex-gen2-strict-metrics refuses a pool query naming one Dell's
// clients do not use. It reports true when it answered.
func (e *Estate) pf5Strict(w http.ResponseWriter, typ string, names *[]string) bool {
	known := pf5Metrics[typ]
	strict := e.Fault(FaultPFGen2StrictMetrics)
	if strict && typ == "storage_pool" {
		known = []string{"physical_total", "physical_used", "physical_free", "logical_used"}
	}
	if len(*names) == 0 {
		*names = known
		return false
	}
	if !strict {
		return false
	}
	var bad []string
	for _, n := range *names {
		if !slices.Contains(known, n) {
			bad = append(bad, n)
		}
	}
	if len(bad) == 0 {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]any{"message": "Invalid metric name(s) for resource type " + typ + ": " + strings.Join(bad, ", "),
		"httpStatusCode": 400, "errorCode": 0})
	return true
}
