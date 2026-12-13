package sim

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Counters count what each fake served, to compare with what SANset stored.
type Counters struct {
	Calls, Bytes atomic.Int64
}

func (c *Counters) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.Calls.Add(1)
		cw := &countW{ResponseWriter: w, n: &c.Bytes}
		h.ServeHTTP(cw, r)
	})
}

type countW struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c *countW) Write(b []byte) (int, error) {
	c.n.Add(int64(len(b)))
	return c.ResponseWriter.Write(b)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// noise is a stable pseudo-random number in [0,1) for a key and time.
func noise(key string, t int64) float64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s/%d", key, t)
	return float64(h.Sum64()%1_000_000) / 1_000_000
}

const step = 5 * time.Minute

// sgHotRT is a hot storage group's response time (ms) for the interval
// ending at unix second t: its devices (the Volume rows) spread around it.
func sgHotRT(sg string, t int64) float64 { return (0.3 + 0.5*noise(sg, t)) * 15 }

// ---------------------------------------------------------------- Aria

// Aria serves VMs of the vCenters assigned to instance idx. Resources carry
// UUID identifiers and resourceIdentifiers like Aria's: a VM its
// VMEntityVCID (the vCenter's instance UUID) and VMEntityObjectID (moref);
// each vCenter adapter instance its VMEntityVCID and VCURL
// (https://vcNN.corp.local/sdk, matched to the kuparashit name vcNN by its
// first DNS label).
func (e *Estate) ariaBase(idx int) http.Handler {
	var vms []*VM
	var morefs []int
	vcs := map[string]bool{}
	for i, v := range e.VMs {
		n, _ := strconv.Atoi(strings.TrimPrefix(v.VC, "vc"))
		if n%e.Scale.Arias == idx {
			vms = append(vms, v)
			morefs = append(morefs, 1000+i)
			vcs[v.VC] = true
		}
	}
	vms, morefs = e.ariaGhost(vms, morefs)
	vms, morefs = e.ariaNotExisting(vms, morefs)
	vms, morefs = e.ariaGoneVMs(vms, morefs)
	quiet := e.ariaQuiet(vms)
	var adapters []string
	for vc := range vcs {
		adapters = append(adapters, vc)
	}
	sort.Strings(adapters)
	hot := e.hotVMs()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /suite-api/api/auth/token/acquire", func(w http.ResponseWriter, r *http.Request) {
		if e.ariaRefuseLogin(w, idx) {
			return
		}
		tok := e.ariaLogin(idx)
		writeJSON(w, map[string]any{"token": tok, "validity": time.Now().Add(6 * time.Hour).UnixMilli()})
	})
	mux.HandleFunc("POST /suite-api/api/auth/token/release", func(w http.ResponseWriter, r *http.Request) {})
	ident := func(kind, value string) map[string]any {
		return map[string]any{"identifierType": map[string]any{"name": kind, "dataType": "STRING", "isPartOfUniqueness": kind != "VMEntityName"}, "value": value}
	}
	listH := func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("pageSize"))
		if size <= 0 {
			size = 1000
		}
		size = e.ariaPageSize(size)
		if q.Get("resourceKind") == "HostSystem" { // ESXi hosts (faults_aria_hosts.go)
			e.ariaHostList(w, idx, page, size, ident)
			return
		}
		var list []any
		total := len(vms)
		if q.Get("resourceKind") == "VMwareAdapter Instance" {
			total = len(adapters)
			for i := page * size; i < min(total, (page+1)*size); i++ {
				vc := adapters[i]
				item := map[string]any{"identifier": simUUID("adapter/" + vc),
					"resourceKey": map[string]any{"name": "vCenter Adapter - " + vc, "adapterKindKey": "VMWARE", "resourceKindKey": "VMwareAdapter Instance",
						"resourceIdentifiers": []any{ident("AUTODISCOVERY", "true"), ident("VCURL", "https://"+vc+".corp.local/sdk"), ident("VMEntityVCID", VCID(vc))}}}
				e.ariaAdapterStatus(idx, item)
				list = append(list, item)
			}
		} else {
			for i := page * size; i < min(total, (page+1)*size); i++ {
				v := vms[i]
				item := map[string]any{"identifier": AriaID(v),
					"resourceKey": map[string]any{"name": v.Name, "adapterKindKey": "VMWARE", "resourceKindKey": "VirtualMachine",
						"resourceIdentifiers": []any{ident("VMEntityName", v.Name), ident("VMEntityObjectID", fmt.Sprintf("vm-%d", morefs[i])), ident("VMEntityVCID", e.ariaVCIDOf(i, v))}}}
				e.ariaVMStatus(i, v, item)
				e.ariaStates(item, v)
				list = append(list, item)
			}
		}
		if e.ariaListNoTotal(w, r, list) {
			return
		}
		writeJSON(w, map[string]any{"pageInfo": map[string]any{"totalCount": total, "page": page, "pageSize": size}, "resourceList": list})
	}
	mux.HandleFunc("GET /suite-api/api/resources", func(w http.ResponseWriter, r *http.Request) {
		if e.ariaListGetRefused(w, r) {
			return
		}
		listH(w, r)
	})
	mux.HandleFunc("POST /suite-api/api/resources/query", func(w http.ResponseWriter, r *http.Request) {
		e.ariaListPost(w, r, listH)
	})
	mux.HandleFunc("GET /suite-api/api/versions/current", e.ariaVersion)
	mux.HandleFunc("GET /suite-api/api/resources/{id}/statkeys", e.ariaStatKeys)
	mux.HandleFunc("GET /suite-api/api/resources/{id}/properties", e.ariaHostProperties)
	mux.HandleFunc("POST /suite-api/api/resources/properties/latest/query", e.ariaHostPropsLatest)
	mux.HandleFunc("POST /suite-api/api/resources/stats/query", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ResourceID []string `json:"resourceId"`
			StatKey    []string `json:"statKey"`
			Begin, End int64
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if e.ariaRefuse(w, idx, q.ResourceID) {
			return
		}
		// Aria publishes a 5-minute point about a minute after it closes.
		last := time.Now().Add(-time.Minute).Truncate(step)
		var values []any
		for _, id := range q.ResourceID {
			if e.ariaHostStats(id, q.StatKey, q.Begin, q.End, last, &values) { // ESXi hosts
				continue
			}
			if e.ariaNoStats(id) {
				continue
			}
			var stats []any
			if e.ariaNoData(idx, quiet, id) {
				values = append(values, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": []any{}}})
				continue
			}
			for _, k := range q.StatKey {
				if e.ariaKeyUnknown(k) || !e.ariaAggregateKey(k) {
					continue
				}
				if !e.ariaPeakAnswer(k) {
					continue
				}
				var ts []int64
				var data []float64
				for t := time.UnixMilli(q.Begin).Truncate(step).Add(step); !t.After(time.UnixMilli(q.End)) && !t.After(last); t = t.Add(step) {
					base := 0.6 + 2*noise(id+k, t.Unix())
					if k == "cpu|usage_average" { // percent of the VM's vCPUs
						base = 4 + 30*noise(id+"cpu", 0) + 20*noise(id+k, t.Unix())
					} else if hot[id] && k != "cpu|readyPct" { // slow storage, not a CPU wait
						base *= 12
					}
					if strings.Contains(k, "peak") {
						base *= 3
					}
					ts, data = append(ts, t.UnixMilli()), append(data, math.Round(base*100)/100)
				}
				stats = append(stats, map[string]any{"statKey": map[string]string{"key": k}, "timestamps": ts, "data": data})
			}
			values = append(values, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": stats}})
		}
		values = e.ariaOddValues(values)
		writeJSON(w, map[string]any{"values": values})
	})
	return mux
}

// VCID is vCenter vc's instance UUID (Aria's VMEntityVCID).
func VCID(vc string) string { return simUUID("vcenter/" + vc) }

// AriaID is a VM's Aria resource id.
func AriaID(v *VM) string { return simUUID("vm/" + v.VC + "/" + v.Name) }

