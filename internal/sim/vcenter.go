package sim

// A vCenter per estate vCenter, answering the vSphere SOAP API (/sdk) that
// SANset's vcenter source reads (internal/sources/vcenter,
// docs/vendor/vcenter.md): service content, login, a container view,
// property reads with paging, the counter list and performance queries in
// CSV form. Built from the same estate as the kuparashit and Aria fakes:
// the same hosts, HBAs, LUNs, VMs and datastores, and VM numbers equal to
// Aria's 5-minute values (every 20-second sample of a 5-minute window
// carries that window's Aria value), so a vCenter read directly shows the
// same VM pages and diagnosis as Aria plus kuparashit.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// VCenterSessionIdle is how long a fake vCenter session lives unused (vCenter's default 30 minutes).
var VCenterSessionIdle = 30 * time.Minute

// VCenterNames are the estate's vCenters, sorted.
func (e *Estate) VCenterNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, h := range e.Hosts {
		if !seen[h.VC] {
			seen[h.VC] = true
			out = append(out, h.VC)
		}
	}
	sort.Strings(out)
	return out
}

type vcFake struct {
	e        *Estate
	vc       string
	hosts    []int // indexes in e.Hosts
	vms      []int // indexes in e.VMs
	ds       []dsInfo
	clusters []string
	pods     []string
	hot      map[string]bool
	mu       sync.Mutex
	sessions map[string]time.Time
	views    int
	tokens   map[string]vcPage
	ntok     int
	hostIdx  map[string]int // ref -> e.Hosts index
	vmIdx    map[string]int
	dsIdx    map[string]int
	bad      map[string]string
	slowHost string
	slowHBA  string
}

type vcPage struct {
	typ   string
	paths []string
	refs  []string
	off   int
	size  int
}

// VCenter serves vCenter vc's SOAP API.
func (e *Estate) VCenter(vc string) http.Handler {
	f := &vcFake{e: e, vc: vc, sessions: map[string]time.Time{}, tokens: map[string]vcPage{},
		hostIdx: map[string]int{}, vmIdx: map[string]int{}, dsIdx: map[string]int{}, bad: map[string]string{}}
	cl := map[string]bool{}
	for i, h := range e.Hosts {
		if h.VC == vc {
			f.hosts = append(f.hosts, i)
			f.hostIdx[fmt.Sprintf("host-%d", i)] = i
			if !cl[h.Cluster] {
				cl[h.Cluster] = true
				f.clusters = append(f.clusters, h.Cluster)
			}
		}
	}
	for i, v := range e.VMs {
		if v.VC == vc {
			f.vms = append(f.vms, i)
			f.vmIdx[fmt.Sprintf("vm-%d", 1000+i)] = i // Aria's VMEntityObjectID
		}
	}
	f.ds = e.DS[vc]
	pods := map[string]bool{}
	for i, d := range f.ds {
		f.dsIdx[fmt.Sprintf("datastore-%d", i+1)] = i
		if d.Cluster != "" && !pods[d.Cluster] {
			pods[d.Cluster] = true
			f.pods = append(f.pods, d.Cluster)
		}
	}
	f.hot = e.hotVMs()
	for check, hk := range e.MPBadHosts() {
		f.bad[hk] = check
	}
	f.slowHost, f.slowHBA = e.AriaSlowHBA()
	return f
}

