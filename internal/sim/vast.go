package sim

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// VAST Data clusters (VMS REST API, internal/sources/vast). Each cluster
// answers like a different release, so SANset's auto-detection is tested:
//
//	vast-01: VMS 5.x, /api/latest and /api/v5, JWT from /token/, paged answers,
//	         blockmappings, metric catalogue, ad hoc analytics for every type
//	         (latency in µs, bandwidth in bytes/s).
//	vast-02: VMS 4.x, /api only, basic auth, plain arrays, no block mapping
//	         collection (per-host volume lists), no catalogue, ad hoc analytics
//	         refuse views and volumes (monitors/topn), bandwidth in MB/s.
//	vast-03: VMS 5.3, /api/v7, API token only, ids comma-joined, ms latency.
//
// Each cluster's block volumes: a few are ESXi datastores and RDMs of one
// ESXi cluster (eui.<NGUID>; vast-02's hosts print it byte-swapped), some
// are mapped to OpenShift nodes, the rest to nothing. One volume per cluster
// is slow: its VMs get a VAST cause.

// SimVAST is one simulated VAST cluster.
type SimVAST struct {
	Name     string
	ESXi     string // the ESXi cluster that uses it
	ESXiHost []string
	Vols     []SimVASTVol
	PVCs     []SimVASTPVC // OpenShift PVs on it (addVASTPVCs)
}

// SimVASTVol is one block volume.
type SimVASTVol struct {
	ID, Name, NGUID, View string
	Size                  int64
	Hosts                 []string // block host names
	Slow                  bool
}

// VASTName is the source and cluster name of VAST cluster k.
func VASTName(k int) string { return fmt.Sprintf("vast-%02d", k+1) }

// VASTToken is the API token vast-03 takes (sansim writes it to a file).
const VASTToken = "sim-vast-api-token"

func vastNGUID(k, v int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("sansim-vast/%d/%d", k, v)))
	b := sum[:16]
	b[0] = b[0]&0x0f | 0xd0 // never looks like an NAA (6...) or a PowerFlex system id
	return hex.EncodeToString(b)
}

// swapEUI is the NGUID printed RFC 4122 byte-swapped (first three groups).
func swapEUI(h string) string {
	b, _ := hex.DecodeString(h)
	for _, r := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
		for i, j := r[0], r[1]-1; i < j; i, j = i+1, j-1 {
			b[i], b[j] = b[j], b[i]
		}
	}
	return hex.EncodeToString(b)
}

// vastOnESXi: volumes per VAST cluster that ESXi uses (4 datastores, 2 RDMs).
const vastOnESXi = 6

// addVAST places the VAST clusters. Draws no random numbers; runs after
// the rest so every other object keeps its id. Adds VMs named
// vast-app-<cluster>-<n> on the VAST datastores (the rest of the estate is
// unchanged).
func (e *Estate) addVAST(clusters []string, clusterHosts map[string][]*Host, clusterLUNs map[string][]string) {
	s := e.Scale
	for k := 0; k < s.VAST && len(clusters) > 0; k++ {
		cl := clusters[(k*11+5)%len(clusters)]
		hs := clusterHosts[cl]
		x := SimVAST{Name: VASTName(k), ESXi: cl}
		for _, h := range hs {
			x.ESXiHost = append(x.ESXiHost, h.Name)
		}
		for v := 0; v < max(s.VASTVolumes, vastOnESXi); v++ {
			vol := SimVASTVol{ID: strconv.Itoa(k*100000 + v + 1), NGUID: vastNGUID(k, v), View: fmt.Sprintf("/block/ss-%02d", k+1), Size: int64(1+v%8) << 40}
			switch {
			case v < vastOnESXi:
				vol.Name = fmt.Sprintf("%s-esx-%02d", cl, v+1)
				vol.Hosts = x.ESXiHost
				vol.Slow = v == 1
			case v%3 == 0:
				vol.Name = fmt.Sprintf("pvc-%08x", v*7919+k)
				vol.Hosts = []string{fmt.Sprintf("ocp-worker-%02d", v%12+1)}
			default:
				vol.Name = fmt.Sprintf("vol-%03d", v)
			}
			x.Vols = append(x.Vols, vol)
		}
		e.addVASTPVCs(&x, k)
		vc := hs[0].VC
		for v := 0; v < vastOnESXi; v++ {
			id := "eui." + x.Vols[v].NGUID
			if k%3 == 1 {
				id = "eui." + swapEUI(x.Vols[v].NGUID)
			}
			clusterLUNs[cl] = append(clusterLUNs[cl], id)
			if v >= 4 {
				continue // RDMs
			}
			ds := fmt.Sprintf("%s-VA%02d", cl, v+1)
			e.DS[vc] = append(e.DS[vc], dsInfo{Name: ds, NAA: id, Cluster: "DSC-" + cl + "-VAST", Size: x.Vols[v].Size})
			for n := 0; n < 3; n++ {
				h := hs[(v*3+n)%len(hs)]
				vm := &VM{VC: vc, Name: fmt.Sprintf("vast-app-%02d-%d", k+1, v*3+n+1), Host: h.Name, Datastore: ds, Array: h.Array}
				if n == 0 && v < 2 { // two VMs with a VAST RDM each
					rdm := "eui." + x.Vols[4+v].NGUID
					if k%3 == 1 {
						rdm = "eui." + swapEUI(x.Vols[4+v].NGUID)
					}
					vm.RDMs = []string{rdm}
				}
				e.VMs = append(e.VMs, vm)
			}
		}
		e.VASTs = append(e.VASTs, x)
	}
}