// simUUID is a stable version-4-shaped UUID for a name.
func simUUID(name string) string {
	b := sha256.Sum256([]byte(name))
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// hotVMs are the Aria ids of the VMs that are slow: what is planted on their
// own path (pathFacts), and the slow side of each name clash; the healthy
// side of a clash is never hot.
func (e *Estate) hotVMs() map[string]bool {
	out := map[string]bool{}
	po := e.PeerOutlierHost()
	facts := e.pathFacts()
	elh := e.esxLogHotVMs() // ESXi log faults (faults_esxlog.go)
	for i, v := range e.VMs {
		// Slow when its own storage is: a hot group, a rebuilding PowerFlex
		// system, a hot ONTAP aggregate; or its host's HBA port is slow
		// drain; or it is on the peer-outlier host. A VM on other storage
		// in a cluster with a hot group is not slow (docs/simulation.md).
		f := facts[i]
		hot := f.hotSG || f.pfReb || f.naHot || f.drain || f.vastSlow || v.Host == po
		hot = hot || elh[v.VC+"/"+v.Name]
		if slow, ok := e.Clash[v.VC+"/"+v.Name]; ok {
			hot = slow
		}
		if hot {
			out[AriaID(v)] = true
		}
	}
	return out
}

// PeerOutlierHost is the planted peer outlier (docs/outliers.md): every VM
// on it is slow in Aria while its storage group is not hot and the other
// hosts of its cluster are fine, so the latency is the host's, not the
// array's. The second host of the first cluster whose group is cool; "" when
// clusters have fewer than 4 hosts.
func (e *Estate) PeerOutlierHost() string {
	if e.Scale.HostsPerCluster < 4 {
		return ""
	}
	for i, h := range e.Hosts {
		if i%e.Scale.HostsPerCluster == 1 && !e.HotSGs[h.Array]["SG_"+h.Cluster] {
			return h.Name
		}
	}
	return ""
}

// ---------------------------------------------------------------- Unisphere

// Unisphere serves the arrays assigned to server idx (array i -> server i % n).
func (e *Estate) unisphereBase(idx int) http.Handler {
	var arrays []int
	for a := range e.ArrayIDs {
		if a%e.Scale.Unispheres == idx {
			arrays = append(arrays, a)
		}
	}
	byID := map[string]int{}
	for _, a := range arrays {
		byID[e.ArrayIDs[a]] = a
	}
	remote := ""
	for _, id := range e.ArrayIDs {
		if _, ok := byID[id]; !ok {
			remote = id
			break
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /univmax/restapi/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"version": "T10.1.0.468", "api_version": "101", "supported_api_versions": []string{"101", "100"}})
	})
	mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix", func(w http.ResponseWriter, r *http.Request) {
		var ids []string
		for _, a := range arrays {
			ids = append(ids, e.ArrayIDs[a])
		}
		// Like a real Unisphere, the list also holds an SRDF partner array
		// that another Unisphere manages (local: false below).
		if remote != "" {
			ids = append(ids, remote)
		}
		writeJSON(w, map[string]any{"symmetrixId": ids})
	})
	mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, ok := byID[id]; !ok && id != remote {
			http.NotFound(w, r)
			return
		}
		// Mixed microcode, for the advisories page: PowerMaxOS 10 on most, 5978 on one in four.
		model, ucode := "PowerMax_8500", "6079.225.0"
		if a, ok := byID[id]; ok && a%4 == 3 {
			model, ucode = "PowerMax_8000", "5978.711.711"
		} else if ok && a%6 == 0 {
			ucode = "6079.175.0"
		}
		writeJSON(w, map[string]any{"symmetrixId": id, "model": model, "ucode": ucode, "local": id != remote})
	})
	mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/{id}/srp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"srpId": []string{"SRP_1"}})
	})
	mux.HandleFunc("GET /univmax/restapi/101/sloprovisioning/symmetrix/{id}/srp/{srp}", func(w http.ResponseWriter, r *http.Request) {
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if e.uniSRPStrings(w, idx, a) {
			return
		}
		var used float64
		for _, d := range e.ByArray[a] {
			used += float64(d.SizeBytes)
		}
		tb := used / (1 << 40)
		if e.simSRPFullJSON(w, a, tb) { // the unisphere-srp-full fault (faults_arrays.go)
			return
		}
		writeJSON(w, map[string]any{"srpId": "SRP_1", "srp_capacity": map[string]any{"usable_used_tb": tb * 0.45, "usable_total_tb": tb * 0.8, "subscribed_total_tb": tb}})
	})
	// Per-device metrics: one device (on demand) or a range of device ids
	// (unisphere.device_metrics), at most 60 minutes. A ranged answer names
	// each row's device in volumeId (assumed; sanset probe checks it on site).
	mux.HandleFunc("POST /univmax/restapi/performance/Volume/metrics", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			SystemID, VolumeStartRange, VolumeEndRange string
			StartDate, EndDate                         int64
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.EndDate-q.StartDate > 3600000 {
			http.Error(w, `{"message":"Time range CANNOT be more than 60 minutes"}`, http.StatusBadRequest)
			return
		}
		a, ok := byID[q.SystemID]
		if !ok {
			http.Error(w, `{"message":"System not found"}`, http.StatusNotFound)
			return
		}
		lo, e1 := strconv.ParseUint(q.VolumeStartRange, 16, 64)
		hi, e2 := strconv.ParseUint(q.VolumeEndRange, 16, 64)
		single := q.VolumeStartRange == q.VolumeEndRange
		var devs []*Device
		for _, d := range e.ByArray[a] {
			if single {
				if d.ID == q.VolumeStartRange {
					devs = append(devs, d)
				}
				continue
			}
			if n, err := strconv.ParseUint(d.ID, 16, 64); err == nil && e1 == nil && e2 == nil && n >= lo && n <= hi && len(d.SGs) > 0 {
				devs = append(devs, d)
			}
		}
		if single && (len(devs) == 0 || len(devs[0].SGs) == 0) {
			http.Error(w, `{"message":"No performance data: the volume is not in a storage group with a masking view"}`, http.StatusBadRequest)
			return
		}
		res := []any{}
		for _, dev := range devs {
			hotSG := ""
			for _, sg := range dev.SGs {
				if hotSG == "" && e.HotSGs[a][sg] {
					hotSG = sg
				}
			}
			for t := q.StartDate - q.StartDate%300000 + 300000; t <= q.EndDate; t += 300000 {
				k := dev.NAA
				rt := 0.4 + 0.8*noise(k, t/300000)
				if hotSG != "" {
					// A slow group's devices are slow around the group's own
					// response time (the group's is their I/O-weighted mean),
					// within ±25 %: before, 7-19 ms drawn apart from the group's
					// 4.5-12 ms put a few devices at 2x their group in every
					// hot group, a "hot device" nothing planted.
					rt = sgHotRT(hotSG, t/1000) * (0.75 + 0.5*noise(k, t/300000))
				}
				row := map[string]any{"timestamp": t, "ResponseTime": rt, "ReadResponseTime": rt * 0.7, "WriteResponseTime": rt * 1.3,
					"IoRate": 50 + 400*noise(k+"io", t/300000), "HostMBs": 2 + 30*noise(k+"mb", t/300000)}
				row = e.pmaxDeepDevice(idx, arrays, a, dev, row) // unisphere-hot-device (faults_pmax_deep.go)
				if !single {
					row["volumeId"] = dev.ID
				}
				res = append(res, row)
			}
		}
		writeJSON(w, map[string]any{"expirationTime": q.EndDate, "count": len(res), "maxPageSize": len(res) + 1, "id": "sim",
			"resultList": map[string]any{"result": res, "from": 1, "to": len(res)}})
	})
	emptyArray, brokenArray := e.faultArray(idx, arrays, FaultEmptyList), e.faultArray(idx, arrays, FaultArrayBroken)
	mux.HandleFunc("GET /univmax/rest/v1/systems/{id}/volumes", func(w http.ResponseWriter, r *http.Request) {
		e.uniSlow(r, idx, arrays)
		if e.uniFaultAnswer(w, r, idx, arrays) {
			return
		}
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.PathValue("id") {
		case emptyArray:
			writeJSON(w, []any{})
			return
		case brokenArray:
			http.Error(w, `{"message":"internal error (sansim array-broken)"}`, http.StatusInternalServerError)
			return
		}
		sel := r.URL.Query().Get("select")
		var list []any
		for _, d := range e.ByArray[a] {
			if sel == "id" {
				list = append(list, map[string]any{"id": d.ID})
				continue
			}
			var sgs []any
			for _, sg := range d.SGs {
				sgs = append(sgs, map[string]string{"id": sg})
			}
			list = append(list, map[string]any{"id": d.ID, "wwn": strings.TrimPrefix(d.NAA, "naa."), "effective_wwn": strings.TrimPrefix(d.NAA, "naa."),
				"cap_gb": float64(d.SizeBytes) / (1 << 30), "allocated_percent": float64(5 + fnvIdx(d.NAA, 76)), "storage_groups": sgs})
			if g := e.NVMeTCP[d.NAA]; g != "" && e.Uni105(idx) { // 10.5: the NVMe namespace id (assumed attribute, docs/nvme-paths.md)
				list[len(list)-1].(map[string]any)["nguid"] = strings.ToUpper(g)
			}
		}
		e.uniStringSizes(idx, list)
		writeJSON(w, map[string]any{"count": len(list), "volumes": list})
	})
	mux.HandleFunc("GET /univmax/rest/v1/systems/{id}/ports", func(w http.ResponseWriter, r *http.Request) {
		if e.uniFaultAnswer(w, r, idx, arrays) {
			return
		}
		if e.uniPortsFault(w, r, idx, byID) { // faults_feports.go
			return
		}
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var list []any
		for p, wwpn := range e.FEPorts[a] {
			list = append(list, map[string]string{"id": fmt.Sprintf("FA-%dD:%d", p/2+1, p%2+4), "identifier": strings.ReplaceAll(wwpn, ":", "")})
		}
		writeJSON(w, list)
	})
	e.uniPortsClassicRoutes(mux, byID) // faults_feports.go
	sgGB := make([]map[string]float64, len(e.ByArray))
	for a, devs := range e.ByArray {
		sgGB[a] = map[string]float64{}
		for _, d := range devs {
			for _, sg := range d.SGs {
				sgGB[a][sg] += float64(d.SizeBytes) / (1 << 30)
			}
		}
	}
	mux.HandleFunc("GET /univmax/rest/v1/systems/{id}/storage-groups", func(w http.ResponseWriter, r *http.Request) {
		if e.uniFaultAnswer(w, r, idx, arrays) {
			return
		}
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		// The hourly id list also asks for each group's data reduction
		// (ransomware signal, docs/ransomware.md); one planted group per
		// estate turns unreducible an hour after start.
		dr := strings.Contains(r.URL.Query().Get("select"), "unreducible_data_gb")
		slo := strings.Contains(r.URL.Query().Get("select"), "service_level")
		var list []any
		for _, sg := range sortedKeys(e.SGs[a]) {
			if slo { // the hourly host I/O limit + service level select (unisphere/slo.go)
				list = append(list, map[string]any{"id": sg, "service_level": SimSGLevel(sg)})
				continue
			}
			if !dr {
				list = append(list, map[string]string{"id": sg})
				continue
			}
			gb := sgGB[a][sg]
			share, drr := e.SGUnreducible(a, sg, time.Now())
			list = append(list, map[string]any{"id": sg, "data_reduction_ratio": drr,
				"reducible_data_gb": gb * 0.6 * (1 - share), "unreducible_data_gb": gb * 0.6 * share})
		}
		list = e.uniSGGoneList(idx, arrays, a, list)
		writeJSON(w, list)
	})
	e.replicationRoutes(mux, byID)
	e.maskingRoutes(mux, byID)
	mux.HandleFunc("GET /univmax/rest/v1/systems/{id}/performance-categories/{cat}", func(w http.ResponseWriter, r *http.Request) {
		e.uniSlow(r, idx, arrays)
		if e.uniFaultAnswer(w, r, idx, arrays) {
			return
		}
		a, ok := byID[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		cat := r.PathValue("cat")
		var ids []string
		switch cat {
		case "StorageGroup":
			ids = sortedKeys(e.SGs[a])
		case "FEPort":
			for p := range e.FEPorts[a] {
				ids = append(ids, fmt.Sprintf("FA-%dD:%d", p/2+1, p%2+4))
			}
		case "FEDirector":
			for p := 0; p < len(e.FEPorts[a])/2; p++ {
				ids = append(ids, fmt.Sprintf("FA-%dD", p+1))
			}
		case "SRP":
			ids = []string{"SRP_1"}
		case "RDFA":
			ids = []string{"20"}
		case "RDFS":
			ids = []string{"10"}
		case "Array":
			ids = []string{e.ArrayIDs[a]}
		case "BEDirector", "DiskGroup", "RDFDirector": // the diagnosis' categories (faults_pmax_deep.go)
			ids = e.pmaxDeepIDs(a, cat)
		default:
			http.Error(w, `{"message":"unknown category"}`, 400)
			return
		}
		hours, only := 0, map[string]bool(nil)
		for _, f := range strings.Split(r.URL.Query().Get("filter"), ",") {
			f = strings.TrimSpace(f)
			if v, ok := strings.CutPrefix(f, "time_range eq "); ok {
				hours, _ = strconv.Atoi(v)
			}
			if v, ok := strings.CutPrefix(f, "id in ("); ok {
				only = map[string]bool{}
				for _, id := range strings.Split(strings.TrimSuffix(v, ")"), ";") {
					only[id] = true
				}
			}
		}
		// The interval closes every 5 minutes; Unisphere has it about a minute later.
		last := time.Now().Add(-time.Minute).Truncate(step)
		n := 1
		if hours > 0 {
			n = hours * 12
		}
		var inst []any
		for _, id := range ids {
			if only != nil && !only[id] {
				continue
			}
			if e.uniSGSkip(idx, arrays, a, cat, id, only) {
				continue
			}
			var ms []any
			for i := n - 1; i >= 0; i-- {
				t := last.Add(-time.Duration(i) * step)
				rt := 0.3 + 0.5*noise(id, t.Unix())
				if cat == "StorageGroup" && e.HotSGs[a][id] {
					rt = sgHotRT(id, t.Unix())
				} else if cat == "SRP" && e.busyArray(a) {
					rt *= 15
				}
				ios := math.Round(5000 * noise(id+"io", t.Unix()))
				// Average I/O 8-32 KB; one in three hot groups moves 256 KB I/Os (a backup or
				// batch job): slow while its IOPS are normal, the "large I/O" case.
				kb := 8 + 24*noise(id+"mb", t.Unix())
				if e.HotSGs[a][id] && fnvIdx(id, 3) == 0 {
					kb = 256
				}
				row := map[string]any{"Timestamp": t.UnixMilli(), "HostIOs": ios,
					"ResponseTime": rt, "ReadResponseTime": rt * 0.8, "WriteResponseTime": rt * 1.3, "HostMBs": ios * kb / 1024}
				if cat == "StorageGroup" {
					rd := math.Round(ios * (0.4 + 0.4*noise(id+"rd", t.Unix())))
					row["HostReads"], row["HostWrites"] = rd, ios-rd
				}
				if cat == "FEPort" || cat == "FEDirector" {
					row["PercentBusy"] = 10 + 35*noise(id+"busy", t.Unix())
					if e.busyArray(a) && fnvIdx(id[:min(len(id), 5)], 2) == 0 {
						row["PercentBusy"] = 85 + 14*noise(id+"busy", t.Unix())
					}
				}
				if cat == "FEPort" {
					// Per-port latency; on a busy array one port of the several is hot and
					// slow while the others stay fine (badday.go hotFEPort).
					row["ResponseTime"] = 0.2 + 0.3*noise(id+"prt", t.Unix())
					if e.hotFEPort(a, id) {
						row["PercentBusy"] = 90 + 9*noise(id+"busy", t.Unix())
						row["ResponseTime"] = 6 + 4*noise(id+"prt", t.Unix())
					} else if e.busyArray(a) {
						row["PercentBusy"] = 10 + 35*noise(id+"busy", t.Unix())
					}
				}
				if cat == "StorageGroup" && idx == 0 && e.Fault(FaultDropField) {
					delete(row, "WriteResponseTime")
				}
				if cat == "FEPort" && e.fieldDrifted(idx) {
					row["PercentBusyPct"] = row["PercentBusy"]
					delete(row, "PercentBusy")
				}
				if cat == "FEDirector" {
					row["QueueDepthUtilization"] = 5 + 20*noise(id+"qd", t.Unix())
					if e.busyArray(a) && fnvIdx(id, 2) == 0 {
						row["QueueDepthUtilization"] = 60 + 30*noise(id+"qd", t.Unix())
					}
				}
				if cat == "RDFA" {
					row = map[string]any{"Timestamp": t.UnixMilli(), "AvgCycleTime": 15.0, "TimeSinceLastSwitch": 15 * noise(id+"sw", t.Unix()),
						"DurationOfLastCycle": 14 + 4*noise(id+"cy", t.Unix())}
				}
				if cat == "Array" {
					// Write pending: 5-25% of cache; on a bad day one array in four sits near its limit.
					wp := 5 + 20*noise(id+"wp", t.Unix())
					if e.Bad.On && a%4 == 2 {
						wp = 82 + 8*noise(id+"wp", t.Unix())
					}
					row = map[string]any{"Timestamp": t.UnixMilli(), "PercentCacheWP": wp, "WPCount": math.Round(wp * 40000)}
				}
				if cat == "RDFS" {
					row = map[string]any{"Timestamp": t.UnixMilli(), "ResponseTime": 0.4 + 0.4*noise(id+"rdfs", t.Unix())}
				}
				if cat == "StorageGroup" {
					// Capacity in GB, as Unisphere reports it: given, and 40-90% of it written.
					gb := sgGB[a][id]
					row["TotalCapacity"], row["AllocatedCapacity"] = gb, gb*(0.4+0.5*noise(id+"fill", 0))
				}
				if cat == "StorageGroup" {
					e.fpSGRow(a, id, t, row) // fingerprints.go: sizes, randomness, planted workloads
				}
				row = e.pmaxDeepRow(idx, arrays, a, cat, id, t, row) // faults_pmax_deep.go
				row = e.uniPerfNA(idx, cat, id, row)
				ms = append(ms, row)
			}
			inst = append(inst, map[string]any{"id": id, "metrics": ms})
		}
		writeJSON(w, map[string]any{"id": cat, "resource_type": "performance-categories", "system": e.ArrayIDs[a], "metric_instances": inst})
	})
	e.uniRegRoutes(mux, byID, idx, arrays)           // faults_unisphere3.go
	if h := e.uniConn3(idx, arrays, mux); h != nil { // faults_conn3.go
		return h
	}
	if h := e.uniE2E(idx, arrays, mux); h != nil { // faults_pmaxe2e3.go
		return h
	}
	inner := e.uniPerf3(idx, arrays, mux) // faults_unisphere3.go (wraps uniHunt2 too)
	if inner == nil {
		inner = e.uniHunt2(idx, arrays, mux)
	}
	if h := e.uniInv3(idx, inner, mux); h != nil { // faults_pmaxinv3.go
		return h
	}
	if inner != nil {
		return inner
	}
	if h := e.uniHunt2(idx, arrays, mux); h != nil { // faults_unisphere2.go
		return h
	}
	if h := e.uniGaps(idx, arrays, mux); h != nil { // alerts, SRP efficiency (dellgaps.go)
		return h
	}
	return mux
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// ---------------------------------------------------------------- MDS

// SwitchName is switch i (fabric A first).
func (e *Estate) SwitchName(i int) (name, fabric string) {
	half := e.Scale.Switches / 2
	if i < half && e.DualSwitch(i) {
		return fmt.Sprintf("mds-ab%02d", i+1), "" // both fabrics, one VSAN each (mdsdual.go)
	}
	if i < half {
		return fmt.Sprintf("mds-a%02d", i+1), "A"
	}
	return fmt.Sprintf("mds-b%02d", i-half+1), "B"
}

type swPort struct {
	name, wwpn string
	up, host   bool
	array      int  // the array behind an FE port, else -1
	fi         int  // 1 + the UCS domain of an FI uplink (NP port), else 0
	virt       bool // a UCS vHBA behind an FI uplink: name is the uplink's port (FDISC), no port of its own
	vsan       int  // its VSAN on a switch that carries both fabrics (mdsdual.go); 0 = the switch's
}

func portName(i int) string { return fmt.Sprintf("fc%d/%d", i/48+1, i%48+1) }

// switchPorts lays out host HBAs from the front and array ports from the back.
func (e *Estate) switchPorts(i int) []swPort {
	half := e.Scale.Switches / 2
	f, k := i/half, i%half
	ports := make([]swPort, e.Scale.PortsPerSwitch)
	for p := range ports {
		ports[p] = swPort{name: portName(p), array: -1}
	}
	n := 0
	back := len(ports) - 1
	if k == 0 { // the ONTAP LIFs log in to the first switch of each fabric
		for _, w := range e.NetAppLIFs[f] {
			if back >= n {
				ports[back] = swPort{name: portName(back), wwpn: w, up: true, array: -1}
				back--
			}
		}
	}
	for a := range e.ArrayIDs {
		if a%half != k {
			continue
		}
		for p, w := range e.FEPorts[a] {
			if p%2 == f && back >= n {
				ports[back] = swPort{name: portName(back), wwpn: w, up: true, array: a}
				back--
			}
		}
	}
	// FI uplinks (NPV): domain d's uplinks of FI-A/B land on switch d % half
	// of fabric A/B, after the array ports.
	for d := 0; d < e.Scale.UCSDomains; d++ {
		if d%half != k {
			continue
		}
		for p := 1; p <= fiUplinks; p++ {
			if back >= n {
				ports[back] = swPort{name: portName(back), wwpn: FIUplinkWWPN(d, "AB"[f:f+1], p), up: !e.fiDown(d, "AB"[f:f+1], p), array: -1, fi: d + 1}
				back--
			}
		}
	}
	// UCS servers (NPV): a vHBA has no port of its own, its FDISC comes in on
	// the NP port of one of its FI's uplinks (pinned by host number). Appended
	// after the physical ports: indexes past PortsPerSwitch.
	ups := map[int][]swPort{}
	for h, host := range e.Hosts {
		if host.UCSDomain%half != k {
			continue
		}
		d := host.UCSDomain
		if _, ok := ups[d]; !ok {
			ups[d] = fiUplinkPorts(ports, d)
		}
		if u := ups[d]; len(u) > 0 {
			up := !(f == 1 && h < e.Scale.SingleFabricHosts)
			port := u[h%len(u)]
			ports = append(ports, swPort{name: port.name, wwpn: host.HBA[f], up: up && port.up, host: true, virt: true, array: -1})
			ports[len(ports)-1] = e.mdsSiteVirt(ports[len(ports)-1], d) // faults_mds_site.go
		}
	}
	return ports
}

// MDS serves switch i through NX-API: JSON up to 1 MB, XML above, at most 10
// commands per call, and an nxapi_auth session cookie.
func (e *Estate) mdsBase(i int) http.Handler {
	name, fabric := e.SwitchName(i)
	vsan := 10
	if fabric == "B" {
		vsan = 20
	}
	ports := e.switchPorts(i)
	zoneset := e.zoneset(fabric, vsan)
	aliases := e.deviceAliases(fabric)
	if e.DualSwitch(i) { // both fabrics on this switch: mdsdual.go
		fabric = "A"
		ports, zoneset, aliases = e.dualMerge(i, ports)
	}
	pv := func(p swPort) int { // the port's VSAN
		if p.vsan > 0 {
			return p.vsan
		}
		return vsan
	}
	pfab := func(p swPort) string {
		if p.vsan == 20 {
			return "B"
		}
		return fabric
	}
	pdom := func(p swPort) int { // FCID domain: one per VSAN
		if p.vsan == 20 {
			return i + 1 + e.Scale.Switches/2
		}
		return i + 1
	}
	zoneset, aliases = e.mdsFaultZoneset(i, zoneset), e.mdsFaultZoneset(i, aliases)
	zoneset = e.mdsSiteZoneset(fabric, zoneset) // faults_mds_site.go
	an := e.analytics(i, vsan)
	var cookies sync.Map
	var counter atomic.Int64
	var chunks sync.Map // sid -> remaining pieces of a chunked answer
	// Transport faults: faults_mds_transport.go.
	tf := e.newMDSTransport(i)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if w = tf.wrap(w, r); w == nil {
			return
		}
		if e.mdsAuthFault(i, w) { // faults_mds_collector.go
			return
		}
		if c, err := r.Cookie("nxapi_auth"); err == nil {
			if _, ok := cookies.Load(c.Value); !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		} else if _, _, ok := r.BasicAuth(); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		} else {
			v := fmt.Sprintf("%s-%d", name, counter.Add(1))
			cookies.Store(v, true)
			http.SetCookie(w, &http.Cookie{Name: "nxapi_auth", Value: v})
		}
		var req struct {
			API struct {
				Type, Input, Chunk, SID string
				OutputFormat            string `json:"output_format"`
			} `json:"ins_api"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.API.Type != "cli_show" && req.API.Type != "cli_show_ascii") {
			http.Error(w, "bad request", 400)
			return
		}
		chunked := req.API.Chunk == "1"
		if chunked && (req.API.OutputFormat != "xml" || strings.Contains(req.API.Input, " ;")) {
			http.Error(w, "Chunking allows only XML output of one command", http.StatusNotImplemented)
			return
		}
		if chunked && (req.API.SID == "" || req.API.SID == "1") && e.mdsChunkBreaks(i, strings.TrimSpace(req.API.Input)) {
			// Like the site's large FLOGI database: chunk mode stops half-way.
			http.Error(w, "chunk session lost", http.StatusInternalServerError)
			return
		}
		if chunked && req.API.SID != "" && req.API.SID != "1" {
			// The next piece of a chunked answer (or "clear": drop it).
			v, ok := chunks.LoadAndDelete(req.API.SID)
			if req.API.SID == "clear" {
				w.Write([]byte(`<?xml version="1.0"?><ins_api><sid>eoc</sid><outputs><output><body></body><code>200</code><msg>Success</msg></output></outputs></ins_api>`))
				return
			}
			if !ok {
				http.Error(w, "unknown sid", 400)
				return
			}
			writeChunk(w, &chunks, v.([]string))
			return
		}
		ascii := req.API.Type == "cli_show_ascii"
		cmds := strings.Split(req.API.Input, " ;")
		if len(cmds) > 10 {
			http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
			return
		}
		if e.mdsFaultFlowsLarge(ascii, cmds) {
			http.Error(w, "Response size too large", http.StatusRequestEntityTooLarge)
			return
		}
		now := time.Now().Unix()
		jsonBody := func(cmd string) (body any, known bool) {
			switch strings.TrimSpace(cmd) {
			case "show clock":
				body = mdsClockBody(time.Now())
			case "show version":
				body = map[string]any{"nxos_ver_str": e.switchVersion(i), "chassis_id": "MDS 9706", "host_name": name,
					"kern_uptm_days": 180 + 37*i, "kern_uptm_hrs": 5, "kern_uptm_mins": 12, "kern_uptm_secs": 40,
					"rr_reason": "Reset due to upgrade", "rr_sys_ver": "9.3(2)"}
			case "show interface":
				var rows []any
				for _, p := range ports {
					if p.virt {
						continue
					}
					st := "down"
					if p.up && !e.flapping(p.wwpn, now) {
						st = "up"
					}
					rate := 2e8
					if p.array >= 0 && e.busyArray(p.array) {
						rate = 3.8e9 // ~95% of 32 Gbps
					}
					if p.fi > 0 {
						rate = e.fiRate(p.fi-1, pfab(p))
					}
					c := float64(now) * (1 + 10*noise(name+p.name, 0))
					row := map[string]any{"interface": p.name, "state": st, "port_vsan": pv(p), "admin_mode": "auto", "oper_mode": "F",
						"oper_speed": "32 Gbps", "port_wwn": fmt.Sprintf("20:%02x:00:3a:9c:%02x:00:01", (i*600+len(rows))%256, i),
						"rx_rate_bytes_ps": int64(rate * noise(p.name, now/300)), "tx_rate_bytes_ps": int64(rate * (0.9 + 0.1*noise(p.name+"t", now/300))),
						"rx_frames": int64(c), "tx_frames": int64(c * 0.9), "rx_bytes": int64(c * 2048), "tx_bytes": int64(c * 1900),
						"rx_invalid_crc": int64(c/1e7) + e.fiMDSCRC(p.wwpn, now) + crcRise(name+p.name, now), "rx_error_frames": 0, "tx_error_frames": 0, "rx_discard_frames": 0, "tx_discard_frames": 0,
						"description": "", "hw_addr": "", "port_mode": "F", "trunk_mode": "off", "fcot_type": "short wave laser", "beacon": "off"}
					rows = append(rows, row)
				}
				// Two trunking port channels to the rest of the fabric (ISLs):
				// every switch carries transit lanes, which impact flags.
				for pc := 1; pc <= islPortChannels; pc++ {
					if e.mdsNoISL(i) { // faults_mds_site.go
						break
					}
					c := float64(now) * (1 + noise(name+"pc", int64(pc)))
					// A bad day fills one ISL (noisy neighbours): about 94% of 128 Gbps.
					pcRate := 2e9
					if e.busyISL(i, pc) {
						pcRate = 15e9
					}
					// Its 32G members (show port-channel database); the channel carries their sum.
					mr := pcMemberRates(e.unevenPC(i, pc), pcRate)
					pcRate = 0
					for k, r := range mr {
						pcRate += r
						mc := c / pcMembers
						rows = append(rows, map[string]any{"interface": pcMemberName(pc, k), "state": "up", "port_vsan": 1, "admin_mode": "E", "oper_mode": "TE",
							"oper_speed": "32 Gbps", "port_wwn": fmt.Sprintf("25:%02x:00:3a:9c:%02x:00:01", (pc-1)*pcMembers+k, i),
							"rx_rate_bytes_ps": int64(r * (0.95 + 0.05*noise(name+"pcm", now/300))), "tx_rate_bytes_ps": int64(r * (0.95 + 0.05*noise(name+"pcmt", now/300))),
							"rx_frames": int64(mc * 40), "tx_frames": int64(mc * 40), "rx_bytes": int64(mc * 80000), "tx_bytes": int64(mc * 80000),
							"rx_invalid_crc": 0, "rx_error_frames": 0, "tx_error_frames": 0, "rx_discard_frames": 0, "tx_discard_frames": 0,
							"port_mode": "TE", "trunk_mode": "on"})
					}
					rows = append(rows, map[string]any{"interface": fmt.Sprintf("port-channel%d", pc), "state": "up", "port_vsan": 1, "admin_mode": "E", "oper_mode": "TE",
						"oper_speed": "128 Gbps", "port_wwn": fmt.Sprintf("24:%02x:00:3a:9c:%02x:00:01", pc, i),
						"rx_rate_bytes_ps": int64(pcRate * (0.95 + 0.05*noise(name+"pc", now/300))), "tx_rate_bytes_ps": int64(pcRate * (0.95 + 0.05*noise(name+"pct", now/300))),
						"rx_frames": int64(c * 40), "tx_frames": int64(c * 40), "rx_bytes": int64(c * 80000), "tx_bytes": int64(c * 80000),
						"rx_invalid_crc": 0, "rx_error_frames": 0, "tx_error_frames": 0, "rx_discard_frames": 0, "tx_discard_frames": 0,
						"port_mode": "TE", "trunk_mode": "on"})
				}
				body = map[string]any{"TABLE_interface": map[string]any{"ROW_interface": rows}}
			case "show interface counters detailed":
				var rows []any
				for _, p := range ports {
					if p.virt {
						continue
					}
					tw, loss, disc, zero := float64(now)*noise(name+p.name, 1), 0.0, 0.0, 0.0
					if p.fi > 0 && e.slowDrain(name, p.name) {
						// 2.5 µs ticks: ~30% of every second without credits.
						tw, loss, disc, zero = float64(now)*120000, float64(now/600), float64(now/20), float64(now*50)
					}
					rows = append(rows, map[string]any{"interface": p.name, "TABLE_total": map[string]any{"ROW_total": map[string]any{
						"tx_wait_cnt": int64(tw), "rx_wait_cnt": int64(float64(now) * noise(name+p.name+"rx", 1)), "tx_credit_loss": int64(loss), "rx_credit_loss": 0, "timeout_discards": int64(disc),
						"tx_b2b_credit_transitions_to_zero": int64(zero), "tx_wait_last_1s_percent": 0, "rx_bb_credit": 32, "tx_bb_credit": 32}}})
					e.mdsFaultCounterRow(rows[len(rows)-1], name, p.name, now)
					e.hostFabRxWait(rows[len(rows)-1], i, p, now) // faults_hostfab.go
					e.fabTimeoutDrops(rows[len(rows)-1], i, p, now)
					e.mdsLinkCounters(rows[len(rows)-1], i, p, now) // faults_mds_link.go
				}
				body = map[string]any{"TABLE_interface": map[string]any{"ROW_interface": rows}}
			case "show flogi database":
				var rows []any
				for n, p := range ports {
					if p.wwpn != "" && p.up && !e.flapping(p.wwpn, now) {
						rows = append(rows, map[string]any{"interface": p.name, "vsan": pv(p), "fcid": fmt.Sprintf("0x%02x%04x", pdom(p), n),
							"port_name": p.wwpn, "node_name": strings.Replace(p.wwpn, "20:00", "20:01", 1)})
					}
				}
				body = map[string]any{"TABLE_flogi_entry": map[string]any{"ROW_flogi_entry": rows}}
				body = e.mdsFaultFLOGI(i, body)
			case "show zoneset active":
				body = e.mdsFCAliasZoneset(zoneset) // faults_mds_fcalias.go
			case "show device-alias database":
				body = aliases
			case "show port-channel database":
				body = portChannelDB()
			case "show interface transceiver details":
				// Ports with something plugged in have an optic; one in about
				// 150 is weak (Rx just under its -11 dBm warning level).
				var rows []any
				for _, p := range ports {
					if p.virt {
						continue
					}
					if p.wwpn == "" {
						rows = append(rows, map[string]any{"interface": p.name, "sfp": "sfp is not present"})
						continue
					}
					rx := -2.5 - 2*noise(name+p.name+"opt", 0)
					if fnvIdx(name+p.name, 150) == 0 {
						rx = -11.3 - 0.3*noise(name+p.name+"opt", now/3600)
					}
					rx -= opticWear(name+p.name, now) // optics_wear.go
					f2 := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
					rows = append(rows, map[string]any{"interface": p.name, "sfp": "sfp is present", "partnum": "FTLF8532P4BCV-C1",
						"TABLE_calibration": map[string]any{"ROW_calibration": map[string]any{"TABLE_detail": map[string]any{"ROW_detail": map[string]any{
							"temperature": f2(35 + 8*noise(name+p.name+"t", 0)), "temp_alrm_hi": "75.00", "temp_warn_hi": "70.00",
							"voltage": "3.30", "current": "7.60",
							"tx_pwr": f2(-2.2 - 0.6*noise(name+p.name+"tx", 0)), "tx_pwr_alrm_lo": "-11.20", "tx_pwr_warn_lo": "-7.20", "tx_pwr_warn_hi": "-1.30",
							"rx_pwr": f2(rx), "rx_pwr_alrm_lo": "-15.00", "rx_pwr_warn_lo": "-11.00", "rx_pwr_warn_hi": "0.00", "rx_pwr_flag": "",
						}}}}})
				}
				body = map[string]any{"TABLE_interface_trans": map[string]any{"ROW_interface_trans": rows}}
			case mds.DIRLCommand: // faults_mds_link.go
				var ok bool
				if body, ok = e.mdsDIRLBody(i); !ok {
					return nil, false
				}
			default:
				var ok bool
				if body, ok = e.mdsHardware(i, strings.TrimSpace(cmd), vsan, now); ok {
					body = e.mdsFaultEnv(strings.TrimSpace(cmd), body)
					break
				}
				if body, ok = mdsHealth(i, strings.TrimSpace(cmd), vsan, ports, now); !ok {
					return nil, false
				}
			}
			body = e.mdsSiteBody(i, strings.TrimSpace(cmd), body, ports, vsan, now) // faults_mds_site.go
			return body, true
		}
		if e.mdsSlow(i) && len(cmds) > 1 {
			// A slow switch: a joined call takes longer than one answer may.
			select {
			case <-time.After(mdsSlowJoined):
			case <-r.Context().Done():
				return
			}
		}
		var outs []any
		for _, cmd := range cmds {
			if out, refused := e.mdsFaultNPV(i, cmd); refused {
				outs = append(outs, out)
				continue
			}
			if i == 0 && e.Fault(FaultNXAPIReject) && strings.TrimSpace(cmd) == "show zoneset active" {
				if len(cmds) > 1 {
					break // like releases that stop a joined call at a command they refuse
				}
				outs = append(outs, map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": "", "clierror": "% Permission denied"})
				continue
			}
			if out, ok := e.mdsCmdFault(i, cmd); ok { // faults_mds_collector.go
				outs = append(outs, out)
				continue
			}
			if ascii && strings.TrimSpace(cmd) == mds.RunningConfigCommand {
				// Daily config backup: a running config that changes a little each day.
				outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": e.runningConfig(i, name, fabric, vsan, zoneset, now)})
				continue
			}
			if text, ok := e.mdsFCAliasText(cmd, zoneset); ascii && ok {
				outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": text})
				continue
			}
			if ascii && strings.TrimSpace(cmd) == "show wwn switch" {
				outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": "Switch WWN is " + e.SwitchWWN(i) + "\n"})
				continue
			}
			if ascii {
				if b, known := jsonBody(cmd); known {
					if text, ok := mdsIfaceText(strings.TrimSpace(cmd), b); ok { // faults_mds_iface.go
						outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": text})
						continue
					}
					if text, ok := e.mdsText(i, strings.TrimSpace(cmd), b); ok {
						outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": text})
						continue
					}
				}
				text, ok := an.answer(strings.TrimSpace(cmd), now)
				text = e.mdsAnalyticsText(i, text)
				text = e.mdsSiteAnalytics(i, cmd, text) // faults_mds_site.go
				if ok {
					text, ok = e.mdsAnalyticsFault(i, cmd, text)
				}
				if !ok {
					outs = append(outs, map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": "", "clierror": "% Invalid command"})
				} else {
					outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": text})
				}
				continue
			}
			body, known := jsonBody(cmd)
			if !known {
				outs = append(outs, map[string]any{"code": "400", "msg": "Input CLI command error", "input": cmd, "body": ""})
				continue
			}
			body = e.mdsFaultCiscoJSON(i, cmd, body)
			body = e.mdsCounterFault(i, strings.TrimSpace(cmd), body, now) // faults_mds_counters.go
			body = e.mdsIfaceKeys(i, strings.TrimSpace(cmd), body)         // faults_mds_iface.go
			body = e.mdsOddKeys(i, cmd, body)                              // faults_mds_oddkeys.go
			if out := e.mdsIfaceNoJSON(i, strings.TrimSpace(cmd)); out != nil {
				outs = append(outs, out)
				continue
			}
			if out, handled := e.mdsReleaseAnswer(i, cmd, body, len(cmds) > 1, chunked); handled {
				if out == nil {
					break // this release stops a joined call at this command
				}
				outs = append(outs, out)
				continue
			}
			if body == nil {
				body = "" // NX-API sends an empty body as ""
			}
			outs = append(outs, map[string]any{"code": "200", "msg": "Success", "input": cmd, "body": body})
		}
		var out any = outs
		if len(outs) == 1 {
			out = outs[0]
		}
		if chunked {
			// Chunk mode: the output as NX-OS XML, handed out in 256 KB pieces.
			var doc bytes.Buffer
			doc.WriteString(`<?xml version="1.0" encoding="ISO-8859-1"?><nf:rpc-reply xmlns:nf="urn:ietf:params:xml:ns:netconf:base:1.0"><nf:data><__readonly__>`)
			if o, _ := out.(map[string]any); o != nil {
				writeXML(&doc, "body", o["body"])
			}
			doc.WriteString(`</__readonly__></nf:data></nf:rpc-reply>`)
			var pieces []string
			for d := doc.String(); len(d) > 0; {
				n := min(len(d), 256<<10)
				pieces, d = append(pieces, d[:n]), d[n:]
			}
			writeChunk(w, &chunks, pieces)
			return
		}
		resp := map[string]any{"ins_api": map[string]any{"type": "cli_show", "version": "1.0", "sid": "eoc", "outputs": map[string]any{"output": out}}}
		b, _ := json.Marshal(resp)
		if e.Fault(FaultNXAPILarge) && len(b) > 1<<20 {
			// Like NX-API above 10 MB: too large for one reply.
			http.Error(w, "Response size too large", http.StatusRequestEntityTooLarge)
			return
		}
		if len(b) > 1<<20 { // NX-API: above 1 MB the answer is XML
			w.Header().Set("Content-Type", "text/xml")
			var buf bytes.Buffer
			buf.WriteString(`<?xml version="1.0"?>`)
			writeXML(&buf, "ins_api", resp["ins_api"])
			w.Write(buf.Bytes())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		b = e.mdsFaultJSON(i, b)
		w.Write(b)
	})
}

// writeChunk sends the first piece, escaped in <body>, and keeps the rest
// under a new sid ("eoc" on the last piece).
func writeChunk(w http.ResponseWriter, store *sync.Map, pieces []string) {
	sid := "eoc"
	if len(pieces) > 1 {
		sid = fmt.Sprintf("sid%d", time.Now().UnixNano())
		store.Store(sid, pieces[1:])
	}
	first := ""
	if len(pieces) > 0 {
		first = pieces[0]
	}
	var esc bytes.Buffer
	xml.EscapeText(&esc, []byte(first))
	w.Header().Set("Content-Type", "text/xml")
	fmt.Fprintf(w, `<?xml version="1.0"?><ins_api><type>cli_show</type><version>1.0</version><sid>%s</sid><outputs><output><body>%s</body><code>200</code><msg>Success</msg></output></outputs></ins_api>`, sid, esc.String())
}

// SwitchWWN is switch i's own WWN ("show wwn switch").
func (e *Estate) SwitchWWN(i int) string { return fmt.Sprintf("20:00:00:3a:9c:%02x:00:00", i) }

// hostSwitchPort is where host h's HBA of fabric f logs in (switchPorts):
// switch index and port name; ok false when the switch has no port left.
func (e *Estate) hostSwitchPort(h, f int) (sw int, port string, ok bool) {
	half := e.Scale.Switches / 2
	if half == 0 {
		return 0, "", false
	}
	d := e.Hosts[h].UCSDomain
	sw = f*half + d%half
	u := fiUplinkPorts(e.switchPorts(sw), d)
	if len(u) == 0 {
		return 0, "", false
	}
	if f == 1 && e.DualSwitch(sw-half) { // served by the fabric A switch of the pair, port renamed
		return sw - half, dualPortName(u[h%len(u)].name), true
	}
	return sw, u[h%len(u)].name, true
}

// fiUplinkPorts are the NP ports (in uplink order) of UCS domain d's FI among ports.
func fiUplinkPorts(ports []swPort, d int) []swPort {
	var ups []swPort
	for _, p := range ports {
		if p.fi == d+1 && !p.virt {
			ups = append(ups, p)
		}
	}
	sort.Slice(ups, func(i, j int) bool { return ups[i].wwpn < ups[j].wwpn })
	return ups
}

func hostAlias(name string, f int) string {
	return fmt.Sprintf("%s_hba%d", strings.SplitN(name, ".", 2)[0], f)
}

// deviceAliases is the fabric's device-alias database: every array port
// and every host HBA.
func (e *Estate) deviceAliases(fabric string) any {
	f := 0
	if fabric == "B" {
		f = 1
	}
	var rows []any
	for a := range e.ArrayIDs {
		for p, w := range e.FEPorts[a] {
			if p%2 == f {
				rows = append(rows, map[string]any{"dev_alias_name": fmt.Sprintf("pmax%02d_fa%d", a+1, p/2), "pwwn": w})
			}
		}
	}
	for _, h := range e.Hosts {
		rows = append(rows, map[string]any{"dev_alias_name": hostAlias(h.Name, f), "pwwn": h.HBA[f]})
	}
	return map[string]any{"TABLE_device_alias_database": map[string]any{"ROW_device_alias_database": rows}, "number_of_entries": len(rows)}
}

// hostMember is how host h's HBA appears in its zones: mostly by pWWN; one
// host in 20 by device-alias only (enhanced mode), one in 50 by the switch
// port it logs in on ("interface fc1/5 swwn ...").
func (e *Estate) hostMember(hi int, f int) map[string]any {
	h := e.Hosts[hi]
	if hi%50 == 7 {
		if sw, port, ok := e.hostSwitchPort(hi, f); ok {
			return map[string]any{"type": "interface", "intf_fc": port, "wwn": e.SwitchWWN(sw)}
		}
	}
	if hi%20 == 3 {
		return map[string]any{"type": "device-alias", "dev_alias": hostAlias(h.Name, f)}
	}
	return map[string]any{"type": "pwwn", "wwn": h.HBA[f]}
}

func (e *Estate) zoneset(fabric string, vsan int) any {
	f := 0
	if fabric == "B" {
		f = 1
	}
	var zones []any
	for hi, h := range e.Hosts {
		var fa []string
		for p, w := range e.FEPorts[h.Array] {
			if p%2 == f {
				fa = append(fa, w)
			}
		}
		t, n := e.FEZone(h)
		members := []any{e.hostMember(hi, f)}
		for k := t; k < t+n; k++ {
			members = append(members, map[string]any{"type": "pwwn", "wwn": fa[k], "dev_alias": fmt.Sprintf("pmax%02d_fa%d", h.Array+1, k)})
		}
		zones = append(zones, map[string]any{"zone_name": fmt.Sprintf("z_%s_hba%d", strings.SplitN(h.Name, ".", 2)[0], f), "zone_vsan_id": vsan,
			"TABLE_zone_member": map[string]any{"ROW_zone_member": members}})
		if e.NetAppHosts[h.Name] { // a second zone with the ONTAP FC LIFs of this fabric
			na := []any{e.hostMember(hi, f)}
			for _, c := range e.NetAppClusterIdx(h.Cluster) { // the LIFs of the clusters its LUNs are on: 2 per node of the HA pair
				for k := 0; k < LIFsPerFabric; k++ {
					na = append(na, map[string]any{"type": "pwwn", "wwn": e.NetAppLIFs[f][c*LIFsPerFabric+k], "dev_alias": fmt.Sprintf("ntap%02d_lif%d", c+1, k+1)})
				}
			}
			zones = append(zones, map[string]any{"zone_name": fmt.Sprintf("z_%s_hba%d_ntap", strings.SplitN(h.Name, ".", 2)[0], f), "zone_vsan_id": vsan,
				"TABLE_zone_member": map[string]any{"ROW_zone_member": na}})
		}
	}
	return map[string]any{"TABLE_zoneset": map[string]any{"ROW_zoneset": map[string]any{"zoneset_name": "ZS_FAB_" + fabric, "zoneset_vsan_id": vsan,
		"TABLE_zone": map[string]any{"ROW_zone": zones}}}}
}

func fnvIdx(s string, n int) int {
	if n <= 0 {
		return 0
	}
	h := fnv.New32a()
	io.WriteString(h, s)
	return int(h.Sum32() % uint32(n))
}

// writeXML renders the JSON tree as NX-OS XML: arrays become repeated elements.
func writeXML(b *bytes.Buffer, name string, v any) {
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			writeXML(b, name, x)
		}
		return
	case map[string]any:
		b.WriteString("<" + name + ">")
		for _, k := range sortedKeys(t) {
			writeXML(b, k, t[k])
		}
		b.WriteString("</" + name + ">")
		return
	}
	b.WriteString("<" + name + ">")
	xml.EscapeText(b, []byte(fmt.Sprint(v)))
	b.WriteString("</" + name + ">")
}

// ---------------------------------------------------------------- UCS Central

// UCSCentral serves every UCS domain through the Central XML API.
func (e *Estate) ucsCentralBase() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/xmlIM/central-mgr" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			XMLName xml.Name
			ClassID string `xml:"classId,attr"`
			Cookie  string `xml:"cookie,attr"`
			InC     string `xml:"inCookie,attr"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		if e.ucsCentralSession(w, req.XMLName.Local, req.ClassID, req.Cookie, req.InC) {
			return
		}
		if e.ucsCentralFault(w, req.XMLName.Local, req.ClassID, req.Cookie) {
			return
		}
		switch req.XMLName.Local {
		case "aaaLogin":
			fmt.Fprint(w, `<aaaLogin response="yes" outCookie="sim-cookie" outVersion="2.0(1q)"/>`)
		case "aaaLogout":
			fmt.Fprint(w, `<aaaLogout response="yes" outStatus="success"/>`)
		case "configResolveClass":
			var b bytes.Buffer
			b.WriteString(`<configResolveClass response="yes" classId="` + req.ClassID + `"><outConfigs>`)
			switch req.ClassID {
			case "computeSystem":
				for d := 0; d < e.Scale.UCSDomains; d++ {
					fmt.Fprintf(&b, `<computeSystem dn="compute/sys-%d" id="%d" name="ucs-%02d" address="10.1.%d.10"/>`, 1001+d, 1001+d, d+1, d)
				}
			case "adaptorHostFcIf":
				for _, h := range e.Hosts {
					if h.UCSDomain == 0 && e.Fault(FaultUCSEmpty) {
						continue // ucs-01 answers no vHBAs
					}
					short := strings.SplitN(h.Name, ".", 2)[0]
					for f, side := range []string{"A", "B"} {
						fmt.Fprintf(&b, `<adaptorHostFcIf dn="compute/sys-%d/%s/adaptor-1/host-fc-%d" id="%d" name="" wwn="%s" switchId="%s" vnicDn="org-root/org-ESX/ls-%s/fc-fc%d" operState="operable"/>`,
							1001+h.UCSDomain, h.Blade, f+1, f+1, strings.ToUpper(h.HBA[f]), side, short, f)
					}
				}
			case "fcPIo":
				for d := 0; d < e.Scale.UCSDomains; d++ {
					for _, side := range []string{"A", "B"} {
						for p := 1; p <= fiUplinks; p++ {
							st := "up"
							if e.fiDown(d, side, p) {
								st = "link-down"
							}
							fmt.Fprintf(&b, `<fcPIo dn="compute/sys-%d/switch-%s/slot-1/switch-fc/port-%d" portId="%d" slotId="1" switchId="%s" adminState="enabled" ifRole="network" operState="%s" operSpeed="32gbps" maxSpeed="32gbps" xcvrType="sfp" isPortChannelMember="yes" wwn="%s"/>`,
								1001+d, side, p, p, side, st, FIUplinkWWPN(d, side, p))
						}
					}
				}
			case "fabricFcSanPc":
				for d := 0; d < e.Scale.UCSDomains; d++ {
					for i, side := range []string{"A", "B"} {
						fmt.Fprintf(&b, `<fabricFcSanPc dn="compute/sys-%d/fabric/san/%s/pc-%d" portId="%d" switchId="%s" name="san-pc-%s" adminState="enabled" operState="up" operSpeed="32gbps"/>`,
							1001+d, side, 10*(i+1), 10*(i+1), side, strings.ToLower(side))
					}
				}
			case "dcxVc":
				if e.Fault(FaultUCSNoStats) {
					break
				}
				for h, host := range e.Hosts {
					for f, side := range []string{"A", "B"} {
						fmt.Fprintf(&b, `<dcxVc dn="compute/sys-%d/%s/fabric-%s/path-1/vc-%d" id="%d" switchId="%s" transport="fc" vnic="fc%d" operState="active" operBorderSlotId="0" operBorderPortId="%d" operBorderAggrPortId="0"/>`,
							1001+host.UCSDomain, host.Blade, side, 2000+2*h+f, 2000+2*h+f, side, f, 10*(f+1))
					}
				}
			case "etherSwitchIntFIo", "etherServerIntFIo", "etherErrStats", "etherTxStats", "adaptorVnicStats":
				e.ucsServerPorts(&b, req.ClassID, time.Now())
			case "fcStats", "fcErrStats":
				if e.Fault(FaultUCSNoStats) {
					break
				}
				e.fiStats(&b, req.ClassID, time.Now())
			case "faultInst":
				if e.Fault(FaultUCSFI) {
					fmt.Fprintf(&b, `<faultInst dn="compute/sys-%d/switch-B/slot-1/switch-fc/port-%d/fault-F9001" code="F9001" severity="major" descr="FC uplink 1/%d on fabric interconnect B is link-down (sansim)" created="%s"/>`,
						1001, fiUplinks, fiUplinks, e.started.UTC().Format("2006-01-02T15:04:05.000"))
				}
			case "fabricFcSanPcEp": // every FC uplink in one SAN port-channel per FI (10 on A, 20 on B)
				for d := 0; d < e.Scale.UCSDomains; d++ {
					for i, side := range []string{"A", "B"} {
						for p := 1; p <= 4; p++ {
							fmt.Fprintf(&b, `<fabricFcSanPcEp dn="compute/sys-%d/fabric/san/%s/pc-%d/ep-slot-1-port-%d" slotId="1" portId="%d" switchId="%s"/>`,
								1001+d, side, 10*(i+1), p, p, side)
						}
					}
				}
			}
			b.WriteString(`</outConfigs></configResolveClass>`)
			e.ucsCentralRewrite(&b, req.ClassID)
			w.Write(b.Bytes())
		default:
			fmt.Fprintf(w, `<%s response="yes" errorCode="552" errorDescr="not allowed"/>`, req.XMLName.Local)
		}
	})
}