const vcSOAPHead = `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
	`<soapenv:Envelope xmlns:soapenc="http://schemas.xmlsoap.org/soap/encoding/" xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body>`
const vcSOAPTail = `</soapenv:Body></soapenv:Envelope>`

func (f *vcFake) fault(w http.ResponseWriter, kind, text string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.WriteHeader(500)
	fmt.Fprintf(w, `%s<soapenv:Fault><faultcode>ServerFaultCode</faultcode><faultstring>%s</faultstring><detail><%sFault xmlns="urn:vim25" xsi:type="%s"></%sFault></detail></soapenv:Fault>%s`,
		vcSOAPHead, html.EscapeString(text), kind, kind, kind, vcSOAPTail)
}

func (f *vcFake) answer(w http.ResponseWriter, op, inner string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	io.WriteString(w, vcSOAPHead+"<"+op+`Response xmlns="urn:vim25">`+inner+"</"+op+"Response>"+vcSOAPTail)
}

type vcReq struct {
	Body struct {
		Op struct {
			XMLName xml.Name
			Inner   []byte `xml:",innerxml"`
		} `xml:",any"`
	} `xml:"Body"`
}

func (f *vcFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/sdk" {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	var q vcReq
	if err := xml.Unmarshal(body, &q); err != nil {
		http.Error(w, "bad SOAP", 400)
		return
	}
	op := q.Body.Op.XMLName.Local
	in := append(append([]byte("<r>"), q.Body.Op.Inner...), "</r>"...)
	if op != "RetrieveServiceContent" && op != "Login" && !f.authed(r) {
		f.fault(w, "NotAuthenticated", "The session is not authenticated.")
		return
	}
	switch op {
	case "RetrieveServiceContent":
		f.answer(w, op, f.serviceContent())
	case "Login":
		var l struct {
			User string `xml:"userName"`
			PW   string `xml:"password"`
		}
		xml.Unmarshal(in, &l)
		if l.User == "" || l.PW == "" {
			f.fault(w, "InvalidLogin", "Cannot complete login due to an incorrect user name or password.")
			return
		}
		b := make([]byte, 16)
		rand.Read(b)
		id := hex.EncodeToString(b)
		f.mu.Lock()
		f.sessions[id] = time.Now()
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "vmware_soap_session", Value: id, Path: "/", HttpOnly: true})
		f.answer(w, op, `<returnval><key>`+id+`</key><userName>`+html.EscapeString(l.User)+`</userName><fullName>sim</fullName><loginTime>`+time.Now().UTC().Format(time.RFC3339)+`</loginTime><lastActiveTime>`+time.Now().UTC().Format(time.RFC3339)+`</lastActiveTime><locale>en</locale><messageLocale>en</messageLocale><extensionSession>false</extensionSession><ipAddress>127.0.0.1</ipAddress><userAgent>sim</userAgent><callCount>0</callCount></returnval>`)
	case "Logout":
		if c, err := r.Cookie("vmware_soap_session"); err == nil {
			f.mu.Lock()
			delete(f.sessions, strings.Trim(c.Value, `"`))
			f.mu.Unlock()
		}
		f.answer(w, op, "")
	case "CurrentTime":
		f.answer(w, op, "<returnval>"+time.Now().UTC().Format(time.RFC3339)+"</returnval>")
	case "CreateContainerView":
		f.mu.Lock()
		f.views++
		n := f.views
		f.mu.Unlock()
		f.answer(w, op, fmt.Sprintf(`<returnval type="ContainerView">session[sim]%d</returnval>`, n))
	case "RetrievePropertiesEx":
		f.retrieve(w, in)
	case "ContinueRetrievePropertiesEx":
		var t struct {
			Token string `xml:"token"`
		}
		xml.Unmarshal(in, &t)
		f.mu.Lock()
		pg, ok := f.tokens[t.Token]
		delete(f.tokens, t.Token)
		f.mu.Unlock()
		if !ok {
			f.fault(w, "InvalidArgument", "token")
			return
		}
		f.page(w, op, pg)
	case "QueryPerf":
		f.queryPerf(w, in)
	default:
		f.fault(w, "MethodNotFound", "method "+op+" not served by the simulator")
	}
}

func (f *vcFake) authed(r *http.Request) bool {
	c, err := r.Cookie("vmware_soap_session")
	if err != nil {
		return false
	}
	id := strings.Trim(c.Value, `"`)
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.sessions[id]
	if !ok || time.Since(at) > VCenterSessionIdle {
		delete(f.sessions, id)
		return false
	}
	f.sessions[id] = time.Now()
	return true
}

func (f *vcFake) serviceContent() string {
	return `<returnval><rootFolder type="Folder">group-d1</rootFolder><propertyCollector type="PropertyCollector">propertyCollector</propertyCollector>` +
		`<viewManager type="ViewManager">ViewManager</viewManager><about><name>VMware vCenter Server</name><fullName>VMware vCenter Server 8.0.3 build-24022515</fullName>` +
		`<vendor>VMware, Inc.</vendor><version>8.0.3</version><build>24022515</build><osType>linux-x64</osType><productLineId>vpx</productLineId>` +
		`<apiType>VirtualCenter</apiType><apiVersion>8.0.3.0</apiVersion><instanceUuid>` + VCID(f.vc) + `</instanceUuid></about>` +
		`<sessionManager type="SessionManager">SessionManager</sessionManager><perfManager type="PerformanceManager">PerfMgr</perfManager></returnval>`
}

type vcRetrieve struct {
	Spec []struct {
		PropSet []struct {
			Type  string   `xml:"type"`
			Paths []string `xml:"pathSet"`
		} `xml:"propSet"`
		ObjectSet []struct {
			Obj struct {
				Type  string `xml:"type,attr"`
				Value string `xml:",chardata"`
			} `xml:"obj"`
		} `xml:"objectSet"`
	} `xml:"specSet"`
	Options struct {
		Max int `xml:"maxObjects"`
	} `xml:"options"`
}

func (f *vcFake) retrieve(w http.ResponseWriter, in []byte) {
	var q vcRetrieve
	if err := xml.Unmarshal(in, &q); err != nil || len(q.Spec) == 0 || len(q.Spec[0].PropSet) == 0 {
		f.fault(w, "InvalidArgument", "specSet")
		return
	}
	s := q.Spec[0]
	typ := s.PropSet[0].Type
	var refs []string
	for _, o := range s.ObjectSet {
		if o.Obj.Type == "ContainerView" {
			refs = append(refs, f.all(typ)...)
		} else {
			refs = append(refs, o.Obj.Value)
		}
	}
	size := q.Options.Max
	if size <= 0 {
		size = len(refs) + 1
	}
	f.page(w, "RetrievePropertiesEx", vcPage{typ: typ, paths: s.PropSet[0].Paths, refs: refs, size: size})
}

