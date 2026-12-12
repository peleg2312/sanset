package sim

// A lean fake vCenter (SOAP, vim25) at full scale for the vcenter source
// (internal/sources/vcenter, docs/vcenter.md). govmomi's vcsim models every
// object in memory with all its properties: far too heavy for 36,000 VMs.
// This answers exactly the calls SANset sends, the way govmomi parses them:
// RetrieveServiceContent, Login, Logout, CreateContainerView,
// CreatePropertyCollector, CreateFilter, WaitForUpdatesEx (paged by
// MaxObjectUpdates, then no changes), RetrievePropertiesEx (the performance
// counters), QueryOptions and QueryPerf (CSV), the event reads (QueryEvents and
// a paged history collector, vcenter_events.go), gzip when asked (as vCenter). The VMs, hosts, HBA WWPNs,
// datastores and devices are the estate's, so the other fakes and the
// kuparashit exports agree with it. vCenter idx serves vc<idx+1>.

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
	"github.com/vmware/govmomi/vim25/xml"
)

// VCenterVersion is the version fake vCenter idx reports: 8.0, 7.0, 6.7
// and 9.0 in turn, so every API version SANset supports is exercised.
func VCenterVersion(idx int) (version, build, api string) {
	switch idx % 4 {
	case 1:
		return "7.0.3", "24026615", "7.0.3.0"
	case 2:
		return "6.7.0", "19300125", "6.7.3"
	case 3:
		return "9.0.0", "24755230", "9.0.0.0"
	}
	return "8.0.3", "24322831", "8.0.3.0"
}

// VCenterName is the vCenter fake idx stands for (vc01, vc02 ...).
func VCenterName(idx int) string { return fmt.Sprintf("vc%02d", idx+1) }

type fvcSession struct {
	pcs   map[string]*fvcPC
	views map[string]bool
	evc   map[string]*fvcEvColl // event history collectors (vcenter_events.go)
}

type fvcPC struct {
	types   map[string][]string          // object type -> paths
	pending []func() *types.ObjectUpdate // built page by page (a site's multipath tables do not fit in memory at once)
	seq     int
}

type fakeVC struct {
	e    *Estate
	idx  int
	vc   string
	mu   sync.Mutex
	sess map[string]*fvcSession
	next int

	hosts   []*Host
	hostID  map[string]string // name -> moid
	vms     []*VM
	vmID    []string
	ds      []dsInfo
	dsID    map[string]string
	pods    map[string]string // pod name -> moid
	cls     map[string]string // cluster name -> moid
	ctrs    map[string]int32
	ctrName map[int32]string
	hot     map[string]bool
	planted map[string]string
	now     func() time.Time

	vmconf     map[string]string // planted VM name -> kind (faults_vmconf.go)
	vmconfOnce sync.Once
}

// VCenter serves fake vCenter idx (vc<idx+1>).
func (e *Estate) VCenter(idx int) http.Handler { return e.VCenterAt(idx, time.Now) }

// VCenterAt serves fake vCenter idx with its own clock, so tests can play
// later cycles without waiting for them.
func (e *Estate) VCenterAt(idx int, now func() time.Time) http.Handler {
	f := &fakeVC{e: e, idx: idx, vc: VCenterName(idx), now: now, sess: map[string]*fvcSession{}, hostID: map[string]string{}, dsID: map[string]string{},
		pods: map[string]string{}, cls: map[string]string{}, hot: e.hotVMs(), planted: map[string]string{}}
	for check, hk := range e.MPBadHosts() {
		f.planted[hk] = check
	}
	for i, h := range e.Hosts {
		if h.VC != f.vc {
			continue
		}
		f.hosts = append(f.hosts, h)
		f.hostID[h.Name] = fmt.Sprintf("host-%d", 100+i)
		if _, ok := f.cls[h.Cluster]; !ok {
			f.cls[h.Cluster] = fmt.Sprintf("domain-c%d", 10+len(f.cls))
		}
	}
	for i, v := range e.VMs {
		if v.VC == f.vc {
			f.vms = append(f.vms, v)
			f.vmID = append(f.vmID, fmt.Sprintf("vm-%d", 1000+i)) // as Aria's VMEntityObjectID
		}
	}
	f.ds = e.DS[f.vc]
	for j, d := range f.ds {
		f.dsID[d.Name] = fmt.Sprintf("datastore-%d", 50+j)
		if d.Cluster != "" {
			if _, ok := f.pods[d.Cluster]; !ok {
				f.pods[d.Cluster] = fmt.Sprintf("group-p%d", 5+len(f.pods))
			}
		}
	}
	f.ctrs, f.ctrName = map[string]int32{}, map[int32]string{}
	for i, n := range fakeCounters {
		f.ctrs[n] = int32(i + 1)
		f.ctrName[int32(i+1)] = n
	}
	return f
}

