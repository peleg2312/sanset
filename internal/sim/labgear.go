package sim

// Lab gear for game days lab mode (internal/gamelab, docs/gamedays.md):
// a fake ONTAP REST lab cluster, a fake MDS NX-API lab switch and a govmomi
// simulator vCenter, each keeping state, so the allow-listed actions can be
// applied, read back and undone without a real lab. `sansim -lab` serves
// them on 127.0.0.1:19060-19062 and writes <dir>/gamelab.yaml.

import (
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// Lab gear credentials (the lab-only account the written settings name;
// the password is given to SANset in SANSET_LAB_PW).
const (
	LabUser     = "gamelab"
	LabPassword = "lab-only"
)

// LabNAA is the FC device the lab vCenter's hosts see (VMW_PSP_RR at start).
const LabNAA = "naa.600a098038314d2d4a5d4f6c61623031"

func labAuth(w http.ResponseWriter, r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	if ok && subtle.ConstantTimeCompare([]byte(u), []byte(LabUser)) == 1 && subtle.ConstantTimeCompare([]byte(p), []byte(LabPassword)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="lab"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

// ---------------------------------------------------------------- ONTAP

// LabONTAP is a fake ONTAP REST lab cluster: SVM svm_lab with LUNs
// /vol/lab_vol1/lun1 (no QoS policy) and /vol/lab_vol1/lun2 (pg_gold), QoS
// policy pg_gold, FC LIFs lab_fc_01 and lab_fc_02 (enabled). QoS policy
// create and delete answer 202 with a job that runs once, then succeeds.
type LabONTAP struct {
	mu       sync.Mutex
	luns     map[string]*labLUN    // by uuid
	policies map[string]*labPolicy // by uuid
	lifs     map[string]*labLIF    // by uuid
	jobs     map[string]int        // uuid -> GETs left before success
	fail     map[string]string     // job uuid -> failure message
	seq      int
	reqs     []string
}

type labLUN struct{ uuid, svm, name, policy string }
type labPolicy struct {
	uuid, svm, name string
	iops            int
}
type labLIF struct {
	uuid, svm, name string
	enabled         bool
}

// NewLabONTAP is the lab cluster in its starting state.
func NewLabONTAP() *LabONTAP {
	o := &LabONTAP{luns: map[string]*labLUN{}, policies: map[string]*labPolicy{}, lifs: map[string]*labLIF{}, jobs: map[string]int{}, fail: map[string]string{}}
	o.luns["lun-0001"] = &labLUN{"lun-0001", "svm_lab", "/vol/lab_vol1/lun1", ""}
	o.luns["lun-0002"] = &labLUN{"lun-0002", "svm_lab", "/vol/lab_vol1/lun2", "pg_gold"}
	o.policies["qos-0001"] = &labPolicy{"qos-0001", "svm_lab", "pg_gold", 50000}
	o.lifs["lif-0001"] = &labLIF{"lif-0001", "svm_lab", "lab_fc_01", true}
	o.lifs["lif-0002"] = &labLIF{"lif-0002", "svm_lab", "lab_fc_02", true}
	return o
}

// Requests are the changing requests so far ("POST /api/... {body}"), in order.
func (o *LabONTAP) Requests() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.reqs...)
}

// LUNPolicy is the QoS policy of a LUN by path ("" when none).
func (o *LabONTAP) LUNPolicy(path string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, l := range o.luns {
		if l.name == path {
			return l.policy
		}
	}
	return "?"
}

// HasPolicy reports whether a QoS policy exists.
func (o *LabONTAP) HasPolicy(name string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.policyByName(name) != nil
}

// LIFEnabled is a FC LIF's admin state.
func (o *LabONTAP) LIFEnabled(name string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, l := range o.lifs {
		if l.name == name {
			return l.enabled
		}
	}
	return false
}

func (o *LabONTAP) policyByName(name string) *labPolicy {
	for _, p := range o.policies {
		if p.name == name {
			return p
		}
	}
	return nil
}

func ontapErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg, "code": "917927"}})
}

func ontapJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (o *LabONTAP) job(w http.ResponseWriter, failMsg string) {
	o.seq++
	id := fmt.Sprintf("job-%04d", o.seq)
	o.jobs[id] = 1
	if failMsg != "" {
		o.fail[id] = failMsg
	}
	ontapJSON(w, http.StatusAccepted, map[string]any{"job": map[string]any{"uuid": id,
		"_links": map[string]any{"self": map[string]string{"href": "/api/cluster/jobs/" + id}}}})
}

func (o *LabONTAP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !labAuth(w, r) {
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	o.mu.Lock()
	defer o.mu.Unlock()
	if r.Method != http.MethodGet {
		o.reqs = append(o.reqs, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
	}
	q := r.URL.Query()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/storage/luns":
		recs := []map[string]any{}
		for _, l := range o.luns {
			if l.svm == q.Get("svm.name") && l.name == q.Get("name") {
				rec := map[string]any{"uuid": l.uuid, "name": l.name}
				if l.policy != "" {
					rec["qos_policy"] = map[string]string{"name": l.policy, "uuid": o.policyByName(l.policy).uuid}
				}
				recs = append(recs, rec)
			}
		}
		ontapJSON(w, 200, map[string]any{"records": recs, "num_records": len(recs)})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/api/storage/luns/"):
		l := o.luns[strings.TrimPrefix(path, "/api/storage/luns/")]
		if l == nil {
			ontapErr(w, 404, "LUN not found")
			return
		}
		var b struct {
			QoS *struct {
				Name *string `json:"name"`
			} `json:"qos_policy"`
		}
		if json.Unmarshal(body, &b) != nil || b.QoS == nil || b.QoS.Name == nil {
			ontapErr(w, 400, "unexpected body")
			return
		}
		switch n := *b.QoS.Name; {
		case n == "": // the documented way to clear it
			l.policy = ""
		case o.policyByName(n) == nil:
			ontapErr(w, 400, fmt.Sprintf("QoS policy %q not found", n))
			return
		default:
			l.policy = n
		}
		ontapJSON(w, 200, map[string]any{})
	case r.Method == http.MethodGet && path == "/api/storage/qos/policies":
		recs := []map[string]any{}
		if p := o.policyByName(q.Get("name")); p != nil && p.svm == q.Get("svm.name") {
			recs = append(recs, map[string]any{"uuid": p.uuid, "name": p.name})
		}
		ontapJSON(w, 200, map[string]any{"records": recs, "num_records": len(recs)})
	case r.Method == http.MethodPost && path == "/api/storage/qos/policies":
		var b struct {
			Name string `json:"name"`
			SVM  struct {
				Name string `json:"name"`
			} `json:"svm"`
			Fixed struct {
				IOPS int `json:"max_throughput_iops"`
			} `json:"fixed"`
		}
		if json.Unmarshal(body, &b) != nil || b.Name == "" || b.SVM.Name == "" || b.Fixed.IOPS <= 0 {
			ontapErr(w, 400, "unexpected body")
			return
		}
		if o.policyByName(b.Name) != nil {
			ontapErr(w, 409, "duplicate entry")
			return
		}
		o.seq++
		id := fmt.Sprintf("qos-g%04d", o.seq)
		o.policies[id] = &labPolicy{id, b.SVM.Name, b.Name, b.Fixed.IOPS}
		o.job(w, "")
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/storage/qos/policies/"):
		id := strings.TrimPrefix(path, "/api/storage/qos/policies/")
		p := o.policies[id]
		if p == nil {
			ontapErr(w, 404, "policy not found")
			return
		}
		for _, l := range o.luns {
			if l.policy == p.name {
				o.job(w, "policy group "+p.name+" is in use")
				return
			}
		}
		delete(o.policies, id)
		o.job(w, "")
	case r.Method == http.MethodGet && path == "/api/cluster": // the Settings > Game lab connection test
		ontapJSON(w, 200, map[string]any{"name": "lab-ntap-01", "version": map[string]any{"full": "NetApp Release 9.14.1: Mon Jan 01 00:00:00 UTC 2024", "generation": 9, "major": 14, "minor": 1}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/cluster/jobs/"):
		id := strings.TrimPrefix(path, "/api/cluster/jobs/")
		left, ok := o.jobs[id]
		if !ok {
			ontapErr(w, 404, "job not found")
			return
		}
		state := "running"
		if left == 0 {
			state = "success"
			if m := o.fail[id]; m != "" {
				ontapJSON(w, 200, map[string]any{"uuid": id, "state": "failure", "message": m})
				return
			}
		} else {
			o.jobs[id] = left - 1
		}
		ontapJSON(w, 200, map[string]any{"uuid": id, "state": state, "message": state})
	case r.Method == http.MethodGet && path == "/api/network/fc/interfaces":
		recs := []map[string]any{}
		for _, l := range o.lifs {
			if l.svm == q.Get("svm.name") && l.name == q.Get("name") {
				recs = append(recs, map[string]any{"uuid": l.uuid, "name": l.name, "enabled": l.enabled})
			}
		}
		ontapJSON(w, 200, map[string]any{"records": recs, "num_records": len(recs)})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/api/network/fc/interfaces/"):
		l := o.lifs[strings.TrimPrefix(path, "/api/network/fc/interfaces/")]
		var b struct {
			Enabled *bool `json:"enabled"`
		}
		if l == nil {
			ontapErr(w, 404, "interface not found")
			return
		}
		if json.Unmarshal(body, &b) != nil || b.Enabled == nil {
			ontapErr(w, 400, "unexpected body")
			return
		}
		l.enabled = *b.Enabled
		ontapJSON(w, 200, map[string]any{})
	default:
		ontapErr(w, 404, "not served by the lab fake: "+r.Method+" "+path)
	}
}

// ---------------------------------------------------------------- MDS

// LabMDS is a fake MDS NX-API lab switch: interfaces fc1/1-fc1/8 (auto
// speed, fc1/2 at 8000; fc1/8 shut) and port-channel10; VSAN 10 (basic
// zoning) zone lab_z_esx01 in zoneset lab_zs_a, VSAN 20 (enhanced zoning)
// zone lab_z_esx02 in zoneset lab_zs_b.
type LabMDS struct {
	mu       sync.Mutex
	ports    map[string]*labPort
	order    []string
	zones    map[string][]string // "zone|vsan" -> member lines
	enhanced map[string]bool     // vsan -> enhanced zoning
	session  map[string]bool     // vsan -> an enhanced zoning session is open
	zonesets map[string]string   // "zoneset|vsan" -> ""
	active   map[string]int      // "zoneset|vsan" -> activations
	cmds     []string
}

type labPort struct {
	speed string // "" = auto (no line)
	shut  bool
}

// NewLabMDS is the lab switch in its starting state.
func NewLabMDS() *LabMDS {
	m := &LabMDS{ports: map[string]*labPort{}, zones: map[string][]string{}, enhanced: map[string]bool{"10": false, "20": true},
		session: map[string]bool{}, zonesets: map[string]string{"lab_zs_a|10": "", "lab_zs_b|20": ""}, active: map[string]int{}}
	for i := 1; i <= 8; i++ {
		n := fmt.Sprintf("fc1/%d", i)
		m.ports[n] = &labPort{}
		m.order = append(m.order, n)
	}
	m.ports["fc1/2"].speed = "8000"
	m.ports["fc1/8"].shut = true
	m.ports["port-channel10"] = &labPort{}
	m.order = append(m.order, "port-channel10")
	m.zones["lab_z_esx01|10"] = []string{"member pwwn 20:00:00:25:b5:aa:00:01", "member pwwn 50:0a:09:81:00:00:00:01"}
	m.zones["lab_z_esx02|20"] = []string{"member fcalias esx02_hba0", "member pwwn 50:0a:09:82:00:00:00:02"}
	return m
}

// Commands are the configuration lines run so far, in order.
func (m *LabMDS) Commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.cmds...)
}

// Port is an interface's configured speed ("auto" when none) and admin shut.
func (m *LabMDS) Port(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.ports[name]
	if p == nil {
		return "", false
	}
	if p.speed == "" {
		return "auto", p.shut
	}
	return p.speed, p.shut
}

// Zone is a zone's member lines.
func (m *LabMDS) Zone(zone, vsan string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.zones[zone+"|"+vsan]...)
}

