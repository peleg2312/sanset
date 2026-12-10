package sim

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Aria ESXi hosts (aria hosts.go): every instance lists the HostSystems of
// its vCenters with their path properties and instanced HBA and per-LUN
// stats. One host in 97 has fewer active paths than paths; one HBA (vmhba3
// of AriaSlowHBA's host) is slow. Every third host is named short ("esx0003")
// in Aria while kuparashit has the FQDN.

// FaultAriaHostKeysVariant: the host keys are spelled the other way
// ("configuration|storagedevice|...", "StorageAdapter:vmhba2|Port_WWN",
// "StorageAdapter:vmhba2|TotalReadLatency_average") and per-LUN disk
// metrics are off (as in Aria's default policy).
const FaultAriaHostKeysVariant = "aria-host-keys-variant"

func init() { FaultModes = append(FaultModes, FaultAriaHostKeysVariant) }

// AriaHostID is a host's Aria resource id.
func AriaHostID(h *Host) string { return simUUID("host/" + h.VC + "/" + h.Name) }

// ariaHostName is the name Aria shows: short for every third host.
func ariaHostName(i int, h *Host) string {
	if i%3 == 2 {
		s, _, _ := strings.Cut(h.Name, ".")
		return s
	}
	return h.Name
}

// AriaInactiveHost says whether host i has fewer active paths than paths.
func AriaInactiveHost(i int) bool { return i%97 == 5 }

// AriaSlowHBA is the host and adapter whose HBA latency is high.
func (e *Estate) AriaSlowHBA() (host, hba string) {
	if len(e.Hosts) == 0 {
		return "", ""
	}
	return e.Hosts[len(e.Hosts)/2].Name, "vmhba3"
}

type ariaHostIdx struct {
	once sync.Once
	byID map[string]int // Aria id -> index in e.Hosts
	luns []map[string]bool
}

var ariaHostsOf sync.Map // *Estate -> *ariaHostIdx

func (e *Estate) ariaHostIndex() *ariaHostIdx {
	v, _ := ariaHostsOf.LoadOrStore(e, &ariaHostIdx{})
	x := v.(*ariaHostIdx)
	x.once.Do(func() {
		x.byID = make(map[string]int, len(e.Hosts))
		x.luns = make([]map[string]bool, len(e.Hosts))
		for i, h := range e.Hosts {
			x.byID[AriaHostID(h)] = i
			x.luns[i] = make(map[string]bool, len(h.LUNs))
			for _, n := range h.LUNs {
				x.luns[i][n] = true
			}
		}
	})
	return x
}

// ariaHostsFor are the indexes of the hosts Aria instance idx collects.
func (e *Estate) ariaHostsFor(idx int) []int {
	var out []int
	for i, h := range e.Hosts {
		n, _ := strconv.Atoi(strings.TrimPrefix(h.VC, "vc"))
		if n%e.Scale.Arias == idx {
			out = append(out, i)
		}
	}
	return out
}

// ariaHostList serves a page of HostSystem resources.
func (e *Estate) ariaHostList(w http.ResponseWriter, idx, page, size int, ident func(kind, value string) map[string]any) {
	hosts := e.ariaHostsFor(idx)
	var list []any
	for k := page * size; k < min(len(hosts), (page+1)*size); k++ {
		i := hosts[k]
		h := e.Hosts[i]
		list = append(list, map[string]any{"identifier": AriaHostID(h),
			"resourceKey": map[string]any{"name": ariaHostName(i, h), "adapterKindKey": "VMWARE", "resourceKindKey": "HostSystem",
				"resourceIdentifiers": []any{ident("VMEntityName", ariaHostName(i, h)), ident("VMEntityObjectID", fmt.Sprintf("host-%d", 100+i)), ident("VMEntityVCID", VCID(h.VC))}},
			"resourceStatusStates": []any{map[string]any{"resourceStatus": "DATA_RECEIVING", "resourceState": "STARTED"}}})
	}
	writeJSON(w, map[string]any{"pageInfo": map[string]any{"totalCount": len(hosts), "page": page, "pageSize": size}, "resourceList": list})
}

// host key spellings
func (e *Estate) ariaHostSpell() (paths, active, policy, ad string, wwn string, hba []string) {
	if e.Fault(FaultAriaHostKeysVariant) {
		return "configuration|storagedevice|plugstoretopology|numberofpath", "configuration|storagedevice|multipathinfo|numberofactivepath",
			"configuration|storagedevice|multipathinfo|multipathpolicy", "StorageAdapter", "Port_WWN",
			[]string{"TotalReadLatency_average", "TotalWriteLatency_average", "NumberReadAveraged_average", "NumberWriteAveraged_average", "QueueLatency_average"}
	}
	return "config|storageDevice|plugStoreTopology|numberofPath", "config|storageDevice|multipathInfo|numberofActivePath",
		"config|storageDevice|multipathInfo|multipathPolicy", "storageAdapter", "port_WWN",
		[]string{"totalReadLatency_average", "totalWriteLatency_average", "numberReadAveraged_average", "numberWriteAveraged_average", "queueLatency_average"}
}

var ariaDiskStats = []string{"deviceLatency_average", "kernelLatency_average", "queueLatency_average", "totalLatency_average",
	"maxQueueDepth_average"} // queue depth: faults_hostfab.go