// fakeCounters are the counters the fake knows (group.name.rollup).
var fakeCounters = []string{
	"virtualDisk.totalReadLatency.average", "virtualDisk.totalWriteLatency.average", "virtualDisk.numberReadAveraged.average",
	"virtualDisk.numberWriteAveraged.average", "virtualDisk.read.average", "virtualDisk.write.average",
	"virtualDisk.readOIO.latest", "virtualDisk.writeOIO.latest",
	"cpu.ready.summation", "cpu.usage.average", "mem.active.average", "mem.consumed.average", "mem.vmmemctl.average",
	"mem.swapped.average", "mem.usage.average",
	"storageAdapter.totalReadLatency.average", "storageAdapter.totalWriteLatency.average", "storageAdapter.numberReadAveraged.average",
	"storageAdapter.numberWriteAveraged.average", "storageAdapter.read.average", "storageAdapter.write.average",
	"storageAdapter.outstandingIOs.average", "storageAdapter.queueLatency.average",
	"disk.deviceLatency.average", "disk.kernelLatency.average", "disk.queueLatency.average", "disk.totalLatency.average",
	"storagePath.totalReadLatency.average", "storagePath.totalWriteLatency.average",
	"storagePath.numberReadAveraged.average", "storagePath.numberWriteAveraged.average",
	"mem.swapinRate.average",
}

var vimTypes = types.TypeFunc()

// fvcElement defers decoding of the SOAP body (as vcsim's UnmarshalBody).
type fvcElement struct {
	start xml.StartElement
	inner struct {
		Content string `xml:",innerxml"`
	}
}

func (e *fvcElement) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	e.start = start
	return d.DecodeElement(&e.inner, &start)
}

func decodeVimBody(data []byte) (string, any, error) {
	body := &fvcElement{}
	env := soap.Envelope{Header: &soap.Header{Security: new(fvcElement)}, Body: body}
	if err := xml.Unmarshal(data, &env); err != nil {
		return "", nil, err
	}
	dec := xml.NewDecoder(strings.NewReader(body.inner.Content))
	dec.TypeFunc = vimTypes
	var start xml.StartElement
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", nil, err
		}
		if s, ok := tok.(xml.StartElement); ok {
			start = s
			break
		}
	}
	rt, ok := vimTypes(start.Name.Local)
	if !ok {
		return start.Name.Local, nil, fmt.Errorf("unknown method %s", start.Name.Local)
	}
	v := reflect.New(rt).Interface()
	if err := dec.DecodeElement(v, &start); err != nil {
		return start.Name.Local, nil, err
	}
	return start.Name.Local, v, nil
}

type fvcEnvelope struct {
	XMLName xml.Name `xml:"soapenv:Envelope"`
	Enc     string   `xml:"xmlns:soapenc,attr"`
	Env     string   `xml:"xmlns:soapenv,attr"`
	XSD     string   `xml:"xmlns:xsd,attr"`
	XSI     string   `xml:"xmlns:xsi,attr"`
	Body    any      `xml:"soapenv:Body"`
}

type fvcFaultDetail struct{ Fault types.AnyType }

func (d *fvcFaultDetail) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	kind := reflect.TypeOf(d.Fault).Elem().Name()
	start.Name.Local = kind + "Fault"
	start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: "urn:" + vim25.Namespace},
		xml.Attr{Name: xml.Name{Local: "xsi:type"}, Value: kind})
	return e.EncodeElement(d.Fault, start)
}

type fvcFault struct {
	XMLName xml.Name `xml:"soapenv:Fault"`
	Code    string   `xml:"faultcode"`
	String  string   `xml:"faultstring"`
	Detail  struct {
		Fault *fvcFaultDetail
	} `xml:"detail"`
}

// fvcResponse writes <XResponse xmlns="urn:vim25"> with the govmomi
// response struct inside (its tags carry xsi:type where vim25 needs it).
type fvcResponse struct {
	name string
	val  any // a types.XResponse, or nil for a void method
}

func (r *fvcResponse) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	if err := e.EncodeToken(start); err != nil { // soapenv:Body
		return err
	}
	st := xml.StartElement{Name: xml.Name{Space: "urn:" + vim25.Namespace, Local: r.name + "Response"}}
	if r.val == nil {
		if err := e.EncodeToken(st); err != nil {
			return err
		}
		if err := e.EncodeToken(st.End()); err != nil {
			return err
		}
	} else if err := e.EncodeElement(r.val, st); err != nil {
		return err
	}
	return e.EncodeToken(start.End())
}

func writeVim(w http.ResponseWriter, body any, code int) {
	var out bytes.Buffer
	out.WriteString(xml.Header)
	enc := xml.NewEncoder(&out)
	if err := enc.Encode(&fvcEnvelope{Enc: "http://schemas.xmlsoap.org/soap/encoding/", Env: "http://schemas.xmlsoap.org/soap/envelope/",
		XSD: "http://www.w3.org/2001/XMLSchema", XSI: "http://www.w3.org/2001/XMLSchema-instance", Body: body}); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	enc.Flush()
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	if g, ok := w.(*fvcGzip); ok && g.gzip {
		// As vCenter: a client that sends Accept-Encoding gzip gets gzip.
		var z bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&z, gzip.BestSpeed)
		zw.Write(out.Bytes())
		zw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(code)
		w.Write(z.Bytes())
		return
	}
	w.WriteHeader(code)
	w.Write(out.Bytes())
}

// fvcGzip marks a request whose client accepts gzip answers.
type fvcGzip struct {
	http.ResponseWriter
	gzip bool
}