// ---------------------------------------------------------------- PowerFlex

// pfVol is one simulated PowerFlex volume (ancestor set on snapshots).
type pfVol struct{ id, name, ancestor string }

// PowerFlex serves system idx through the 4.x gateway API (3.6 one in three;
// 5.x where PFGen2 says so, pflex5.go).
func (e *Estate) powerFlexBase(idx int) http.Handler {
	sysID := PFSystemID(idx)
	pool := fmt.Sprintf("a1b2c3d4%08x", idx+1)
	var vols []pfVol
	for v := 0; v < e.Scale.PFVolumes; v++ {
		vols = append(vols, pfVol{PFVolumeID(idx, v), e.PFVolumeName(idx, v), ""})
	}
	// Two snapshots per system, mapped to nothing: restore points, which
	// Reclaim must never call safe. The first is of volume 0, which every
	// tenth-volume rule also leaves unmapped while ESXi uses it as a datastore.
	for k, of := range []int{0, 2} {
		if of < len(vols) {
			vols = append(vols, pfVol{PFVolumeID(idx, e.Scale.PFVolumes+k), fmt.Sprintf("%s-snap%d", vols[of].name, k+1), vols[of].id})
		}
	}
	// A volume mapped to no SDC does no I/O: no host can reach it.
	unmapped := map[string]bool{}
	for n, v := range vols {
		if n%10 == 0 || v.ancestor != "" {
			unmapped[v.id] = true
		}
	}
	if e.PFIsGen2(idx) {
		return e.powerFlex5(idx, sysID, pool, vols, unmapped)
	}
	mux := http.NewServeMux()
	// A 3.6 gateway (one system in three) has no PowerFlex Manager login:
	// GET /api/login with basic auth gives a token, used as the password.
	mux.HandleFunc("POST /rest/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if idx%3 == 0 {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, map[string]string{"access_token": "sim-token"})
	})
	mux.HandleFunc("GET /api/login", func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); idx%3 != 0 || !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSON(w, "sim-token3")
	})
	mux.HandleFunc("GET /api/types/System/instances", func(w http.ResponseWriter, r *http.Request) {
		v := "DellEMC PowerFlex Version: R4_6.0.0"
		if idx%3 == 0 {
			v = "DellEMC PowerFlex Version: R3_6.700.0"
			if idx%6 == 3 {
				v = "DellEMC PowerFlex Version: R3_8.0.0" // any later 3.x build reads as 3.x
			}
		}
		writeJSON(w, []any{map[string]any{"id": sysID, "name": e.pfSystemName(idx), "systemVersionName": v}})
	})
	mux.HandleFunc("GET /api/types/StoragePool/instances", func(w http.ResponseWriter, r *http.Request) {
		if odd := e.pfOddPools(pool); odd != nil {
			writeJSON(w, odd)
			return
		}
		writeJSON(w, []any{map[string]any{"id": pool, "name": "SP-SSD-1", "protectionDomainId": "pd01", "sparePercentage": pflexSparePct}})
	})
	mux.HandleFunc("GET /api/types/ProtectionDomain/instances", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "pd01", "name": "PD1", "protectionDomainState": "Active"}})
	})
	mux.HandleFunc("GET /api/types/Volume/instances", func(w http.ResponseWriter, r *http.Request) {
		if idx == 0 && e.Fault(FaultEmptyList) {
			writeJSON(w, []any{}) // as during an MDM switchover
			return
		}
		var list []any
		for n, v := range vols {
			if e.pfDeleted(v.id) { // -fault pflex-delete
				continue
			}
			var maps []any
			if n%10 != 0 && v.ancestor == "" { // every tenth volume is mapped to nothing
				maps = []any{map[string]any{"sdcId": fmt.Sprintf("sdc%04x%08x", idx, n%40), "sdcIp": fmt.Sprintf("10.2.%d.%d", idx, n%40+1)}}
				maps = append(maps, e.pfESXiMaps(idx, n, "")...)
				// Per-SDC I/O limits (3.x/4.x mappedSdcInfo): some capped, some 0 =
				// unlimited, the rest without the fields (not known). 5.x sends none.
				for i, mp := range maps {
					switch m := mp.(map[string]any); (n + i) % 5 {
					case 1:
						m["limitIops"], m["limitBwInMbps"] = 5000, 200
					case 2:
						m["limitIops"], m["limitBwInMbps"] = 0, 0
					}
				}
				e.pfAddLimit(idx, n, maps) // QoS page cases (pflexqos.go) on the first mapping
			}
			m := map[string]any{"id": v.id, "name": v.name, "sizeInKb": 104857600, "storagePoolId": pool, "volumeType": "ThinProvisioned",
				"vtreeId": "77" + v.id[2:], "mappedSdcInfo": maps}
			if v.ancestor != "" {
				m["volumeType"], m["ancestorVolumeId"], m["vtreeId"] = "Snapshot", v.ancestor, "77"+v.ancestor[2:]
			}
			e.pfOddVolume(idx, n, m)
			e.pfOddVolume2(idx, n, m)
			e.pfOddVolume3(idx, n, m)
			list = append(list, m)
		}
		list = append(list, e.pfBadVolumes(idx)...)
		list = append(list, e.pfDupVolume(idx, list)...)
		writeJSON(w, list)
	})
	mux.HandleFunc("GET /api/types/Sdc/instances", func(w http.ResponseWriter, r *http.Request) {
		var list []any
		for s := 0; s < 40; s++ {
			list = append(list, map[string]any{"id": fmt.Sprintf("sdc%04x%08x", idx, s), "name": fmt.Sprintf("lnx%02d%02d", idx, s), "sdcIp": fmt.Sprintf("10.2.%d.%d", idx, s+1), "osType": "Linux", "mdmConnectionState": "Connected"})
		}
		list = append(list, e.pfESXiSDCs(idx)...)
		e.pfOddList(idx, list)
		e.pfOddSDCs2(idx, list)
		writeJSON(w, list)
	})
	// 8 SDSs with 6 disks each in the one pool.
	mux.HandleFunc("GET /api/types/Sds/instances", func(w http.ResponseWriter, r *http.Request) {
		var list []any
		for s := 0; s < 8; s++ {
			list = append(list, map[string]any{"id": fmt.Sprintf("sds%04x%08x", idx, s), "name": fmt.Sprintf("sds-%02d-%02d", idx+1, s+1),
				"protectionDomainId": "pd01", "sdsState": "Normal", "mdmConnectionState": "Connected"})
		}
		writeJSON(w, list)
	})
	mux.HandleFunc("GET /api/types/Device/instances", func(w http.ResponseWriter, r *http.Request) {
		var list []any
		for s := 0; s < 8; s++ {
			for d := 0; d < 6; d++ {
				list = append(list, map[string]any{"id": fmt.Sprintf("dev%04x%04x%04x", idx, s, d), "name": fmt.Sprintf("/dev/nvme%dn1", d),
					"sdsId": fmt.Sprintf("sds%04x%08x", idx, s), "storagePoolId": pool, "maxCapacityInKb": pflexRawKb / 48})
			}
		}
		e.pfOddList(idx, list)
		writeJSON(w, list)
	})
	type pfSel struct {
		Type       string   `json:"type"`
		IDs        []string `json:"ids"`
		Properties []string `json:"properties"`
	}
	var pfStats func(list []pfSel) map[string]map[string]map[string]any
	mux.HandleFunc("POST /api/instances/querySelectedStatistics", func(w http.ResponseWriter, r *http.Request) {
		if e.PFNoBulk {
			http.NotFound(w, r)
			return
		}
		var q struct {
			SelectedStatisticsList []pfSel `json:"selectedStatisticsList"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var asked []string
		for _, s := range q.SelectedStatisticsList {
			asked = append(asked, s.IDs...)
		}
		if e.pfRefuseGone(w, idx, asked, false) {
			return
		}
		writeJSON(w, pfStats(q.SelectedStatisticsList))
	})
	// The per-type form: {ids, properties} in, id -> property -> value out.
	mux.HandleFunc("POST /api/types/{type}/instances/action/querySelectedStatistics", func(w http.ResponseWriter, r *http.Request) {
		var q pfSel
		json.NewDecoder(r.Body).Decode(&q)
		q.Type = r.PathValue("type")
		if e.pfRefuseGone(w, idx, q.IDs, false) {
			return
		}
		writeJSON(w, pfStats([]pfSel{q})[q.Type])
	})
	pfStats = func(list []pfSel) map[string]map[string]map[string]any {
		q := struct{ SelectedStatisticsList []pfSel }{list}
		now := time.Now().Unix()
		out := map[string]map[string]map[string]any{}
		for _, s := range q.SelectedStatisticsList {
			out[s.Type] = map[string]map[string]any{}
			for _, id := range s.IDs {
				if e.pfDeleted(id) { // a 3.6 gateway leaves a deleted volume out
					continue
				}
				props := map[string]any{}
				for _, p := range s.Properties {
					if s.Type == "VTree" { // space in use: 10% to 70% of the 100 GiB volume
						props[p] = 104857600 * (10 + fnvIdx(id, 61)) / 100
						continue
					}
					if s.Type == "StoragePool" {
						if v, ok := pflexPoolKb(idx, id, p); ok {
							props[p] = v
							continue
						}
					}
					if strings.Contains(p, "Kb") && !strings.Contains(p, "Bwc") {
						props[p] = 1 << 33
						if strings.HasPrefix(p, "degraded") || strings.HasPrefix(p, "failed") {
							props[p] = 0
						}
						continue
					}
					reb := e.rebuilding(idx)
					if strings.HasSuffix(p, "LatencyInMicrosec") {
						props[p] = 150 + 300*noise(id+p, now/60)
						if reb {
							props[p] = 3000 + 6000*noise(id+p, now/60)
						}
						continue
					}
					if strings.Contains(p, "Rebuild") || strings.Contains(p, "rebalance") {
						if reb && strings.Contains(p, "Rebuild") {
							n := int64(2000 + 2000*noise(id+p, now/60))
							props[p] = map[string]any{"numOccured": n, "numSeconds": 5, "totalWeightInKb": n * 256}
							continue
						}
						props[p] = map[string]any{"numOccured": 0, "numSeconds": 5, "totalWeightInKb": 0}
						continue
					}
					n := int64(1000 + 4000*noise(id+p, now/60))
					if s.Type == "Volume" && unmapped[id] {
						n = 0
					}
					if lim, hot := e.PFQoSHot(idx, id); hot && s.Type == "Volume" && (p == "userDataReadBwc" || p == "userDataWriteBwc") {
						n = int64(pfQoSHotIOPS(lim) * 5) // numSeconds 5
					} else if s.Type == "Volume" && (p == "userDataReadBwc" || p == "userDataWriteBwc") {
						n = int64(e.pfCoolIOPS(idx, id, float64(n)/5) * 5)
					}
					w := int64(8 + 400*noise(id, 0))
					if reb && strings.Contains(p, "Latency") {
						w = int64(3000 + 6000*noise(id+p, now/60))
					}
					props[p] = map[string]any{"numOccured": n, "numSeconds": 5, "totalWeightInKb": n * w}
				}
				out[s.Type][id] = props
				e.pfOddStats(idx, s.Type, id, props, len(vols) > 1 && id == vols[1].id, id == pool)
			}
		}
		return out
	}
	if h := e.pfConn3(idx, mux); h != nil { // faults_conn3.go
		return h
	}
	if h := e.pfExpiring(idx, mux); h != nil {
		return h
	}
	if h := e.pfGaps(idx, mux); h != nil { // MDM cluster, SDS maintenance, disk errors (dellgaps.go)
		return h
	}
	return mux
}

// The one pool of each system: 16 TiB raw on 8 SDSs (2 TiB each), 13% spare
// (just over one SDS), so one SDS down is survivable unless the system rebuilds.
const (
	pflexRawKb    = int64(1) << 34
	pflexSparePct = 13
)

// pflexPoolKb is a pool's capacity in KB, raw (both mirror copies) and net
// (one copy), like the gateway reports it: 13% spare, 35-90% used; every
// tenth system (3, 13) has a pool at 97% so Home shows a full pool.
// pfESXiMaps maps volume n of system idx to every ESXi SDC of the system
// when it is a datastore or RDM on ESXi (n < pfOnESXi), as the site does:
// the ESXi host sees a PowerFlex volume because its SDC has it mapped.
func (e *Estate) pfESXiMaps(idx, n int, hostType string) []any {
	if n >= pfOnESXi || idx >= len(e.PFESXi) {
		return nil
	}
	var out []any
	for i := range e.PFESXi[idx] {
		m := map[string]any{"sdcId": PFESXiSDCID(idx, i), "sdcIp": fmt.Sprintf("10.3.%d.%d", idx, i+1)}
		if hostType != "" {
			m["hostType"] = hostType
		}
		out = append(out, m)
	}
	return out
}

// pfESXiSDCs are the ESXi hosts running this system's SDC (osType Esx).
func (e *Estate) pfESXiSDCs(idx int) []any {
	if idx >= len(e.PFESXi) {
		return nil
	}
	var out []any
	for i, h := range e.PFESXi[idx] {
		out = append(out, map[string]any{"id": PFESXiSDCID(idx, i), "name": h.Name, "sdcIp": fmt.Sprintf("10.3.%d.%d", idx, i+1),
			"osType": "Esx", "mdmConnectionState": "Connected", "hostType": "SdcHost"})
		out[len(out)-1].(map[string]any)["mdmConnectionState"] = e.simSDCState(idx, i) // faults_arrays.go
	}
	return out
}

func pflexPoolKb(idx int, id, prop string) (int64, bool) {
	const raw = pflexRawKb
	spare := raw * pflexSparePct / 100
	f := 0.35 + 0.55*noise(id+"/cap", 0)
	if idx%10 == 3 {
		f = 0.97
	}
	inUse := int64(f * float64(raw-spare))
	switch prop {
	case "maxCapacityInKb":
		return raw, true
	case "capacityInUseInKb":
		return inUse, true
	case "netCapacityInUseInKb":
		return inUse / 2, true
	case "netUnusedCapacityInKb", "capacityAvailableForVolumeAllocationInKb":
		return (raw - spare - inUse) / 2, true
	}
	return 0, false
}

// ---------------------------------------------------------------- OpenShift

// OpenShift serves cluster idx: PVs on PowerMax and PowerFlex, and pods.
func (e *Estate) openShiftBase(idx int) http.Handler {
	type pv struct {
		name, handle, driver, ns, claim, phase, class string
		attrs                                         map[string]string // CSI volumeAttributes (Trident)
	}
	var pvs []pv
	for p := 0; p < e.Scale.PVsPerOCP; p++ {
		x := pv{name: fmt.Sprintf("pvc-%d-%05d", idx, p), ns: fmt.Sprintf("ns%03d", p%300), claim: fmt.Sprintf("data-%05d", p), phase: "Bound"}
		switch ocpBackend(p) { // placeOCP chose the device or volume
		case "pmax":
			d := e.ocpDev[idx][p]
			x.driver, x.handle = "csi-powermax.dellemc.com", fmt.Sprintf("csi-ocp%d-pmax-%08x-%s-%s", idx, p, e.ArrayIDs[d.Array], d.ID)
		case "pflex":
			r := e.ocpPF[idx][p]
			x.driver, x.handle = "csi-vxflexos.dellemc.com", PFSystemID(r.sys)+"-"+PFVolumeID(r.sys, r.vol)
		case "trident": // Trident on ONTAP: ontap-san with NVMe/TCP, or ontap-nas
			uuid := fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", idx, p/65536, p%4096, idx, p)
			x.driver, x.handle = "csi.trident.netapp.io", "pvc-"+uuid
			x.attrs = map[string]string{"backendUUID": fmt.Sprintf("0d6f9b3e-0000-4000-8000-%012x", idx), "name": x.handle,
				"internalName": "trident_pvc_" + strings.ReplaceAll(uuid, "-", "_"), "protocol": "block"}
			x.class = "ontap-san-nvme"
			if p%10 == 7 {
				x.attrs["protocol"], x.class = "file", "ontap-nas"
			}
		}
		if p%50 == 0 {
			x.phase = "Released"
		}
		pvs = append(pvs, x)
	}
	for _, v := range e.VASTs { // VAST CSI PVs (block and NFS), after the others: their indexes stay
		for _, c := range v.PVCs {
			if c.OCP == idx {
				pvs = append(pvs, pv{name: c.PV, handle: c.Handle, driver: c.Driver, ns: c.NS, claim: c.Claim, phase: "Bound", class: c.Class, attrs: c.Attrs})
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		if e.ocpClusterFault(w, r, idx) {
			return
		}
		writeJSON(w, map[string]string{"gitVersion": "v1.29.8+f10c92d"})
	})
	page := func(r *http.Request, n int) (from, to int, next string) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = n
		}
		from, _ = strconv.Atoi(r.URL.Query().Get("continue"))
		to = min(n, from+limit)
		if to < n {
			next = strconv.Itoa(to)
		}
		return
	}
	mux.HandleFunc("GET /api/v1/persistentvolumes", func(w http.ResponseWriter, r *http.Request) {
		if e.ocpListFault(w, r, idx) {
			return
		}
		from, to, next := page(r, len(pvs))
		var items []any
		for i, p := range pvs[from:to] {
			if gone, kept := e.pvGone(p.handle); gone { // -fault pflex-delete: the PVC was deleted
				if !kept {
					continue
				}
				p.phase = "Released"
			}
			items = append(items, map[string]any{"metadata": map[string]any{"name": p.name},
				"spec": map[string]any{"capacity": map[string]any{"storage": pvcSize(from + i).q}, "storageClassName": cmp.Or(p.class, "sc-"+p.driver[:9]),
					"claimRef": map[string]any{"namespace": p.ns, "name": p.claim}, "csi": map[string]any{"driver": p.driver, "volumeHandle": p.handle, "volumeAttributes": p.attrs}},
				"status": map[string]any{"phase": p.phase}})
		}
		e.ocpPVFault(idx, from, items)
		e.ocpPVFault2(from, items)
		writeJSON(w, map[string]any{"kind": "PersistentVolumeList", "metadata": map[string]any{"continue": next}, "items": items})
	})
	// The cluster's Thanos querier on the same address (docs/capacity-surge.md):
	// kubelet_volume_stats_used_bytes and _capacity_bytes of the bound claims.
	mux.HandleFunc("GET /api/v1/query", func(w http.ResponseWriter, r *http.Request) {
		var thanosDone bool
		if w, thanosDone = e.ocpThanosFault3(w, idx); thanosDone {
			return
		}
		if e.ocpNodeQuery(w, r, idx) { // node-exporter: node paths and latency (faults_ocp_nodes.go)
			return
		}
		q := r.URL.Query().Get("query")
		used := strings.Contains(q, "kubelet_volume_stats_used_bytes")
		if !used && !strings.Contains(q, "kubelet_volume_stats_capacity_bytes") {
			writeJSON(w, map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": []any{}}})
			return
		}
		now := float64(time.Now().Unix())
		var res []any
		for i, p := range pvs {
			if p.phase != "Bound" {
				continue
			}
			z := pvcSize(i)
			v := z.bytes
			if used {
				v = z.bytes * pvcFill(i)
			}
			res = append(res, map[string]any{"metric": map[string]string{"namespace": p.ns, "persistentvolumeclaim": p.claim},
				"value": []any{now, strconv.FormatFloat(math.Round(v), 'f', 0, 64)}})
		}
		e.ocpThanosFault(idx, res)
		if e.ocpThanosFault2(w, r, idx, &res) {
			return
		}
		writeJSON(w, map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": res}})
	})
	mux.HandleFunc("GET /apis/storage.k8s.io/v1/storageclasses", func(w http.ResponseWriter, r *http.Request) {
		if e.ocpListFault(w, r, idx) {
			return
		}
		writeJSON(w, ocpStorageClasses())
	})
	mux.HandleFunc("GET /api/v1/pods", func(w http.ResponseWriter, r *http.Request) {
		if e.ocpListFault(w, r, idx) {
			return
		}
		from, to, next := page(r, len(pvs))
		var items []any
		for _, p := range pvs[from:to] {
			if p.phase != "Bound" {
				continue
			}
			items = append(items, map[string]any{"metadata": map[string]any{"name": p.claim + "-pod", "namespace": p.ns},
				"spec":   map[string]any{"volumes": []any{map[string]any{"name": "d", "persistentVolumeClaim": map[string]any{"claimName": p.claim}}}},
				"status": map[string]any{"phase": "Running"}})
		}
		e.ocpPodNodes(idx, items) // spec.nodeName (faults_ocp_nodes.go)
		writeJSON(w, map[string]any{"kind": "PodList", "metadata": map[string]any{"continue": next}, "items": items})
	})
	mux.HandleFunc("GET /api/v1/nodes", e.ocpNodes(idx)) // faults_ocp_nodes.go
	return e.ocpOAuth(idx, mux)
}

type pvcSz struct {
	q     string
	bytes float64
}

// pvcSize of PV p: most claims are 100 GiB, one in 15 is 1 TiB.
func pvcSize(p int) pvcSz {
	if p%15 == 11 {
		return pvcSz{"1Ti", 1 << 40}
	}
	return pvcSz{"100Gi", 100 << 30}
}

// pvcFill is how full PV p's filesystem is: 20-80%, one in 20 over 92%,
// and every other 1 TiB claim under 3% (a reclaim hint).
func pvcFill(p int) float64 {
	k := strconv.Itoa(p)
	switch {
	case p%20 == 9:
		return 0.92 + 0.07*noise(k+"/f2", 0)
	case p%30 == 11:
		return 0.01 + 0.02*noise(k+"/f3", 0)
	}
	return 0.2 + 0.6*noise(k+"/f4", 0)
}

// SimSGLevel is the service level the simulated Unisphere gives a storage
// group: mostly Diamond and Gold, some Optimized (no target), a few Platinum.
func SimSGLevel(sg string) string {
	return []string{"Diamond", "Gold", "Optimized", "Diamond", "Platinum", "Gold", "Optimized", "Diamond"}[fnvIdx(sg, 8)]
}