// ariaHostProps are host i's properties (name -> value).
func (e *Estate) ariaHostProps(i int) map[string]string {
	h := e.Hosts[i]
	pk, ak, pol, ad, wwn, _ := e.ariaHostSpell()
	paths := 4 * len(h.LUNs) // 2 HBAs x 2 array ports
	active := paths
	if AriaInactiveHost(i) {
		active = paths - len(h.LUNs) // one HBA's paths to one port dead
	}
	return map[string]string{pk: strconv.Itoa(paths), ak: strconv.Itoa(active), pol: "VMW_PSP_RR",
		ad + ":vmhba0|" + wwn: "", ad + ":vmhba2|" + wwn: h.HBA[0], ad + ":vmhba3|" + wwn: h.HBA[1]}
}

// ariaHostProperties serves GET resources/{id}/properties for a host;
// false when the id is not a host.
func (e *Estate) ariaHostProperties(w http.ResponseWriter, r *http.Request) {
	i, ok := e.ariaHostIndex().byID[r.PathValue("id")]
	if !ok {
		writeJSON(w, map[string]any{"resourceId": r.PathValue("id"), "property": []any{}})
		return
	}
	var props []any
	for k, v := range e.ariaHostProps(i) {
		props = append(props, map[string]string{"name": k, "value": v})
	}
	writeJSON(w, map[string]any{"resourceId": r.PathValue("id"), "property": props})
}

// ariaHostPropsLatest serves POST resources/properties/latest/query.
func (e *Estate) ariaHostPropsLatest(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ResourceIDs  []string `json:"resourceIds"`
		PropertyKeys []string `json:"propertyKeys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	want := map[string]bool{}
	for _, k := range q.PropertyKeys {
		want[k] = true
	}
	ts := time.Now().Truncate(step).UnixMilli()
	var values []any
	for _, id := range q.ResourceIDs {
		i, ok := e.ariaHostIndex().byID[id]
		if !ok {
			continue
		}
		var cs []any
		for k, v := range e.ariaHostProps(i) {
			if want[k] {
				cs = append(cs, map[string]any{"statKey": k, "timestamps": []int64{ts}, "values": []string{v}})
			}
		}
		values = append(values, map[string]any{"resourceId": id, "property-contents": map[string]any{"property-content": cs}})
	}
	writeJSON(w, map[string]any{"values": values})
}

// ariaHostStatKeys serves GET resources/{id}/statkeys for a host; false
// when the id is not one.
func (e *Estate) ariaHostStatKeys(w http.ResponseWriter, r *http.Request) bool {
	i, ok := e.ariaHostIndex().byID[r.PathValue("id")]
	if !ok {
		return false
	}
	_, _, _, ad, _, hba := e.ariaHostSpell()
	var out []any
	for _, a := range []string{"vmhba2", "vmhba3"} {
		for _, s := range hba {
			out = append(out, map[string]string{"key": ad + ":" + a + "|" + s})
		}
	}
	if !e.Fault(FaultAriaHostKeysVariant) {
		for _, n := range e.Hosts[i].LUNs {
			for _, s := range ariaDiskStats {
				out = append(out, map[string]string{"key": "disk:" + n + "|" + s})
			}
		}
	}
	writeJSON(w, map[string]any{"stat-key": out})
	return true
}

// ariaHostStats answers a stats query's keys for a host; false when the id
// is not one.
func (e *Estate) ariaHostStats(id string, keys []string, begin, end int64, last time.Time, values *[]any) bool {
	x := e.ariaHostIndex()
	i, ok := x.byID[id]
	if !ok {
		return false
	}
	_, _, _, ad, _, hba := e.ariaHostSpell()
	okStat := map[string]bool{}
	for _, s := range hba {
		okStat[s] = true
	}
	slowHost, slowHBA := e.AriaSlowHBA()
	var stats []any
	for _, k := range keys {
		g, stat, _ := strings.Cut(k, "|")
		grp, inst, _ := strings.Cut(g, ":")
		var base float64
		switch {
		case grp == ad && okStat[stat] && (inst == "vmhba2" || inst == "vmhba3"):
			base = 0.4 + 0.8*noise(id+k, 0)
			if strings.HasPrefix(strings.ToLower(stat), "number") {
				base = 200 + 800*noise(id+k, 0)
			} else if e.Hosts[i].Name == slowHost && inst == slowHBA {
				base *= 30
			}
		case grp == "disk" && !e.Fault(FaultAriaHostKeysVariant) && x.luns[i][inst]:
			switch stat {
			case "deviceLatency_average", "totalLatency_average":
				base = 0.8 + 2*noise(id+k, 0)
			case "kernelLatency_average", "queueLatency_average":
				base = 0.02 + 0.05*noise(id+k, 0)
			case "maxQueueDepth_average":
				base = lunQueueDepth
			default:
				continue
			}
			base = e.hostFabDisk(i, inst, stat, base) // faults_hostfab.go
		default:
			continue
		}
		var ts []int64
		var data []float64
		for t := time.UnixMilli(begin).Truncate(step).Add(step); !t.After(time.UnixMilli(end)) && !t.After(last); t = t.Add(step) {
			v := base * (0.9 + 0.2*noise(id+k, t.Unix()))
			ts, data = append(ts, t.UnixMilli()), append(data, math.Round(v*100)/100)
		}
		stats = append(stats, map[string]any{"statKey": map[string]string{"key": k}, "timestamps": ts, "data": data})
	}
	*values = append(*values, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": stats}})
	return true
}