func vimFault(w http.ResponseWriter, msg string, f types.BaseMethodFault) {
	fl := &fvcFault{Code: "ServerFaultCode", String: msg}
	fl.Detail.Fault = &fvcFaultDetail{Fault: f}
	writeVim(w, struct{ Fault *fvcFault }{fl}, http.StatusInternalServerError)
}

func ref(kind, id string) types.ManagedObjectReference {
	return types.ManagedObjectReference{Type: kind, Value: id}
}

const fvcCookie = "vmware_soap_session"

func (f *fakeVC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/sdk" {
		http.NotFound(w, r)
		return
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	w = &fvcGzip{ResponseWriter: w, gzip: strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")}
	name, req, err := decodeVimBody(b)
	if err != nil {
		vimFault(w, err.Error(), &types.InvalidRequest{})
		return
	}
	if name == "RetrieveServiceContent" {
		f.serviceContent(w)
		return
	}
	if name == "Login" {
		f.mu.Lock()
		f.next++
		id := fmt.Sprintf("s%d-%d", f.idx, f.next)
		f.sess[id] = &fvcSession{pcs: map[string]*fvcPC{}, views: map[string]bool{}}
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: fvcCookie, Value: id, Path: "/"})
		lg := req.(*types.Login)
		writeVim(w, &fvcResponse{"Login", &types.LoginResponse{Returnval: types.UserSession{Key: id, UserName: lg.UserName, FullName: "SANset read-only",
			LoginTime: time.Now(), LastActiveTime: time.Now()}}}, 200)
		return
	}
	c, _ := r.Cookie(fvcCookie)
	f.mu.Lock()
	var s *fvcSession
	if c != nil {
		s = f.sess[c.Value]
	}
	f.mu.Unlock()
	if s == nil {
		vimFault(w, "The session is not authenticated.", &types.NotAuthenticated{})
		return
	}
	switch q := req.(type) {
	case *types.Logout:
		f.mu.Lock()
		delete(f.sess, c.Value)
		f.mu.Unlock()
		writeVim(w, &fvcResponse{name, nil}, 200)
	case *types.CreateContainerView:
		f.mu.Lock()
		f.next++
		id := fmt.Sprintf("session[%s]view-%d", c.Value, f.next)
		s.views[id] = true
		f.mu.Unlock()
		writeVim(w, &fvcResponse{name, &types.CreateContainerViewResponse{Returnval: ref("ContainerView", id)}}, 200)
	case *types.DestroyView, *types.DestroyPropertyCollector:
		writeVim(w, &fvcResponse{name, nil}, 200)
	case *types.CreatePropertyCollector:
		f.mu.Lock()
		f.next++
		id := fmt.Sprintf("session[%s]pc-%d", c.Value, f.next)
		s.pcs[id] = &fvcPC{types: map[string][]string{}}
		f.mu.Unlock()
		writeVim(w, &fvcResponse{name, &types.CreatePropertyCollectorResponse{Returnval: ref("PropertyCollector", id)}}, 200)
	case *types.CreateFilter:
		f.mu.Lock()
		pc := s.pcs[q.This.Value]
		if pc != nil {
			for _, ps := range q.Spec.PropSet {
				pc.types[ps.Type] = ps.PathSet
			}
		}
		f.next++
		id := fmt.Sprintf("session[%s]filter-%d", c.Value, f.next)
		f.mu.Unlock()
		if pc == nil {
			vimFault(w, "no such collector", &types.ManagedObjectNotFound{Obj: q.This})
			return
		}
		writeVim(w, &fvcResponse{name, &types.CreateFilterResponse{Returnval: ref("PropertyFilter", id)}}, 200)
	case *types.WaitForUpdatesEx:
		f.mu.Lock()
		pc := s.pcs[q.This.Value]
		f.mu.Unlock()
		if pc == nil {
			vimFault(w, "no such collector", &types.ManagedObjectNotFound{Obj: q.This})
			return
		}
		f.waitForUpdates(w, pc, q)
	case *types.RetrievePropertiesEx:
		f.retrieve(w, q)
	case *types.QueryOptions:
		f.queryOptions(w, q)
	case *types.QueryPerf:
		f.queryPerf(w, q)
	case *types.QueryEvents, *types.CreateCollectorForEvents, *types.RewindCollector, *types.ReadNextEvents, *types.DestroyCollector:
		f.eventCall(w, s, c.Value, name, req)
	default:
		vimFault(w, "not supported by the fake: "+name, &types.NotSupported{})
	}
}