// VASTVMs is how many VMs addVAST adds per VAST cluster (on its datastores).
const VASTVMs = 4 * 3

// ExtraVMs are the VMs the estate has beyond Scale.VMs (the VAST ones).
func (s Scale) ExtraVMs() int { return s.VAST * VASTVMs }

// VAST serves VAST cluster k.
func (e *Estate) VAST(k int) http.Handler {
	x := e.VASTs[k]
	release := k % 3 // 0: 5.x, 1: 4.x, 2: 5.3 token-only
	roots := map[int][]string{0: {"/api/latest", "/api/v5", "/api"}, 1: {"/api"}, 2: {"/api/v7", "/api"}}[release]
	paged := release != 1
	hostID := map[string]int{}
	var hostNames []string
	for _, v := range x.Vols {
		for _, h := range v.Hosts {
			if _, ok := hostID[h]; !ok {
				hostID[h] = len(hostNames) + 1
				hostNames = append(hostNames, h)
			}
		}
	}
	auth := func(r *http.Request) bool {
		a := r.Header.Get("Authorization")
		switch release {
		case 0:
			return a == "Bearer sim-vast-jwt"
		case 1:
			u, p, ok := r.BasicAuth()
			return ok && u == "sim" && p != ""
		}
		return a == "Api-Token "+VASTToken
	}
	page := func(w http.ResponseWriter, r *http.Request, items []map[string]any) {
		if !paged {
			writeJSON(w, items)
			return
		}
		q := r.URL.Query()
		n, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("page_size"))
		if n < 1 {
			n = 1
		}
		if size < 1 {
			size = 100
		}
		lo, hi := min((n-1)*size, len(items)), min(n*size, len(items))
		var next any
		if hi < len(items) {
			next = fmt.Sprintf("%s?page=%d", r.URL.Path, n+1)
		}
		writeJSON(w, map[string]any{"count": len(items), "next": next, "previous": nil, "results": items[lo:hi]})
	}
	tb := func(b int64) float64 { return math.Round(float64(b)/1e12*1000) / 1000 }
	cnodes := []string{"cnode-1", "cnode-2", "cnode-3", "cnode-4"}
	views := []map[string]any{
		{"id": 1, "path": "/", "protocols": []string{"NFS"}, "tenant_name": "default", "logical_capacity": 1 << 40},
		{"id": 2, "path": "/nfs/home", "alias": "home", "protocols": []string{"NFS", "SMB"}, "tenant_name": "default", "logical_capacity": 30 << 40},
		{"id": 3, "path": "/s3/ml-data", "bucket": "ml-data", "protocols": []string{"S3"}, "tenant_name": "ai", "logical_capacity": 80 << 40},
		{"id": 4, "path": fmt.Sprintf("/block/ss-%02d", k+1), "protocols": []string{"BLOCK"}, "tenant_name": "default"},
		{"id": 5, "path": "/k8s", "protocols": []string{"NFS"}, "tenant_name": "default", "logical_capacity": 2 << 40},
	}
	pvQuotas := []map[string]any{}
	slowView := map[string]bool{}
	for _, p := range x.PVCs {
		if p.Path == "" {
			continue
		}
		if p.ViewID > 0 {
			views = append(views, map[string]any{"id": p.ViewID, "path": p.Path, "protocols": []string{"NFS"}, "tenant_name": "default", "logical_capacity": 20 << 30})
			if p.Slow {
				slowView[strconv.Itoa(p.ViewID)] = true
			}
		}
		pvQuotas = append(pvQuotas, map[string]any{"id": p.QuotaID, "name": p.PV, "path": p.Path, "tenant_name": "default", "hard_limit": 100 << 30, "used_effective_capacity": 20 << 30})
	}
	setVASTViewQoS(k, release, views)
	mux := http.NewServeMux()
	for _, root := range roots {
		mux.HandleFunc("POST "+root+"/token/", func(w http.ResponseWriter, r *http.Request) {
			if release != 0 {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, map[string]string{"access": "sim-vast-jwt", "refresh": "sim-vast-refresh"})
		})
		mux.HandleFunc("GET "+root+"/{coll}/", func(w http.ResponseWriter, r *http.Request) {
			if !auth(r) {
				w.WriteHeader(http.StatusUnauthorized)
				writeJSON(w, map[string]string{"detail": "Authentication credentials were not provided."})
				return
			}
			switch coll := r.PathValue("coll"); coll {
			case "clusters":
				used := int64(0)
				for _, v := range x.Vols {
					used += v.Size / 3
				}
				c := map[string]any{"id": 1, "name": x.Name, "guid": fmt.Sprintf("7d1c%028x", k), "psnt": fmt.Sprintf("VA%06d", 4100+k),
					"state": "ONLINE", "drr": 3.1 + float64(k)/10}
				phys := int64(2) << 50
				if release == 1 {
					c["sw_version"] = "4.7.0.53"
					c["usable_capacity_tb"], c["physical_space_in_use_tb"], c["logical_space_in_use_tb"] = tb(phys), tb(used/3), tb(used)
					c["rd_bw"], c["wr_bw"], c["rd_iops"], c["wr_iops"] = 900.0, 450.0, 40000.0, 20000.0 // MB/s
				} else {
					c["sw_version"] = map[int]string{0: "5.1.0.120", 2: "5.3.1.10"}[release]
					c["usable_capacity"], c["physical_space_in_use"], c["logical_space"], c["logical_space_in_use"] = phys, used/3, phys*3, used
				}
				page(w, r, []map[string]any{c})
			case "cnodes", "dnodes":
				var items []map[string]any
				for i, n := range cnodes {
					st := "ACTIVE"
					if coll == "dnodes" {
						n = strings.Replace(n, "cnode", "dnode", 1)
						if k == 0 && i == 3 {
							st = "FAILED" // one DNode down on vast-01
						}
					}
					items = append(items, map[string]any{"id": i + 1, "name": n, "mgmt_ip": fmt.Sprintf("10.%d.%d.%d", 40+k, map[string]int{"cnodes": 1, "dnodes": 2}[coll], i+10), "state": st})
				}
				page(w, r, items)
			case "tenants":
				page(w, r, []map[string]any{{"id": 1, "name": "default"}, {"id": 2, "name": "ai"}})
			case "vippools":
				page(w, r, []map[string]any{{"id": 1, "name": "data", "role": "PROTOCOLS"}})
			case "views":
				page(w, r, views)
			case "qospolicies":
				page(w, r, vastQoSPolicies(release))
			case "quotas":
				page(w, r, append([]map[string]any{{"id": 1, "name": "home", "path": "/nfs/home", "tenant_name": "default", "hard_limit": 40 << 40, "used_effective_capacity": 30 << 40},
					{"id": 2, "name": "ml", "path": "/s3/ml-data", "tenant_name": "ai", "hard_limit": 85 << 40, "used_effective_capacity": 80 << 40}}, pvQuotas...))
			case "metrics":
				if release != 0 {
					http.NotFound(w, r)
					return
				}
				var items []map[string]any
				for _, t := range []string{"cluster", "cnode", "view", "volume"} {
					for _, m := range []string{"rd_iops", "wr_iops", "rd_bw", "wr_bw", "rd_latency", "wr_latency", "rd_md_iops"} {
						items = append(items, map[string]any{"fqn": "ProtoMetrics,proto_name=ProtoCommon," + m, "object_type": t})
					}
				}
				page(w, r, items)
			case "volumes":
				want := r.URL.Query().Get("block_hosts__id")
				var items []map[string]any
				for _, v := range x.Vols {
					if want != "" {
						ok := false
						for _, h := range v.Hosts {
							ok = ok || strconv.Itoa(hostID[h]) == want
						}
						if !ok {
							continue
						}
					}
					m := map[string]any{"id": json1(v.ID), "name": v.Name, "nguid": v.NGUID, "size": v.Size, "view_id": 4, "tenant_name": "default",
						"state": "CREATED", "mapped_block_host_count": len(v.Hosts), "uuid": fmt.Sprintf("%s-%s-%s-%s-%s", v.NGUID[:8], v.NGUID[8:12], v.NGUID[12:16], v.NGUID[16:20], v.NGUID[20:])}
					if release == 2 {
						m["nguid"] = strings.ToUpper(v.NGUID[:8]) + "-" + v.NGUID[8:] // another spelling
						m["capacity"] = v.Size / 4
					}
					items = append(items, m)
				}
				page(w, r, items)
			case "blockhosts":
				var items []map[string]any
				for i, h := range hostNames {
					nqn := "nqn.2014-08.org.nvmexpress:uuid:" + vastNGUID(k, 9000+i)
					if strings.HasPrefix(h, "esx") {
						nqn = "nqn.2014-08.com.vmware:nvme:" + strings.TrimSuffix(h, ".corp.local")
					}
					n := 0
					for _, v := range x.Vols {
						for _, vh := range v.Hosts {
							if vh == h {
								n++
							}
						}
					}
					items = append(items, map[string]any{"id": hostID[h], "name": strings.TrimSuffix(h, ".corp.local"), "nqn": nqn, "tenant_name": "default", "mapped_volume_count": n})
				}
				page(w, r, items)
			case "blockmappings":
				if release != 0 {
					http.NotFound(w, r)
					return
				}
				var items []map[string]any
				for _, v := range x.Vols {
					for _, h := range v.Hosts {
						items = append(items, map[string]any{"id": len(items) + 1, "volume": map[string]any{"id": json1(v.ID), "name": v.Name}, "block_host": map[string]any{"id": hostID[h], "name": h}})
					}
				}
				page(w, r, items)
			default:
				http.NotFound(w, r)
			}
		})
		mux.HandleFunc("GET "+root+"/monitors/ad_hoc_query/", func(w http.ResponseWriter, r *http.Request) {
			if !auth(r) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			e.vastAdHoc(w, r, k, x, release, cnodes, views, slowView)
		})
		mux.HandleFunc("GET "+root+"/monitors/topn/", func(w http.ResponseWriter, r *http.Request) {
			if !auth(r) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			q := r.URL.Query()
			var rows []map[string]any
			now := time.Now().Unix()
			if q.Get("key") == "volume" {
				for _, v := range x.Vols {
					if len(v.Hosts) == 0 {
						continue
					}
					lat := vastLat(v, now)
					rows = append(rows, map[string]any{"id": json1(v.ID), "name": v.Name, "rd_iops": 800.0, "wr_iops": 400.0, "rd_bw": 12.5, "wr_bw": 6.2, "rd_latency": lat * 0.7, "wr_latency": lat})
				}
			} else {
				for _, vw := range views {
					rows = append(rows, map[string]any{"id": vw["id"], "name": vw["path"], "rd_iops": 300.0, "wr_iops": 100.0, "rd_latency": 400.0, "wr_latency": 600.0})
				}
			}
			if n, _ := strconv.Atoi(q.Get("count")); n > 0 && len(rows) > n {
				rows = rows[:n]
			}
			writeJSON(w, map[string]any{"type": q.Get("type"), "data": rows})
		})
	}
	return mux
}