func (f *vcFake) all(typ string) []string {
	var out []string
	switch typ {
	case "HostSystem":
		for _, i := range f.hosts {
			out = append(out, fmt.Sprintf("host-%d", i))
		}
	case "VirtualMachine":
		for _, i := range f.vms {
			out = append(out, fmt.Sprintf("vm-%d", 1000+i))
		}
	case "Datastore":
		for i := range f.ds {
			out = append(out, fmt.Sprintf("datastore-%d", i+1))
		}
	case "ClusterComputeResource":
		for i := range f.clusters {
			out = append(out, fmt.Sprintf("domain-c%d", i+1))
		}
	case "StoragePod":
		for i := range f.pods {
			out = append(out, fmt.Sprintf("group-p%d", i+1))
		}
	}
	return out
}

func (f *vcFake) page(w http.ResponseWriter, op string, pg vcPage) {
	var b bytes.Buffer
	b.WriteString("<returnval>")
	end := min(len(pg.refs), pg.off+pg.size)
	if end < len(pg.refs) {
		f.mu.Lock()
		f.ntok++
		tok := strconv.Itoa(f.ntok)
		next := pg
		next.off = end
		f.tokens[tok] = next
		f.mu.Unlock()
		b.WriteString("<token>" + tok + "</token>")
	}
	for _, ref := range pg.refs[pg.off:end] {
		fmt.Fprintf(&b, `<objects><obj type="%s">%s</obj>`, pg.typ, ref)
		for _, p := range pg.paths {
			if v := f.prop(pg.typ, ref, p); v != "" {
				b.WriteString("<propSet><name>" + p + "</name>" + v + "</propSet>")
			}
		}
		b.WriteString("</objects>")
	}
	b.WriteString("</returnval>")
	f.answer(w, op, b.String())
}

func vStr(s string) string { return `<val xsi:type="xsd:string">` + html.EscapeString(s) + `</val>` }
func vRef(t, v string) string {
	return `<val type="` + t + `" xsi:type="ManagedObjectReference">` + v + `</val>`
}

func (f *vcFake) clusterRef(name string) string {
	for i, c := range f.clusters {
		if c == name {
			return fmt.Sprintf("domain-c%d", i+1)
		}
	}
	return ""
}

func (f *vcFake) dsRef(name string) string {
	for i, d := range f.ds {
		if d.Name == name {
			return fmt.Sprintf("datastore-%d", i+1)
		}
	}
	return ""
}

// wwnLong is a WWN as vSphere's long (decimal).
func wwnLong(w string) string {
	u, err := strconv.ParseUint(strings.NewReplacer(":", "", "-", "").Replace(w), 16, 64)
	if err != nil {
		return "0"
	}
	return strconv.FormatInt(int64(u), 10)
}

// vcPath is one path of a LUN on a sim host.
type vcPath struct {
	hba, target, state string
}

// hostPaths are a host's paths per LUN: PowerMax LUNs on its zoned FE
// ports, NetApp LUNs on the LIFs of its ONTAP cluster, PowerFlex volumes
// through the SDC; the planted multipath faults of vc01 (MPBadHosts) as in
// the kuparashit export.
func (f *vcFake) hostPaths(i int) (map[string][]vcPath, map[string]kupMP) {
	e := f.e
	h := e.Hosts[i]
	t, nfe := e.FEZone(h)
	mp := kupMultipath(h.LUNs, f.bad[h.VC+"/"+h.Name], 2*nfe, 2*LIFsPerFabric)
	na := e.NetAppClusterIdx(h.Cluster)
	out := map[string][]vcPath{}
	for _, n := range h.LUNs {
		m, ok := mp[n]
		if !ok {
			out[n] = []vcPath{{state: "active"}} // PowerFlex: one SDC path, no FC
			continue
		}
		var targets []vcPath
		if strings.HasPrefix(n, "naa.600a0980") {
			c := 0
			if len(na) > 0 {
				c = na[0]
			}
			for fab := 0; fab < 2; fab++ {
				for k := 0; k < LIFsPerFabric; k++ {
					targets = append(targets, vcPath{hba: h.HBA[fab], target: NetAppLIF(c, fab, k)})
				}
			}
		} else {
			ports := e.FEPorts[h.Array]
			for fab := 0; fab < 2; fab++ {
				for k := t; k < t+nfe; k++ {
					if p := 2*k + fab; p < len(ports) {
						targets = append(targets, vcPath{hba: h.HBA[fab], target: ports[p]})
					}
				}
			}
		}
		var ps []vcPath
		for j, st := range m.PathStates {
			p := vcPath{state: st}
			if j < len(targets) {
				p.hba, p.target = targets[j].hba, targets[j].target
			}
			ps = append(ps, p)
		}
		out[n] = ps
	}
	return out, mp
}