func (f *fakeVC) serviceContent(w http.ResponseWriter) {
	ver, build, api := VCenterVersion(f.idx)
	sm, pm, vm, opt := ref("SessionManager", "SessionManager"), ref("PerformanceManager", "PerfMgr"), ref("ViewManager", "ViewManager"), ref("OptionManager", "VpxSettings")
	em := ref("EventManager", "EventManager")
	sc := types.ServiceContent{
		RootFolder: ref("Folder", "group-d1"), PropertyCollector: ref("PropertyCollector", "propertyCollector"),
		ViewManager: &vm, SessionManager: &sm, PerfManager: &pm, Setting: &opt, EventManager: &em,
		About: types.AboutInfo{Name: "VMware vCenter Server", FullName: "VMware vCenter Server " + ver + " build-" + build, Vendor: "VMware, Inc.",
			Version: ver, Build: build, ApiType: "VirtualCenter", ApiVersion: api, InstanceUuid: VCID(f.vc), ProductLineId: "vpx",
			OsType: "linux-x64", LicenseProductName: "VMware VirtualCenter Server", LicenseProductVersion: ver[:1] + ".0"},
	}
	writeVim(w, &fvcResponse{"RetrieveServiceContent", &types.RetrieveServiceContentResponse{Returnval: sc}}, 200)
}

// queryOptions: vc01, 04 ... set maxQueryMetrics 256; vc02, 05 ... -1
// (no limit); the others leave it unset (InvalidName, as a vCenter without
// the advanced setting answers). VirtualCenter.FQDN is vcNN.corp.local.
func (f *fakeVC) queryOptions(w http.ResponseWriter, q *types.QueryOptions) {
	var val any
	switch q.Name {
	case "config.vpxd.stats.maxQueryMetrics":
		switch f.idx % 3 {
		case 0:
			val = "256"
		case 1:
			val = "-1"
		default:
			vimFault(w, "InvalidName", &types.InvalidName{Name: q.Name})
			return
		}
	case "VirtualCenter.FQDN":
		val = f.vc + ".corp.local"
	default:
		vimFault(w, "InvalidName", &types.InvalidName{Name: q.Name})
		return
	}
	writeVim(w, &fvcResponse{"QueryOptions", &types.QueryOptionsResponse{Returnval: []types.BaseOptionValue{&types.OptionValue{Key: q.Name, Value: val}}}}, 200)
}

// retrieve answers the one RetrievePropertiesEx SANset sends: the
// performance manager's counter list.
func (f *fakeVC) retrieve(w http.ResponseWriter, q *types.RetrievePropertiesEx) {
	var objs []types.ObjectContent
	for _, spec := range q.SpecSet {
		for _, o := range spec.ObjectSet {
			if o.Obj.Type != "PerformanceManager" {
				continue
			}
			var list []types.PerfCounterInfo
			for i, n := range fakeCounters {
				p := strings.Split(n, ".")
				unit := "millisecond"
				list = append(list, types.PerfCounterInfo{Key: int32(i + 1),
					NameInfo:   &types.ElementDescription{Description: types.Description{Label: p[1], Summary: p[1]}, Key: p[1]},
					GroupInfo:  &types.ElementDescription{Description: types.Description{Label: p[0], Summary: p[0]}, Key: p[0]},
					UnitInfo:   &types.ElementDescription{Description: types.Description{Label: unit, Summary: unit}, Key: unit},
					RollupType: types.PerfSummaryType(p[2]), StatsType: types.PerfStatsTypeRate, Level: 1})
			}
			objs = append(objs, types.ObjectContent{Obj: o.Obj, PropSet: []types.DynamicProperty{{Name: "perfCounter", Val: types.ArrayOfPerfCounterInfo{PerfCounterInfo: list}}}})
		}
	}
	writeVim(w, &fvcResponse{"RetrievePropertiesEx", &types.RetrievePropertiesExResponse{Returnval: &types.RetrieveResult{Objects: objs}}}, 200)
}

func (f *fakeVC) waitForUpdates(w http.ResponseWriter, pc *fvcPC, q *types.WaitForUpdatesEx) {
	f.mu.Lock()
	if q.Version == "" { // the initial version: everything, also again on a collector that has a version
		pc.pending = f.objects(pc.types)
	}
	if q.Version != "" && len(pc.pending) == 0 {
		f.mu.Unlock()
		writeVim(w, &fvcResponse{"WaitForUpdatesEx", nil}, 200) // nothing changed
		return
	}
	n := len(pc.pending)
	if q.Options != nil && q.Options.MaxObjectUpdates > 0 {
		n = min(n, int(q.Options.MaxObjectUpdates))
	}
	var page []types.ObjectUpdate
	for _, mk := range pc.pending[:n] {
		if u := mk(); u != nil {
			page = append(page, *u)
		}
	}
	pc.pending = pc.pending[n:]
	pc.seq++
	us := &types.UpdateSet{Version: strconv.Itoa(pc.seq), FilterSet: []types.PropertyFilterUpdate{{Filter: ref("PropertyFilter", "f"), ObjectSet: page}}}
	if len(pc.pending) > 0 {
		us.Truncated = types.NewBool(true)
	}
	f.mu.Unlock()
	writeVim(w, &fvcResponse{"WaitForUpdatesEx", &types.WaitForUpdatesExResponse{Returnval: us}}, 200)
}

func change(name string, v any) types.PropertyChange {
	return types.PropertyChange{Name: name, Op: types.PropertyChangeOpAssign, Val: v}
}