// Activations is how often a zoneset was activated (and committed, for enhanced zoning).
func (m *LabMDS) Activations(zoneset, vsan string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[zoneset+"|"+vsan]
}

// Open reports an enhanced zoning session left open in vsan.
func (m *LabMDS) Open(vsan string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session[vsan]
}

var (
	labZoneCmd    = regexp.MustCompile(`^zone name (\S+) vsan (\d+)$`)
	labActivate   = regexp.MustCompile(`^zoneset activate name (\S+) vsan (\d+)$`)
	labCommit     = regexp.MustCompile(`^zone commit vsan (\d+)$`)
	labSpeed      = regexp.MustCompile(`^switchport speed (1000|2000|4000|8000|10000|16000|32000|64000|auto|auto max 2000)$`)
	labZoneStatus = regexp.MustCompile(`^show zone status vsan (\d+)$`)
)

type labOut struct {
	Input    string `json:"input"`
	Code     string `json:"code"`
	Msg      string `json:"msg"`
	Body     any    `json:"body"`
	CLIError string `json:"clierror,omitempty"`
}

func (m *LabMDS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !labAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/ins" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var req struct {
		API struct {
			Type  string `json:"type"`
			Input string `json:"input"`
		} `json:"ins_api"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var cmds []string
	for _, c := range strings.Split(req.API.Input, ";") {
		if c = strings.TrimSpace(c); c != "" {
			cmds = append(cmds, c)
		}
	}
	m.mu.Lock()
	var outs []labOut
	failed := false
	switch req.API.Type {
	case "cli_show_ascii", "cli_show":
		for _, c := range cmds {
			txt, err := m.show(c)
			if err != "" {
				outs, failed = append(outs, labOut{Input: c, Code: "400", Msg: "Input CLI command error", CLIError: err}), true
				continue
			}
			outs = append(outs, labOut{Input: c, Code: "200", Msg: "Success", Body: txt})
		}
	case "cli_conf":
		iface, zone := "", ""
		for _, c := range cmds {
			if failed {
				outs = append(outs, labOut{Input: c, Code: "400", Msg: "Command not ran due to previous failures"})
				continue
			}
			m.cmds = append(m.cmds, c)
			if err := m.conf(c, &iface, &zone); err != "" {
				outs, failed = append(outs, labOut{Input: c, Code: "400", Msg: "Input CLI command error", CLIError: err}), true
				continue
			}
			outs = append(outs, labOut{Input: c, Code: "200", Msg: "Success", Body: map[string]any{}})
		}
	default:
		outs, failed = []labOut{{Code: "400", Msg: "unsupported type " + req.API.Type}}, true
	}
	m.mu.Unlock()
	var output any = outs
	if len(outs) == 1 {
		output = outs[0]
	}
	code := http.StatusOK
	if failed {
		code = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"ins_api": map[string]any{"type": req.API.Type, "version": "1.0", "sid": "eoc",
		"outputs": map[string]any{"output": output}}})
}

func (m *LabMDS) show(c string) (string, string) {
	switch {
	case c == "show version": // the Settings > Game lab connection test
		return "Cisco Nexus Operating System (NX-OS) Software\n...\nSoftware\n  BIOS: version 2.12.0\n  NXOS: version 9.4(1a)\n...\n  Device name: lab-mds-01\n", ""
	case strings.HasPrefix(c, "show running-config interface "):
		n := strings.TrimPrefix(c, "show running-config interface ")
		if m.ports[n] == nil {
			return "", "% Invalid interface format"
		}
		return "\n!Command: show running-config interface " + n + "\n\nversion 9.4(1a)\n\n" + m.portText(n), ""
	case c == "show running-config":
		var b strings.Builder
		b.WriteString("\n!Command: show running-config\n\nversion 9.4(1a)\nvsan database\n  vsan 10\n  vsan 20\n")
		keys := make([]string, 0, len(m.zones))
		for k := range m.zones {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			zv := strings.SplitN(k, "|", 2)
			fmt.Fprintf(&b, "zone name %s vsan %s\n", zv[0], zv[1])
			for _, l := range m.zones[k] {
				b.WriteString("    " + l + "\n")
			}
			b.WriteString("\n")
		}
		for k := range m.zonesets {
			zv := strings.SplitN(k, "|", 2)
			fmt.Fprintf(&b, "zoneset activate name %s vsan %s\n", zv[0], zv[1])
		}
		for _, n := range m.order {
			b.WriteString(m.portText(n))
		}
		return b.String(), ""
	}
	if s := labZoneStatus.FindStringSubmatch(c); s != nil {
		enh, ok := m.enhanced[s[1]]
		if !ok {
			return "", "% VSAN " + s[1] + " is not configured"
		}
		mode, sess := "basic", "none"
		if enh {
			mode = "enhanced"
		}
		if m.session[s[1]] {
			sess = "cli [gamelab]"
		}
		return fmt.Sprintf("VSAN: %s default-zone: deny distribute: full Interop: default\n    mode: %s merge-control: allow\n    session: %s\n    hard-zoning: enabled broadcast: unsupported\n", s[1], mode, sess), ""
	}
	return "", "% Invalid command"
}

func (m *LabMDS) portText(n string) string {
	p := m.ports[n]
	s := "\ninterface " + n + "\n"
	if p.speed != "" {
		s += "  switchport speed " + p.speed + "\n"
	}
	if p.shut {
		s += "  shutdown\n"
	} else {
		s += "  no shutdown\n"
	}
	return s
}

func (m *LabMDS) conf(c string, iface, zone *string) string {
	switch {
	case strings.HasPrefix(c, "interface "):
		n := strings.TrimPrefix(c, "interface ")
		if m.ports[n] == nil {
			return "% Invalid interface format"
		}
		*iface, *zone = n, ""
		return ""
	case c == "exit":
		*iface, *zone = "", ""
		return ""
	}
	if z := labZoneCmd.FindStringSubmatch(c); z != nil {
		if _, ok := m.enhanced[z[2]]; !ok {
			return "% VSAN " + z[2] + " is not configured"
		}
		*iface, *zone = "", z[1]+"|"+z[2]
		if m.enhanced[z[2]] {
			m.session[z[2]] = true
		}
		return ""
	}
	if a := labActivate.FindStringSubmatch(c); a != nil {
		k := a[1] + "|" + a[2]
		if _, ok := m.zonesets[k]; !ok {
			return "% Zoneset not present"
		}
		m.active[k]++
		return ""
	}
	if cm := labCommit.FindStringSubmatch(c); cm != nil {
		if !m.session[cm[1]] {
			return "% No pending changes / no session"
		}
		m.session[cm[1]] = false
		return ""
	}
	if *iface != "" {
		p := m.ports[*iface]
		switch {
		case c == "shutdown":
			p.shut = true
		case c == "no shutdown":
			p.shut = false
		case c == "no switchport speed":
			p.speed = ""
		case labSpeed.MatchString(c):
			p.speed = strings.TrimPrefix(c, "switchport speed ")
			if p.speed == "auto" {
				p.speed = "" // the default prints no line
			}
		default:
			return "% Invalid command"
		}
		return ""
	}
	if *zone != "" {
		line := strings.Join(strings.Fields(strings.TrimPrefix(c, "no ")), " ")
		if !strings.HasPrefix(line, "member ") {
			return "% Invalid command"
		}
		ms := m.zones[*zone]
		i := -1
		for j, l := range ms {
			if l == line {
				i = j
			}
		}
		if strings.HasPrefix(c, "no ") {
			if i < 0 {
				return "% Member not present"
			}
			m.zones[*zone] = append(ms[:i:i], ms[i+1:]...)
		} else if i < 0 {
			m.zones[*zone] = append(ms, line)
		}
		return ""
	}
	return "% Invalid command"
}

// ---------------------------------------------------------------- vCenter

// LabVCenter is a govmomi simulator vCenter (one datacenter, one cluster of
// two hosts, four VMs) whose hosts each see LabNAA and accept
// HostStorageSystem.SetMultipathLunPolicy (the simulator lacks it).
type LabVCenter struct {
	Model  *simulator.Model
	Server *simulator.Server
}

// URL is https://host:port (without /sdk).
func (v *LabVCenter) URL() string { return v.Server.URL.Scheme + "://" + v.Server.URL.Host }

// Close stops the simulator.
func (v *LabVCenter) Close() {
	v.Server.Close()
	v.Model.Remove()
}

// StartLabVCenter starts the lab vCenter on addr ("127.0.0.1:0" for any port).
func StartLabVCenter(addr string) (*LabVCenter, error) {
	m := simulator.VPX()
	m.Datacenter, m.Cluster, m.ClusterHost, m.Host, m.Machine = 1, 1, 2, 0, 2
	if err := m.Create(); err != nil {
		return nil, err
	}
	reg := m.Map()
	for _, e := range reg.All("HostSystem") {
		h, ok := e.(*simulator.HostSystem)
		if !ok || h.ConfigManager.StorageSystem == nil || h.Config == nil || h.Config.StorageDevice == nil {
			continue
		}
		ss, ok := reg.Get(*h.ConfigManager.StorageSystem).(*simulator.HostStorageSystem)
		if !ok {
			continue
		}
		dev := h.Config.StorageDevice // a copy per host (the simulator deep-copies host config)
		key := "key-vim.host.ScsiDisk-" + LabNAA
		dev.ScsiLun = append(dev.ScsiLun, &types.HostScsiDisk{ScsiLun: types.ScsiLun{
			HostDevice: types.HostDevice{DeviceName: "/vmfs/devices/disks/" + LabNAA, DeviceType: "disk"},
			Key:        key, Uuid: strings.TrimPrefix(LabNAA, "naa."), CanonicalName: LabNAA, LunType: "disk",
			Vendor: "NETAPP", Model: "LUN C-Mode"}})
		if dev.MultipathInfo == nil {
			dev.MultipathInfo = &types.HostMultipathInfo{}
		}
		dev.MultipathInfo.Lun = append(dev.MultipathInfo.Lun, types.HostMultipathInfoLogicalUnit{
			Key: "key-vim.host.MultipathInfo.LogicalUnit-" + LabNAA, Id: "lab-" + LabNAA, Lun: key,
			Policy: &types.HostMultipathInfoLogicalUnitPolicy{Policy: "VMW_PSP_RR"}})
		ss.StorageDeviceInfo = dev
		reg.Put(&labStorageSystem{HostStorageSystem: ss})
	}
	// Disks are labeled as vCenter labels them ("Hard disk 1"), not with the simulator's device names.
	for _, e := range reg.All("VirtualMachine") {
		vm, ok := e.(*simulator.VirtualMachine)
		if !ok || vm.Config == nil {
			continue
		}
		n := 0
		for _, d := range vm.Config.Hardware.Device {
			if vd, ok := d.(*types.VirtualDisk); ok && vd.DeviceInfo != nil {
				n++
				vd.DeviceInfo.GetDescription().Label = fmt.Sprintf("Hard disk %d", n)
			}
		}
	}
	m.Service.Listen = &url.URL{Host: addr, User: url.UserPassword(LabUser, LabPassword)}
	m.Service.TLS = new(tls.Config) // https, as a real vCenter (game_lab urls must be https)
	srv := m.Service.NewServer()
	return &LabVCenter{Model: m, Server: srv}, nil
}

// labStorageSystem adds SetMultipathLunPolicy to the simulator's storage system.
type labStorageSystem struct {
	*simulator.HostStorageSystem
}

func (s *labStorageSystem) SetMultipathLunPolicy(ctx *simulator.Context, req *types.SetMultipathLunPolicy) soap.HasFault {
	body := &methods.SetMultipathLunPolicyBody{}
	if req.Policy == nil || req.Policy.GetHostMultipathInfoLogicalUnitPolicy().Policy == "" {
		body.Fault_ = simulator.Fault("", &types.InvalidArgument{InvalidProperty: "policy"})
		return body
	}
	pol := req.Policy.GetHostMultipathInfoLogicalUnitPolicy().Policy
	found := false
	ctx.WithLock(s.Host, func() {
		dev := s.Host.Config.StorageDevice
		if dev == nil || dev.MultipathInfo == nil {
			return
		}
		for i := range dev.MultipathInfo.Lun {
			if dev.MultipathInfo.Lun[i].Id == req.LunId {
				dev.MultipathInfo.Lun[i].Policy = &types.HostMultipathInfoLogicalUnitPolicy{Policy: pol}
				found = true
			}
		}
	})
	if !found {
		body.Fault_ = simulator.Fault("", &types.NotFound{})
		return body
	}
	body.Res = &types.SetMultipathLunPolicyResponse{}
	return body
}

// ---------------------------------------------------------------- the gear

// LabGear is the lab gear sansim -lab serves.
type LabGear struct {
	ONTAP    *LabONTAP
	MDS      *LabMDS
	VC       *LabVCenter
	ONTAPURL string
	MDSURL   string
	servers  []*httptest.Server
}

// Close stops every lab server.
func (g *LabGear) Close() {
	for _, s := range g.servers {
		s.Close()
	}
	if g.VC != nil {
		g.VC.Close()
	}
}

func labTLS(h http.Handler, addr string) (*httptest.Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := httptest.NewUnstartedServer(h)
	s.Listener.Close()
	s.Listener = ln
	s.StartTLS()
	return s, nil
}

// StartLabGear serves the lab ONTAP, MDS and vCenter on host:port, port+1,
// port+2 (port 0: any free ports) and writes dir/gamelab.yaml (dir "": none).
func StartLabGear(dir, host string, port int) (*LabGear, error) {
	addr := func(i int) string {
		if port == 0 {
			return net.JoinHostPort(host, "0")
		}
		return net.JoinHostPort(host, fmt.Sprint(port+i))
	}
	g := &LabGear{ONTAP: NewLabONTAP(), MDS: NewLabMDS()}
	so, err := labTLS(g.ONTAP, addr(0))
	if err != nil {
		return nil, err
	}
	g.servers = append(g.servers, so)
	sm, err := labTLS(g.MDS, addr(1))
	if err != nil {
		g.Close()
		return nil, err
	}
	g.servers = append(g.servers, sm)
	if g.VC, err = StartLabVCenter(addr(2)); err != nil {
		g.Close()
		return nil, err
	}
	g.ONTAPURL, g.MDSURL = so.URL, sm.URL
	if dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "gamelab.yaml"), []byte(g.Settings()), 0o644); err != nil {
			g.Close()
			return nil, err
		}
	}
	return g, nil
}

// Settings is the settings snippet naming the three lab systems.
func (g *LabGear) Settings() string {
	sys := func(name, typ, u string) string {
		return fmt.Sprintf("    - name: %s\n      type: %s\n      url: %s\n      username: %s\n      password_env: SANSET_LAB_PW\n      insecure_skip_verify: true\n", name, typ, u, LabUser)
	}
	return "# Game days lab mode: the sansim lab gear (export SANSET_LAB_PW=" + LabPassword + ").\n" +
		"game_lab:\n  enabled: true\n  systems:\n" +
		sys("lab-ntap-01", "ontap", g.ONTAPURL) + sys("lab-mds-01", "mds", g.MDSURL) + sys("lab-vc-01", "vcenter", g.VC.URL())
}