func wwnn(wwpn string) string { return "20:00" + strings.TrimPrefix(wwpn, wwpn[:5]) }

// lunUUID is the vml id ESXi gives a SCSI device: 0200 0000 00 + NAA + vendor.
func lunUUID(naa string) string {
	return "0200000000" + strings.TrimPrefix(strings.TrimPrefix(naa, "naa."), "eui.") + "53594d4d4554"
}

func (f *vcFake) prop(typ, ref, path string) string {
	e := f.e
	switch typ {
	case "ClusterComputeResource", "StoragePod":
		n, _ := strconv.Atoi(ref[strings.LastIndexAny(ref, "cp")+1:])
		list := f.clusters
		if typ == "StoragePod" {
			list = f.pods
		}
		if path == "name" && n >= 1 && n <= len(list) {
			return vStr(list[n-1])
		}
	case "HostSystem":
		i, ok := f.hostIdx[ref]
		if !ok {
			return ""
		}
		h := e.Hosts[i]
		switch path {
		case "name":
			return vStr(h.Name)
		case "parent":
			return vRef("ClusterComputeResource", f.clusterRef(h.Cluster))
		case "runtime.connectionState":
			return `<val xsi:type="HostSystemConnectionState">connected</val>`
		case "runtime.inMaintenanceMode":
			return `<val xsi:type="xsd:boolean">false</val>`
		case "summary.config.product.version":
			return vStr("8.0.3")
		case "summary.config.product.build":
			if e.rolloutHost(h) {
				return vStr(strings.TrimPrefix(simESXiNew, "8.0.3-"))
			}
			return vStr(strings.TrimPrefix(simESXi, "8.0.3-"))
		case "config.multipathState":
			paths, _ := f.hostPaths(i)
			var b strings.Builder
			b.WriteString(`<val xsi:type="HostMultipathStateInfo">`)
			for _, n := range sortedKeys(paths) {
				for j, p := range paths[n] {
					name := fmt.Sprintf("sdc.%s-%d-%s", h.Name, j, n)
					if p.hba != "" {
						name = "fc." + hexWWN(wwnn(p.hba)) + ":" + hexWWN(p.hba) + "-fc." + hexWWN(wwnn(p.target)) + ":" + hexWWN(p.target) + "-" + n
					}
					st := p.state
					if st == "" {
						st = "active"
					}
					b.WriteString("<path><name>" + name + "</name><pathState>" + st + "</pathState></path>")
				}
			}
			b.WriteString("</val>")
			return b.String()
		case "config.storageDevice.hostBusAdapter":
			var b strings.Builder
			b.WriteString(`<val xsi:type="ArrayOfHostHostBusAdapter"><HostHostBusAdapter xsi:type="HostBlockHba"><key>key-vim.host.BlockHba-vmhba0</key><device>vmhba0</device><bus>3</bus><status>unknown</status><model>Cisco 12G SAS RAID</model><driver>lsi_mr3</driver><pci>0000:03:00.0</pci></HostHostBusAdapter>`)
			drv := strings.Fields(simHBADriver)[0]
			for k, w := range h.HBA {
				fmt.Fprintf(&b, `<HostHostBusAdapter xsi:type="HostFibreChannelHba"><key>key-vim.host.FibreChannelHba-vmhba%d</key><device>vmhba%d</device><bus>%d</bus><status>online</status><model>Cisco VIC FCoE HBA Driver</model><driver>%s</driver><pci>0000:%02d:00.0</pci><portWorldWideName>%s</portWorldWideName><nodeWorldWideName>%s</nodeWorldWideName><portType>fabric</portType><speed>32</speed></HostHostBusAdapter>`,
					k+2, k+2, 6+k, drv, 6+k, wwnLong(w), wwnLong(wwnn(w)))
			}
			b.WriteString("</val>")
			return b.String()
		case "config.storageDevice.scsiLun":
			_, mp := f.hostPaths(i)
			var b strings.Builder
			b.WriteString(`<val xsi:type="ArrayOfScsiLun">`)
			for _, n := range h.LUNs {
				qd := 64
				if m, ok := mp[n]; ok && m.DQLen > 0 {
					qd = m.DQLen
				}
				u := lunUUID(n)
				fmt.Fprintf(&b, `<ScsiLun xsi:type="HostScsiDisk"><deviceName>/vmfs/devices/disks/%s</deviceName><deviceType>disk</deviceType><key>key-vim.host.ScsiDisk-%s</key><uuid>%s</uuid><canonicalName>%s</canonicalName><displayName>Local disk (%s)</displayName><lunType>disk</lunType><vendor>EMC</vendor><model>SYMMETRIX</model><queueDepth>%d</queueDepth><operationalState>ok</operationalState><capacity><block>2147483648</block><blockSize>512</blockSize></capacity></ScsiLun>`,
					n, u, u, n, n, qd)
			}
			b.WriteString("</val>")
			return b.String()
		case "config.storageDevice.multipathInfo":
			paths, mp := f.hostPaths(i)
			var b strings.Builder
			b.WriteString(`<val xsi:type="HostMultipathInfo">`)
			for _, n := range h.LUNs {
				u := lunUUID(n)
				psp, satp := "VMW_PSP_RR", "VMW_SATP_SYMM"
				if m, ok := mp[n]; ok {
					psp, satp = m.PathPolicy, m.SATP
					if psp == "MRU" {
						psp = "VMW_PSP_MRU"
					}
				} else {
					psp, satp = "VMW_PSP_FIXED", "VMW_SATP_LOCAL"
				}
				fmt.Fprintf(&b, `<lun><key>key-vim.host.MultipathInfo.LogicalUnit-%s</key><id>%s</id><lun>key-vim.host.ScsiDisk-%s</lun>`, u, u, u)
				for j, p := range paths[n] {
					fmt.Fprintf(&b, `<path><key>key-vim.host.MultipathInfo.Path-vmhba2:C0:T%d:L%d</key><name>vmhba2:C0:T%d:L%d</name><pathState>%s</pathState><state>%s</state><isWorkingPath>%t</isWorkingPath><adapter>key-vim.host.FibreChannelHba-vmhba2</adapter><lun>key-vim.host.MultipathInfo.LogicalUnit-%s</lun></path>`,
						j, j, j, j, p.state, p.state, j == 0, u)
				}
				fmt.Fprintf(&b, `<policy xsi:type="HostMultipathInfoLogicalUnitPolicy"><policy>%s</policy></policy><storageArrayTypePolicy><policy>%s</policy></storageArrayTypePolicy></lun>`, psp, satp)
			}
			b.WriteString("</val>")
			return b.String()
		}
	case "VirtualMachine":
		i, ok := f.vmIdx[ref]
		if !ok {
			return ""
		}
		v := e.VMs[i]
		switch path {
		case "name":
			return vStr(v.Name)
		case "runtime.host":
			for _, hi := range f.hosts {
				if e.Hosts[hi].Name == v.Host {
					return vRef("HostSystem", fmt.Sprintf("host-%d", hi))
				}
			}
			return ""
		case "runtime.powerState":
			return `<val xsi:type="VirtualMachinePowerState">poweredOn</val>`
		case "config.template":
			return `<val xsi:type="xsd:boolean">false</val>`
		case "config.hardware.numCPU":
			return `<val xsi:type="xsd:int">4</val>`
		case "summary.config.vmPathName":
			return vStr("[" + v.Datastore + "] " + v.Name + "/" + v.Name + ".vmx")
		case "datastore":
			var b strings.Builder
			b.WriteString(`<val xsi:type="ArrayOfManagedObjectReference">`)
			for _, d := range append([]string{v.Datastore}, v.DataDS...) {
				if r := f.dsRef(d); r != "" {
					b.WriteString(`<ManagedObjectReference type="Datastore" xsi:type="ManagedObjectReference">` + r + `</ManagedObjectReference>`)
				}
			}
			b.WriteString("</val>")
			return b.String()
		case "config.hardware.device":
			var b strings.Builder
			b.WriteString(`<val xsi:type="ArrayOfVirtualDevice"><VirtualDevice xsi:type="ParaVirtualSCSIController"><key>1000</key><deviceInfo><label>SCSI controller 0</label><summary>VMware paravirtual SCSI</summary></deviceInfo><busNumber>0</busNumber></VirtualDevice>`)
			b.WriteString(`<VirtualDevice xsi:type="VirtualVmxnet3"><key>4000</key><deviceInfo><label>Network adapter 1</label><summary>VM Network</summary></deviceInfo><macAddress>00:50:56:00:00:01</macAddress></VirtualDevice>`)
			key := 2000
			disk := func(backing string, size int64, label int) {
				fmt.Fprintf(&b, `<VirtualDevice xsi:type="VirtualDisk"><key>%d</key><deviceInfo><label>Hard disk %d</label><summary>%d KB</summary></deviceInfo>%s<controllerKey>1000</controllerKey><unitNumber>%d</unitNumber><capacityInKB>%d</capacityInKB><capacityInBytes>%d</capacityInBytes></VirtualDevice>`,
					key, label, size>>10, backing, key-2000, size>>10, size)
				key++
			}
			for k, d := range append([]string{v.Datastore}, v.DataDS...) {
				disk(fmt.Sprintf(`<backing xsi:type="VirtualDiskFlatVer2BackingInfo"><fileName>[%s] %s/%s_%d.vmdk</fileName><datastore type="Datastore">%s</datastore><diskMode>persistent</diskMode><thinProvisioned>true</thinProvisioned></backing>`,
					html.EscapeString(d), v.Name, v.Name, k, f.dsRef(d)), 100<<30, k+1)
			}
			for k, n := range v.RDMs {
				dev := "/vmfs/devices/disks/" + n
				if k%3 == 1 { // some answers name the device by its vml id
					dev = "/vmfs/devices/disks/vml." + lunUUID(n)
				}
				disk(fmt.Sprintf(`<backing xsi:type="VirtualDiskRawDiskMappingVer1BackingInfo"><fileName>[%s] %s/%s_rdm%d.vmdk</fileName><datastore type="Datastore">%s</datastore><lunUuid>%s</lunUuid><deviceName>%s</deviceName><compatibilityMode>physicalMode</compatibilityMode><diskMode>independent_persistent</diskMode></backing>`,
					html.EscapeString(v.Datastore), v.Name, v.Name, k, f.dsRef(v.Datastore), lunUUID(n), dev), 1<<40, len(v.DataDS)+k+2)
			}
			b.WriteString("</val>")
			return b.String()
		}
	case "Datastore":
		i, ok := f.dsIdx[ref]
		if !ok {
			return ""
		}
		d := f.ds[i]
		typ := "VMFS"
		switch {
		case strings.HasPrefix(d.NotSAN, "vsan"):
			typ = "vsan"
		case d.NoNAA != "":
			typ = "NFS"
		}
		switch path {
		case "name":
			return vStr(d.Name)
		case "parent":
			for k, p := range f.pods {
				if p == d.Cluster {
					return vRef("StoragePod", fmt.Sprintf("group-p%d", k+1))
				}
			}
			return vRef("Folder", "group-s5")
		case "summary.type":
			return vStr(typ)
		case "summary.capacity":
			return `<val xsi:type="xsd:long">` + strconv.FormatInt(d.Size, 10) + `</val>`
		case "summary.url":
			if typ == "vsan" {
				return vStr("ds:///vmfs/volumes/" + d.NotSAN + "/")
			}
			return vStr("ds:///vmfs/volumes/" + simUUID("ds/" + f.vc + "/" + d.Name)[:23] + "/")
		case "info":
			free := d.Size / 3
			switch typ {
			case "NFS":
				return fmt.Sprintf(`<val xsi:type="NasDatastoreInfo"><name>%s</name><url>ds:///vmfs/volumes/x/</url><freeSpace>%d</freeSpace><nas><name>%s</name><capacity>%d</capacity><remoteHost>10.20.0.5</remoteHost><remotePath>/vol/%s</remotePath><type>NFS</type></nas></val>`,
					html.EscapeString(d.Name), free, html.EscapeString(d.Name), d.Size, html.EscapeString(d.Name))
			case "vsan":
				return fmt.Sprintf(`<val xsi:type="VsanDatastoreInfo"><name>%s</name><url>ds:///vmfs/volumes/%s/</url><freeSpace>%d</freeSpace></val>`, html.EscapeString(d.Name), d.NotSAN, free)
			}
			ext := d.Extents
			if len(ext) == 0 {
				ext = []string{d.NAA}
			}
			var b strings.Builder
			fmt.Fprintf(&b, `<val xsi:type="VmfsDatastoreInfo"><name>%s</name><url>ds:///vmfs/volumes/x/</url><freeSpace>%d</freeSpace><vmfs><type>VMFS</type><name>%s</name><capacity>%d</capacity><blockSizeMb>1</blockSizeMb><version>6.82</version>`,
				html.EscapeString(d.Name), free, html.EscapeString(d.Name), d.Size)
			for _, x := range ext {
				b.WriteString("<extent><diskName>" + x + "</diskName><partition>1</partition></extent>")
			}
			b.WriteString("</vmfs></val>")
			return b.String()
		}
	case "PerformanceManager":
		if path == "perfCounter" {
			var b strings.Builder
			b.WriteString(`<val xsi:type="ArrayOfPerfCounterInfo">`)
			for _, c := range vcCounters {
				g, rest, _ := strings.Cut(c.name, ".")
				n, roll, _ := strings.Cut(rest, ".")
				fmt.Fprintf(&b, `<PerfCounterInfo><key>%d</key><nameInfo><label>%s</label><summary>%s</summary><key>%s</key></nameInfo><groupInfo><label>%s</label><summary>%s</summary><key>%s</key></groupInfo><unitInfo><label>%s</label><summary>%s</summary><key>%s</key></unitInfo><rollupType>%s</rollupType><statsType>rate</statsType><level>%d</level><perDeviceLevel>3</perDeviceLevel></PerfCounterInfo>`,
					c.key, n, n, n, g, g, g, c.unit, c.unit, c.unit, roll, c.level)
			}
			b.WriteString("</val>")
			return b.String()
		}
	}
	return ""
}