// objects lists the initial update set for the asked types and paths; each
// object is built when its page is sent.
func (f *fakeVC) objects(want map[string][]string) []func() *types.ObjectUpdate {
	var out []func() *types.ObjectUpdate
	has := func(kind, path string) bool {
		for _, p := range want[kind] {
			if p == path {
				return true
			}
		}
		return false
	}
	wanted := func(o types.ManagedObjectReference) bool {
		return len(want[o.Type]) > 0 || (o.Type == "ClusterComputeResource" && len(want["ComputeResource"]) > 0)
	}
	enterLazy := func(o types.ManagedObjectReference, build func() []types.PropertyChange) {
		if !wanted(o) {
			return
		}
		out = append(out, func() *types.ObjectUpdate {
			var keep []types.PropertyChange
			for _, c := range build() {
				if has(o.Type, c.Name) || (o.Type == "ClusterComputeResource" && has("ComputeResource", c.Name)) {
					keep = append(keep, c)
				}
			}
			if len(keep) == 0 {
				return nil
			}
			return &types.ObjectUpdate{Kind: types.ObjectUpdateKindEnter, Obj: o, ChangeSet: keep}
		})
	}
	enter := func(o types.ManagedObjectReference, cs []types.PropertyChange) {
		enterLazy(o, func() []types.PropertyChange { return cs })
	}
	enter(ref("Datacenter", "datacenter-2"), []types.PropertyChange{change("name", "DC-"+f.vc)})
	cls := sortedKeys(f.cls)
	for _, c := range cls {
		enter(ref("ClusterComputeResource", f.cls[c]), []types.PropertyChange{change("name", c)})
	}
	for _, p := range sortedKeys(f.pods) {
		enter(ref("StoragePod", f.pods[p]), []types.PropertyChange{change("name", p)})
	}
	ver, build, _ := VCenterVersion(f.idx)
	for _, h := range f.hosts {
		id := f.hostID[h.Name]
		enterLazy(ref("HostSystem", id), func() []types.PropertyChange {
			cs := []types.PropertyChange{change("name", h.Name), change("parent", ref("ClusterComputeResource", f.cls[h.Cluster])),
				change("runtime.connectionState", types.HostSystemConnectionStateConnected), change("runtime.inMaintenanceMode", false),
				change("config.product.version", ver), change("config.product.build", build)}
			if has("HostSystem", "config.storageDevice.multipathInfo") {
				hbas, luns, mp := f.hostStorage(h)
				cs = append(cs, change("config.storageDevice.hostBusAdapter", types.ArrayOfHostHostBusAdapter{HostHostBusAdapter: hbas}),
					change("config.storageDevice.scsiLun", types.ArrayOfScsiLun{ScsiLun: luns}),
					change("config.storageDevice.multipathInfo", mp))
			}
			return cs
		})
	}
	for _, d := range f.ds {
		id := f.dsID[d.Name]
		cs := []types.PropertyChange{change("name", d.Name), change("summary.capacity", d.Size), change("summary.freeSpace", f.vmConfFree(d))}
		cs = append(cs, change("summary.uncommitted", simUncommitted(d.Name, d.Size))) // thin overcommit (vsphere_facts.go)
		parent := ref("Folder", "group-s4")
		if pod := f.pods[d.Cluster]; pod != "" {
			parent = ref("StoragePod", pod)
		}
		cs = append(cs, change("parent", parent))
		switch {
		case d.NotSAN != "":
			cs = append(cs, change("summary.type", "vsan"), change("summary.url", "ds:///vmfs/volumes/vsan:"+d.NotSAN+"/"),
				change("info", &types.VsanDatastoreInfo{DatastoreInfo: types.DatastoreInfo{Name: d.Name, Url: "ds:///vmfs/volumes/vsan:" + d.NotSAN + "/"}}))
		case d.NoNAA != "" || d.NAA == "":
			cs = append(cs, change("summary.type", "NFS"), change("summary.url", "ds:///vmfs/volumes/"+id+"/"),
				change("info", &types.NasDatastoreInfo{DatastoreInfo: types.DatastoreInfo{Name: d.Name},
					Nas: &types.HostNasVolume{RemoteHost: "nfs01.corp.local", RemotePath: "/vol/" + d.Name}}))
		default:
			ext := d.Extents
			if len(ext) == 0 {
				ext = []string{d.NAA}
			}
			var pe []types.HostScsiDiskPartition
			for _, n := range ext {
				pe = append(pe, types.HostScsiDiskPartition{DiskName: n, Partition: 1})
			}
			cs = append(cs, change("summary.type", "VMFS"), change("summary.url", "ds:///vmfs/volumes/"+id+"/"),
				change("info", &types.VmfsDatastoreInfo{DatastoreInfo: types.DatastoreInfo{Name: d.Name},
					Vmfs: simVmfs(d.Name, &types.HostVmfsVolume{HostFileSystemVolume: types.HostFileSystemVolume{Type: "VMFS", Name: d.Name, Capacity: d.Size}, Extent: pe})}))
		}
		enter(ref("Datastore", id), cs)
	}
	for i, v := range f.vms {
		id := f.vmID[i]
		enterLazy(ref("VirtualMachine", id), func() []types.PropertyChange {
			power := types.VirtualMachinePowerStatePoweredOn
			if fnvIdx(v.Name+"#off", 40) == 0 {
				power = types.VirtualMachinePowerStatePoweredOff
			}
			cs := []types.PropertyChange{change("name", v.Name), change("runtime.host", ref("HostSystem", f.hostID[v.Host])),
				change("runtime.powerState", power), change("config.uuid", simUUID("bios/"+v.VC+"/"+v.Name)),
				change("config.instanceUuid", simUUID("vm/"+v.VC+"/"+v.Name)), change("config.template", false),
				change("config.files.vmPathName", "["+v.Datastore+"] "+v.Name+"/"+v.Name+".vmx"),
				change("summary.config.numCpu", int32(2+fnvIdx(v.Name+"#cpu", 4)*2)), change("summary.config.memorySizeMB", int32(4096*(1+fnvIdx(v.Name+"#mem", 8))))}
			if has("VirtualMachine", "config.hardware.device") {
				cs = append(cs, change("config.hardware.device", types.ArrayOfVirtualDevice{VirtualDevice: f.devices(v)}))
			}
			return cs
		})
	}
	return out
}