func json1(id string) any {
	if n, err := strconv.Atoi(id); err == nil {
		return n
	}
	return id
}

// vastLat is a volume's write latency in µs: the slow one 6-12 ms, the rest 0.3-1 ms.
func vastLat(v SimVASTVol, t int64) float64 {
	if v.Slow {
		return 6000 + 6000*noise(v.ID+"vl", t/60)
	}
	return 300 + 700*noise(v.ID+"vl", t/60)
}

// vastAdHoc answers monitors/ad_hoc_query: one row per object per minute of
// the window, [timestamp, object id, values in prop_list order].
func (e *Estate) vastAdHoc(w http.ResponseWriter, r *http.Request, k int, x SimVAST, release int, cnodes []string, views []map[string]any, slowView map[string]bool) {
	q := r.URL.Query()
	typ := q.Get("object_type")
	if release == 1 && (typ == "view" || typ == "volume") {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"object_type": []string{fmt.Sprintf("%q is not a valid choice.", typ)}})
		return
	}
	props := q["prop_list"]
	if len(props) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for _, p := range props {
		if !strings.HasPrefix(p, "ProtoMetrics,proto_name=ProtoCommon,") {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"prop_list": "unknown metric " + p})
			return
		}
	}
	from, err1 := time.Parse(time.RFC3339, q.Get("from_time"))
	to, err2 := time.Parse(time.RFC3339, q.Get("to_time"))
	if err1 != nil || err2 != nil || !to.After(from) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var ids []string
	for _, v := range q["object_ids"] {
		for _, id := range strings.Split(v, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	}
	if release == 2 && len(q["object_ids"]) > 1 { // 5.3 here takes them comma-joined only
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	type object struct {
		id   string
		lat  func(int64) float64
		iops float64
		hot  float64 // > 0: read+write IOPS held near this (a view at its QoS cap)
	}
	var objs []object
	switch typ {
	case "cluster":
		objs = append(objs, object{"1", func(t int64) float64 { return 500 + 300*noise(x.Name, t/60) }, 60000, 0})
	case "cnode":
		for i := range cnodes {
			objs = append(objs, object{strconv.Itoa(i + 1), func(t int64) float64 { return 450 + 300*noise(x.Name+cnodes[i], t/60) }, 15000, 0})
		}
	case "view":
		for _, v := range views {
			id := fmt.Sprint(v["id"])
			objs = append(objs, object{id, func(t int64) float64 {
				if slowView[id] {
					return 7000 + 3000*noise(x.Name+id, t/60) // 7-10 ms: a slow OpenShift NFS PV
				}
				return 400 + 400*noise(x.Name+id, t/60)
			}, 2000, 0})
			if e.vastQoSHot(k, id) {
				objs[len(objs)-1].hot = VASTQoSIOPS * 0.97
			}
		}
	case "volume":
		var hot float64
		if e.vastQoSHot(k, "4") {
			n := 0
			for _, v := range x.Vols {
				if len(v.Hosts) > 0 {
					n++
				}
			}
			hot = VASTQoSIOPS * 0.97 / float64(max(n, 1)) // every volume is on view 4
		}
		for _, v := range x.Vols {
			if len(v.Hosts) == 0 {
				continue // an unmapped volume does no I/O: no row
			}
			objs = append(objs, object{v.ID, func(t int64) float64 { return vastLat(v, t) }, 800, hot})
		}
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(ids) > 0 {
		keep := map[string]bool{}
		for _, id := range ids {
			keep[id] = true
		}
		var o2 []object
		for _, o := range objs {
			if keep[o.id] {
				o2 = append(o2, o)
			}
		}
		objs = o2
	}
	latScale := 1.0 // µs
	if release == 2 {
		latScale = 1e-3 // ms
	}
	var data [][]any
	var objIDs []any
	for _, o := range objs {
		objIDs = append(objIDs, json1(o.id))
		for t := from.Truncate(time.Minute).Add(time.Minute); !t.After(to); t = t.Add(time.Minute) {
			ts := t.Unix()
			lat := o.lat(ts)
			row := []any{t.UTC().Format("2006-01-02T15:04:05Z"), json1(o.id)}
			for _, p := range props {
				m := p[strings.LastIndex(p, ",")+1:]
				if o.hot > 0 { // at the cap: 2/3 reads, within 1%
					rd, wr := o.hot*2/3*(0.99+0.02*noise(o.id+"r", ts)), o.hot/3*(0.99+0.02*noise(o.id+"w", ts))
					if v, ok := map[string]float64{"rd_iops": rd, "wr_iops": wr, "rd_bw": rd * 16384, "wr_bw": wr * 16384}[m]; ok {
						row = append(row, v)
						continue
					}
				}
				switch m {
				case "rd_iops":
					row = append(row, o.iops*(0.5+noise(o.id+"r", ts)))
				case "wr_iops":
					row = append(row, o.iops*0.5*(0.5+noise(o.id+"w", ts)))
				case "rd_bw":
					row = append(row, o.iops*16384*(0.5+noise(o.id+"r", ts)))
				case "wr_bw":
					row = append(row, o.iops*0.5*16384*(0.5+noise(o.id+"w", ts)))
				case "rd_latency":
					row = append(row, lat*0.7*latScale)
				case "wr_latency":
					row = append(row, lat*latScale)
				default:
					row = append(row, 0.0)
				}
			}
			data = append(data, row)
		}
	}
	writeJSON(w, map[string]any{"data": data, "prop_list": props, "object_ids": objIDs})
}

// SimVASTPVC is an OpenShift PV on a VAST cluster, in the shape a VAST CSI
// release writes (internal/sources/ocp/vast.go): block PVs on the volumes
// mapped to ocp-worker nodes, NFS PVs under /k8s. vast-01 (5.x) and
// vast-03 (v7) give each NFS PV a view and quota (CSI 2.5+, the second in
// camelCase), vast-02 (4.x) only a quota under the shared /k8s view (CSI 2.0,
// half of them migrated to 2.1 with export_path).
type SimVASTPVC struct {
	OCP                   int
	PV, NS, Claim         string
	Driver, Handle, Class string
	Attrs                 map[string]string
	Path                  string // NFS: the PV's directory
	ViewID, QuotaID       int    // NFS: its own view (0: none) and quota
	Slow                  bool   // its view answers slowly (vast-01's second NFS PV)
}

// addVASTPVCs fills x.PVCs for VAST cluster k.
func (e *Estate) addVASTPVCs(x *SimVAST, k int) {
	n, per := e.Scale.OCPClusters, e.Scale.VASTPVCs
	if n == 0 || per == 0 {
		return
	}
	release := k % 3
	blk := 0
	for _, v := range x.Vols {
		if blk >= per || !strings.HasPrefix(v.Name, "pvc-") {
			continue
		}
		attrs := map[string]string{"subsystem": fmt.Sprintf("ss-%02d", k+1), "transport_type": "tcp", "nguid": v.NGUID, "volume_id": v.ID,
			"tenant_name": "default", "subsystem_nqn": fmt.Sprintf("nqn.2024-08.com.vastdata:%s:ss-%02d", x.Name, k+1), "volume_name": v.Name, "vip_pool_name": "vippool-blk"}
		handle := v.Name
		if release == 0 {
			handle += "@" + x.Name
		}
		if release == 2 { // the NGUID as some tools print it
			g := strings.ToUpper(v.NGUID)
			attrs["nguid"] = g[:8] + "-" + g[8:12] + "-" + g[12:16] + "-" + g[16:20] + "-" + g[20:]
		}
		x.PVCs = append(x.PVCs, SimVASTPVC{OCP: blk % n, PV: v.Name, NS: fmt.Sprintf("ns-vast%02d", blk%7), Claim: fmt.Sprintf("vast-blk-%d-%02d", k+1, blk),
			Driver: "block.csi.vastdata.com", Handle: handle, Class: "vast-block", Attrs: attrs})
		blk++
	}
	for i := 0; i < per; i++ {
		name := fmt.Sprintf("pvc-%08x-v%d", 0xa000+i, k+1)
		p := SimVASTPVC{OCP: (i + k) % n, PV: name, NS: fmt.Sprintf("ns-vast%02d", i%7), Claim: fmt.Sprintf("vast-nfs-%d-%02d", k+1, i),
			Driver: "csi.vastdata.com", Handle: name, Class: "vast-nfs", Path: "/k8s/" + name, QuotaID: 1000 + i, Slow: k == 0 && i == 1}
		switch release {
		case 0:
			p.ViewID, p.Handle = 100+i, name+"@"+x.Name
			p.Attrs = map[string]string{"root_export": "/k8s", "volume_name": name, "quota_id": strconv.Itoa(p.QuotaID), "view_id": strconv.Itoa(p.ViewID),
				"tenant_id": "1", "vip_pool_name": "vippool-1", "protocol": "nfs", "view_policy": "default", "mount_options": ""}
		case 1:
			if i%2 == 1 { // migrated from 2.0 to 2.1
				p.Attrs = map[string]string{"export_path": "/k8s/" + name, "root_export": "/k8s", "vip_pool_name": "vippool-1"}
			}
		case 2:
			p.ViewID = 100 + i
			p.Attrs = map[string]string{"rootExport": "/k8s", "volumeName": name, "quotaId": strconv.Itoa(p.QuotaID), "viewId": strconv.Itoa(p.ViewID), "vipPoolFqdn": "vip.vast-03.example"}
		}
		x.PVCs = append(x.PVCs, p)
	}
}