func hexWWN(w string) string {
	return strings.NewReplacer(":", "", "-", "").Replace(strings.ToLower(w))
}

type vcCounter struct {
	key   int
	name  string
	unit  string
	level int
	aria  string // the Aria stat key whose fake value it carries ("" none)
}

// vcCounters: the counters the fake vCenter lists (vCenter's own ids differ;
// SANset looks them up by name).
var vcCounters = []vcCounter{
	{2, "cpu.usage.average", "percent", 1, ""},
	{12, "cpu.ready.summation", "millisecond", 1, ""},
	{24, "mem.usage.average", "percent", 1, ""},
	{29, "mem.swapped.average", "kiloBytes", 2, ""},
	{33, "mem.vmmemctl.average", "kiloBytes", 1, ""},
	{143, "net.received.average", "kiloBytesPerSecond", 2, ""},
	{144, "net.transmitted.average", "kiloBytesPerSecond", 2, ""},
	{405, "cpu.readiness.average", "percent", 1, "cpu|readyPct"},
	{171, "virtualDisk.numberReadAveraged.average", "number", 1, "virtualDisk|numberReadAveraged_average"},
	{172, "virtualDisk.numberWriteAveraged.average", "number", 1, "virtualDisk|numberWriteAveraged_average"},
	{173, "virtualDisk.read.average", "kiloBytesPerSecond", 2, "virtualDisk|read_average"},
	{174, "virtualDisk.write.average", "kiloBytesPerSecond", 2, "virtualDisk|write_average"},
	{175, "virtualDisk.totalReadLatency.average", "millisecond", 1, "virtualDisk|totalReadLatency_average"},
	{176, "virtualDisk.totalWriteLatency.average", "millisecond", 1, "virtualDisk|totalWriteLatency_average"},
	{177, "virtualDisk.readOIO.latest", "number", 4, "virtualDisk|vDiskOIO"},
	{178, "virtualDisk.writeOIO.latest", "number", 4, "virtualDisk|vDiskOIO"},
	{290, "storageAdapter.numberReadAveraged.average", "number", 3, ""},
	{291, "storageAdapter.numberWriteAveraged.average", "number", 3, ""},
	{292, "storageAdapter.read.average", "kiloBytesPerSecond", 3, ""},
	{293, "storageAdapter.write.average", "kiloBytesPerSecond", 3, ""},
	{294, "storageAdapter.totalReadLatency.average", "millisecond", 2, ""},
	{295, "storageAdapter.totalWriteLatency.average", "millisecond", 2, ""},
	{300, "storageAdapter.outstandingIOs.average", "number", 4, ""},
	{301, "storageAdapter.queueLatency.average", "millisecond", 4, ""},
	{130, "disk.deviceLatency.average", "millisecond", 2, ""},
	{131, "disk.kernelLatency.average", "millisecond", 2, ""},
	{132, "disk.queueLatency.average", "millisecond", 2, ""},
	{133, "disk.totalLatency.average", "millisecond", 2, ""},
}