// devices: SCSI controllers, a disk on the home datastore, one per data
// datastore and one per RDM.
func (f *fakeVC) devices(v *VM) []types.BaseVirtualDevice {
	var out []types.BaseVirtualDevice
	nDisks := 1 + len(v.DataDS) + len(v.RDMs)
	nCtl := min(4, (nDisks+14)/15)
	for c := 0; c < nCtl; c++ {
		out = append(out, &types.ParaVirtualSCSIController{VirtualSCSIController: types.VirtualSCSIController{
			VirtualController: types.VirtualController{VirtualDevice: types.VirtualDevice{Key: int32(1000 + c)}, BusNumber: int32(c)}}})
	}
	simBusSharing(v, out)
	slot := 0
	disk := func(backing types.BaseVirtualDeviceBackingInfo, kb int64) {
		lim := DiskIOPSLimit(v.Name, slot)
		c, u := slot/15, slot%15
		if u >= 7 {
			u++ // unit 7 is the controller's own
		}
		slot++
		if c >= nCtl {
			return
		}
		unit := int32(u)
		alloc := &types.StorageIOAllocationInfo{Limit: &lim, Shares: &types.SharesInfo{Shares: 1000, Level: types.SharesLevelNormal}}
		if lim > 0 {
			alloc.Shares = &types.SharesInfo{Shares: 2000, Level: types.SharesLevelHigh}
		}
		vd := &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: int32(2000 + slot), ControllerKey: int32(1000 + c), UnitNumber: &unit,
			Backing: backing}, CapacityInKB: kb, StorageIOAllocation: alloc}
		f.vmConfDisk(v, vd) // snapshot chain or IOPS limit (faults_vmconf.go)
		out = append(out, vd)
	}
	dsRef := func(name string) *types.ManagedObjectReference {
		r := ref("Datastore", f.dsID[name])
		return &r
	}
	disk(simFlat(v.Name, 0, &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{FileName: "[" + v.Datastore + "] " + v.Name + "/" + v.Name + ".vmdk",
		Datastore: dsRef(v.Datastore)}, DiskMode: "persistent"}), 80<<20)
	for i, d := range v.DataDS {
		disk(simFlat(v.Name, i+1, &types.VirtualDiskFlatVer2BackingInfo{VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{FileName: fmt.Sprintf("[%s] %s/%s_%d.vmdk", d, v.Name, v.Name, i+1),
			Datastore: dsRef(d)}, DiskMode: "persistent"}), 200<<20)
	}
	for i, n := range v.RDMs {
		disk(&types.VirtualDiskRawDiskMappingVer1BackingInfo{VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{
			FileName: fmt.Sprintf("[%s] %s/%s_rdm%d.vmdk", v.Datastore, v.Name, v.Name, i+1), Datastore: dsRef(v.Datastore)},
			LunUuid: lunUUID(n), DeviceName: "/vmfs/devices/disks/" + n, CompatibilityMode: simRDMMode(v.Name, i)}, 100<<20)
	}
	return out
}

// diskIOPSLimits are the IOPS limits the sim gives limited disks.
var diskIOPSLimits = []int64{500, 1000, 2000, 5000}

// DiskIOPSLimit is the StorageIOAllocation limit of a VM's disk (slot 0 is
// the home disk), -1 = unlimited as vCenter sends it. One VM in 40 has its
// home disk limited; one sql-* or db* VM in three has about half of its
// first six data disks limited. Stable per VM and slot.
func DiskIOPSLimit(vm string, slot int) int64 {
	pick := func(k string) int64 { return diskIOPSLimits[fnvIdx(k, len(diskIOPSLimits))] }
	if slot == 0 && fnvIdx(vm+"#iolim", 40) == 0 {
		return pick(vm + "#iolim/v")
	}
	if slot > 0 && slot <= 6 && (strings.HasPrefix(vm, "sql-") || strings.HasPrefix(vm, "db")) && fnvIdx(vm+"#iolim/db", 3) == 0 &&
		fnvIdx(fmt.Sprintf("%s#iolim/%d", vm, slot), 2) == 0 {
		return pick(fmt.Sprintf("%s#iolim/%d/v", vm, slot))
	}
	return -1
}

// lunUUID is the ScsiLun uuid ESXi gives a device: 02 00 00 00 00, its id, the product.
func lunUUID(naa string) string {
	return "0200000000" + strings.TrimPrefix(naa, "naa.") + "53594d4d4554"
}

func wwnInt(w string) int64 {
	u, _ := strconv.ParseUint(strings.ReplaceAll(w, ":", ""), 16, 64)
	return int64(u)
}

// hostStorage: the host's two FC HBAs, its devices and their paths: to each
// zoned front-end port (PowerMax) or LIF (NetApp) on both fabrics.
func (f *fakeVC) hostStorage(h *Host) ([]types.BaseHostHostBusAdapter, []types.BaseScsiLun, types.HostMultipathInfo) {
	var hbas []types.BaseHostHostBusAdapter
	for i, w := range h.HBA {
		hbas = append(hbas, &types.HostFibreChannelHba{HostHostBusAdapter: types.HostHostBusAdapter{Key: fmt.Sprintf("key-vim.host.FibreChannelHba-vmhba%d", i+2),
			Device: fmt.Sprintf("vmhba%d", i+2), Bus: int32(i), Status: "online", Model: "Cisco VIC FCoE HBA Driver", Driver: "nfnic"},
			PortWorldWideName: wwnInt(w), NodeWorldWideName: wwnInt("20" + w[2:]), PortType: types.FibreChannelPortTypeFabric, Speed: 32})
	}
	t, n := f.e.FEZone(h)
	var fe [2][]string
	for p, w := range f.e.FEPorts[h.Array] {
		fe[p%2] = append(fe[p%2], w)
	}
	var lifs [2][]string
	for _, c := range f.e.NetAppClusterIdx(h.Cluster) {
		for fab := 0; fab < 2; fab++ {
			for k := 0; k < LIFsPerFabric; k++ {
				lifs[fab] = append(lifs[fab], f.e.NetAppLIFs[fab][c*LIFsPerFabric+k])
			}
		}
	}
	bad := f.planted[h.VC+"/"+h.Name]
	var luns []types.BaseScsiLun
	var mp types.HostMultipathInfo
	qd := int32(64)
	for i, naa := range h.LUNs {
		key := "key-vim.host.ScsiDisk-" + lunUUID(naa)
		luns = append(luns, &types.HostScsiDisk{ScsiLun: types.ScsiLun{HostDevice: types.HostDevice{DeviceName: "/vmfs/devices/disks/" + naa, DeviceType: "disk"},
			Key: key, Uuid: lunUUID(naa), CanonicalName: naa, LunType: "disk", Vendor: "EMC", Model: "SYMMETRIX", QueueDepth: qd},
			Capacity: types.HostDiskDimensionsLba{BlockSize: 512, Block: 1 << 31}})
		var targets, all [2][]string // all: every port the HBA reaches, in ESXi's target order (T)
		satp := "VMW_SATP_SYMM"
		switch {
		case strings.HasPrefix(naa, "naa.6000097"):
			for fab := 0; fab < 2; fab++ {
				if t+n <= len(fe[fab]) {
					targets[fab] = fe[fab][t : t+n]
				}
			}
			all = fe
		case strings.HasPrefix(naa, "naa.600a0980"):
			targets, all, satp = lifs, lifs, "VMW_SATP_ALUA"
		default:
			continue // PowerFlex: the SDC, not the FC multipath table
		}
		lu := types.HostMultipathInfoLogicalUnit{Key: "key-vim.host.MultipathInfo.LogicalUnit-" + lunUUID(naa), Id: lunUUID(naa), Lun: key,
			Policy:                 &types.HostMultipathInfoLogicalUnitPolicy{Policy: "VMW_PSP_RR"},
			StorageArrayTypePolicy: &types.HostMultipathInfoLogicalUnitStorageArrayTypePolicy{Policy: satp}}
		var paths []types.HostMultipathInfoPath
		for fab := 0; fab < 2; fab++ {
			for _, tw := range targets[fab] {
				st := "active"
				k := slices.Index(all[fab], tw) // ESXi numbers targets per HBA: one T per array port, the same on every LUN
				paths = append(paths, types.HostMultipathInfoPath{Key: fmt.Sprintf("key-vim.host.MultipathInfo.Path-vmhba%d:C0:T%d:L%d", fab+2, k, i),
					// ESXi's runtime name: fc.<hba wwnn>:<hba wwpn>-fc.<target wwnn>:<target wwpn>-<device>.
					Name: fmt.Sprintf("fc.%s:%s-fc.%s:%s-%s", strings.ReplaceAll("20"+h.HBA[fab][2:], ":", ""), strings.ReplaceAll(h.HBA[fab], ":", ""),
						strings.ReplaceAll("50"+tw[2:], ":", ""), strings.ReplaceAll(tw, ":", ""), naa),
					PathState: st, State: st, IsWorkingPath: types.NewBool(true), Adapter: fmt.Sprintf("key-vim.host.FibreChannelHba-vmhba%d", fab+2), Lun: lu.Key,
					Transport: &types.HostFibreChannelTargetTransport{PortWorldWideName: wwnInt(tw), NodeWorldWideName: wwnInt("50" + tw[2:])}})
			}
		}
		if bad == "mp_paths_down" && i < 8 && len(paths) >= 2 {
			paths[len(paths)-1].PathState, paths[len(paths)-1].State = "dead", "dead"
			paths[len(paths)-2].PathState, paths[len(paths)-2].State = "dead", "dead"
		}
		lu.Path = paths
		mp.Lun = append(mp.Lun, lu)
	}
	return hbas, luns, mp
}