func vcCounterByKey(k int) (vcCounter, bool) {
	for _, c := range vcCounters {
		if c.key == k {
			return c, true
		}
	}
	return vcCounter{}, false
}

type vcPerfQuery struct {
	Spec []struct {
		Entity struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"entity"`
		Start string `xml:"startTime"`
		End   string `xml:"endTime"`
		IDs   []struct {
			Counter  int    `xml:"counterId"`
			Instance string `xml:"instance"`
		} `xml:"metricId"`
		Interval int `xml:"intervalId"`
	} `xml:"querySpec"`
}

// queryPerf answers QueryPerf in CSV form: 20-second samples of the last
// hour, or 5-minute samples of the last day.
func (f *vcFake) queryPerf(w http.ResponseWriter, in []byte) {
	var q vcPerfQuery
	if err := xml.Unmarshal(in, &q); err != nil {
		f.fault(w, "InvalidArgument", "querySpec")
		return
	}
	now := time.Now().UTC()
	var b strings.Builder
	for _, s := range q.Spec {
		iv := s.Interval
		if iv != 300 {
			iv = 20
		}
		keep := time.Hour
		if iv == 300 {
			keep = 24 * time.Hour
		}
		start, _ := time.Parse(time.RFC3339, s.Start)
		end, err := time.Parse(time.RFC3339, s.End)
		if err != nil || end.After(now) {
			end = now
		}
		ivd := time.Duration(iv) * time.Second
		last := now.Add(-ivd).Truncate(ivd) // the newest sample that is complete
		if iv == 20 {
			last = now.Add(-20 * time.Second).Truncate(ivd)
		} else {
			last = now.Add(-time.Minute).Truncate(ivd)
		}
		var times []time.Time
		for t := maxTime(start, now.Add(-keep)).Truncate(ivd).Add(ivd); !t.After(end) && !t.After(last); t = t.Add(ivd) {
			if t.After(start) {
				times = append(times, t)
			}
		}
		ent := s.Entity.Value
		if len(times) == 0 {
			continue
		}
		var info strings.Builder
		for i, t := range times {
			if i > 0 {
				info.WriteByte(',')
			}
			info.WriteString(strconv.Itoa(iv) + "," + t.Format(time.RFC3339))
		}
		var vals strings.Builder
		for _, id := range s.IDs {
			c, ok := vcCounterByKey(id.Counter)
			if !ok {
				continue
			}
			for _, inst := range f.instances(s.Entity.Type, ent, c, id.Instance) {
				vals.WriteString(fmt.Sprintf(`<value><id><counterId>%d</counterId><instance>%s</instance></id><value>`, c.key, inst))
				for i, t := range times {
					if i > 0 {
						vals.WriteByte(',')
					}
					vals.WriteString(f.value(s.Entity.Type, ent, c, inst, t))
				}
				vals.WriteString("</value></value>")
			}
		}
		fmt.Fprintf(&b, `<returnval xsi:type="PerfEntityMetricCSV"><entity type="%s">%s</entity><sampleInfoCSV>%s</sampleInfoCSV>%s</returnval>`, s.Entity.Type, ent, info.String(), vals.String())
	}
	f.answer(w, "QueryPerf", b.String())
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// instances are the instances an entity has for a counter asked with inst
// ("*" all, "" the aggregate, else that one).
func (f *vcFake) instances(typ, ref string, c vcCounter, inst string) []string {
	group, _, _ := strings.Cut(c.name, ".")
	switch {
	case typ == "VirtualMachine" && group == "virtualDisk":
		if inst == "*" || inst == "scsi0:0" {
			return []string{"scsi0:0"}
		}
		return nil
	case typ == "HostSystem" && group == "storageAdapter":
		if inst == "*" {
			return []string{"vmhba0", "vmhba2", "vmhba3"}
		}
		return []string{inst}
	case typ == "HostSystem" && group == "disk":
		if inst == "*" || inst == "" {
			return nil
		}
		i, ok := f.hostIdx[ref]
		if !ok {
			return nil
		}
		for _, n := range f.e.Hosts[i].LUNs {
			if n == inst {
				return []string{inst}
			}
		}
		return nil
	}
	if inst == "*" || inst == "" {
		return []string{""}
	}
	return nil
}

// value is a sample's value: VM disk numbers are Aria's value for the
// 5-minute window the sample ends in (same noise, same hot VMs), so the
// collector's 5-minute averages equal the Aria fake's points. A real vCenter
// sends whole numbers (xsd:long); the fake keeps two decimals so the two
// reads compare exactly (the parser takes either).
func (f *vcFake) value(typ, ref string, c vcCounter, inst string, t time.Time) string {
	e := f.e
	b := t.Truncate(step)
	if !b.Equal(t) {
		b = b.Add(step)
	}
	switch typ {
	case "VirtualMachine":
		i, ok := f.vmIdx[ref]
		if !ok {
			return "-1"
		}
		id := AriaID(e.VMs[i])
		if c.aria != "" {
			base := 0.6 + 2*noise(id+c.aria, b.Unix())
			if f.hot[id] && c.aria != "cpu|readyPct" {
				base *= 12
			}
			base = math.Round(base*100) / 100
			switch {
			case strings.HasSuffix(c.name, "OIO.latest"):
				return strconv.FormatFloat(base/2, 'f', 3, 64)
			case c.unit == "percent":
				return strconv.Itoa(int(math.Round(base * 100)))
			}
			return strconv.FormatFloat(base, 'f', 2, 64)
		}
		v := noise(id+c.name, t.Unix())
		switch c.name {
		case "cpu.usage.average", "mem.usage.average":
			return strconv.Itoa(int(1000 + 4000*v))
		case "cpu.ready.summation":
			return strconv.Itoa(int(100 + 400*v))
		case "mem.swapped.average", "mem.vmmemctl.average":
			if fnvIdx(id, 40) == 0 {
				return strconv.Itoa(int(262144 * (1 + v)))
			}
			return "0"
		}
		return strconv.Itoa(int(50 + 500*v))
	case "HostSystem":
		i, ok := f.hostIdx[ref]
		if !ok {
			return "-1"
		}
		h := e.Hosts[i]
		id := AriaHostID(h)
		group, rest, _ := strings.Cut(c.name, ".")
		stat, _, _ := strings.Cut(rest, ".")
		var base float64
		switch group {
		case "storageAdapter":
			base = 0.4 + 0.8*noise(id+inst+stat, 0)
			if strings.HasPrefix(stat, "number") {
				base = 200 + 800*noise(id+inst+stat, 0)
			} else if h.Name == f.slowHost && inst == f.slowHBA && strings.Contains(stat, "Latency") {
				base *= 30
			}
			if inst == "vmhba0" {
				base /= 10
			}
		case "disk":
			switch stat {
			case "deviceLatency", "totalLatency":
				base = 0.8 + 2*noise(id+inst+stat, 0)
			default:
				base = 0.02 + 0.05*noise(id+inst+stat, 0)
			}
		default:
			return strconv.Itoa(int(2000 + 3000*noise(id+c.name, t.Unix())))
		}
		v := base * (0.9 + 0.2*noise(id+inst+stat, b.Unix()))
		return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	}
	return "-1"
}

// AriaValue is the Aria fake's 5-minute value of a VM stat key at t (for
// comparing a vCenter read directly with Aria).
func AriaValue(e *Estate, v *VM, key string, t time.Time) float64 {
	id := AriaID(v)
	base := 0.6 + 2*noise(id+key, t.Unix())
	if e.hotVMs()[id] && key != "cpu|readyPct" {
		base *= 12
	}
	return math.Round(base*100) / 100
}