// queryPerf answers in CSV, 20-second samples from the asked start (at
// most an hour back) to the last full 20 s.
func (f *fakeVC) queryPerf(w http.ResponseWriter, q *types.QueryPerf) {
	now := f.now().UTC().Truncate(20 * time.Second)
	vmIdx := map[string]int{}
	for i, id := range f.vmID {
		vmIdx[id] = i
	}
	var out []types.BasePerfEntityMetricBase
	for _, s := range q.QuerySpec {
		start := now.Add(-time.Hour)
		if s.StartTime != nil && s.StartTime.After(start) {
			start = s.StartTime.UTC()
		}
		var ts []time.Time
		for t := start.Truncate(20 * time.Second).Add(20 * time.Second); !t.After(now); t = t.Add(20 * time.Second) {
			ts = append(ts, t)
		}
		if s.MaxSample > 0 && len(ts) > int(s.MaxSample) {
			ts = ts[len(ts)-int(s.MaxSample):]
		}
		var info strings.Builder
		for i, t := range ts {
			if i > 0 {
				info.WriteByte(',')
			}
			info.WriteString("20," + t.Format(time.RFC3339))
		}
		em := &types.PerfEntityMetricCSV{PerfEntityMetricBase: types.PerfEntityMetricBase{Entity: s.Entity}, SampleInfoCSV: info.String()}
		var insts func(counter string) []string
		hot := false
		var vmv *VM
		switch s.Entity.Type {
		case "VirtualMachine":
			i, ok := vmIdx[s.Entity.Value]
			if !ok {
				continue
			}
			v := f.vms[i]
			vmv = v
			hot = f.hot[AriaID(v)] || f.vmConfHot(v)
			disks := f.diskInstances(v)
			insts = func(string) []string { return disks }
		case "HostSystem":
			insts = func(c string) []string {
				if strings.HasPrefix(c, "storageAdapter.") {
					return []string{"vmhba0", "vmhba2", "vmhba3"}
				}
				return nil
			}
		default:
			continue
		}
		for _, id := range s.MetricId {
			cn := f.ctrName[id.CounterId]
			if cn == "" {
				continue
			}
			list := []string{id.Instance}
			if id.Instance == "*" {
				list = insts(cn)
			}
			for _, inst := range list {
				key := s.Entity.Value + "/" + cn + "/" + inst
				var vals strings.Builder
				for i, t := range ts {
					if i > 0 {
						vals.WriteByte(',')
					}
					x := fakeValue(cn, key, t, hot)
					if vmv != nil {
						x = f.vmConfValue(vmv, cn, x)
					}
					vals.WriteString(strconv.FormatInt(x, 10))
				}
				em.Value = append(em.Value, types.PerfMetricSeriesCSV{PerfMetricSeries: types.PerfMetricSeries{Id: types.PerfMetricId{CounterId: id.CounterId, Instance: inst}},
					Value: vals.String()})
			}
		}
		out = append(out, em)
	}
	writeVim(w, &fvcResponse{"QueryPerf", &types.QueryPerfResponse{Returnval: out}}, 200)
}

func (f *fakeVC) diskInstances(v *VM) []string {
	n := 1 + len(v.DataDS) + len(v.RDMs)
	nCtl := min(4, (n+14)/15)
	var out []string
	for slot := 0; slot < n && slot/15 < nCtl; slot++ {
		c, u := slot/15, slot%15
		if u >= 7 {
			u++
		}
		out = append(out, fmt.Sprintf("scsi%d:%d", c, u))
	}
	return out
}

// fakeValue is one 20-second sample: latencies in ms, IOPS, KBps, percent
// x100 (cpu.usage), KB (mem), ms of ready time.
func fakeValue(counter, key string, t time.Time, hot bool) int64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s/%d", key, t.Unix())
	r := float64(h.Sum64()%1000) / 1000
	switch {
	case strings.Contains(counter, "Latency"):
		v := 0.6 + 2*r
		if hot {
			v *= 12
		}
		if r > 0.97 { // the odd spike a 5-minute average hides
			v *= 6
		}
		return int64(math.Round(v))
	case strings.Contains(counter, "number"):
		return int64(20 + 300*r)
	case strings.HasSuffix(counter, "read.average"), strings.HasSuffix(counter, "write.average"):
		return int64(500 + 8000*r)
	case strings.Contains(counter, "OIO"), strings.Contains(counter, "outstanding"):
		return int64(4 * r)
	case counter == "cpu.ready.summation":
		return int64(100 + 900*r)
	case strings.HasSuffix(counter, "usage.average"):
		return int64(1000 + 5000*r)
	case strings.HasPrefix(counter, "mem."):
		if strings.Contains(counter, "vmmemctl") || strings.Contains(counter, "swap") {
			return 0
		}
		return int64((1 + 3*r) * 1024 * 1024)
	}
	return int64(10 * r)
}
