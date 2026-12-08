// Package ucs reads the vHBAs of Cisco UCS domains (one fabric interconnect
// pair each) through the UCS XML API: which FI (A or B) carries each server
// vHBA WWPN, its service profile and blade. It reads either UCS Central, which
// reports every registered domain in one pull (the default), or one UCS
// Manager domain. That fills the "fabric interconnect"
// hop of the SAN path per HBA, and lets maintenance impact answer "what breaks
// if FI-A reboots".
//
// The XML API accepts writes on the same endpoint, so this client only ever
// builds aaaLogin, aaaLogout and configResolveClass requests.
package ucs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Client talks to one UCS domain.
type Client struct {
	src  config.Source
	http *httpx.Client
	path string
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src, path: src.UCS.Endpoint}
	var err error
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: []string{src.UCS.Endpoint}, // only read methods are built, see call
		Transport:     transport,
	})
	return c, err
}

// The only methods this package sends.
var readMethods = map[string]bool{"aaaLogin": true, "aaaLogout": true, "configResolveClass": true}

type answer struct {
	XMLName    xml.Name
	ErrorCode  string `xml:"errorCode,attr"`
	ErrorDescr string `xml:"errorDescr,attr"`
	OutCookie  string `xml:"outCookie,attr"`
	OutVersion string `xml:"outVersion,attr"`
	OutConfigs struct {
		Items []mo `xml:",any"`
	} `xml:"outConfigs"`
}

// mo is one managed object: its class and attributes.
type mo struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
}

func (m mo) get(name string) string {
	for _, a := range m.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (c *Client) call(ctx context.Context, method string, attrs [][2]string) (*answer, error) {
	return c.callFilter(ctx, method, attrs, nil)
}

// filter is one inFilter condition of configResolveClass: op is "eq"
// (exact) or "wcard" (regular expression), on one property of class.
type filter struct{ op, class, prop, value string }

func (c *Client) callFilter(ctx context.Context, method string, attrs [][2]string, f *filter) (*answer, error) {
	if !readMethods[method] {
		return nil, fmt.Errorf("ucs %s: %w", method, httpx.ErrNotReadOnly)
	}
	var b bytes.Buffer
	b.WriteString("<" + method)
	for _, a := range attrs {
		b.WriteString(" " + a[0] + `="`)
		xml.EscapeText(&b, []byte(a[1]))
		b.WriteString(`"`)
	}
	if f == nil {
		b.WriteString("/>")
	} else {
		if f.op != "eq" && f.op != "wcard" {
			return nil, fmt.Errorf("ucs filter %s: %w", f.op, httpx.ErrNotReadOnly)
		}
		b.WriteString("><inFilter><" + f.op)
		for _, a := range [][2]string{{"class", f.class}, {"property", f.prop}, {"value", f.value}} {
			b.WriteString(" " + a[0] + `="`)
			xml.EscapeText(&b, []byte(a[1]))
			b.WriteString(`"`)
		}
		b.WriteString("/></inFilter></" + method + ">")
	}
	var out answer
	if err := c.http.PostXML(ctx, c.path, b.Bytes(), &out); err != nil {
		return nil, err
	}
	if out.ErrorCode != "" {
		return nil, fmt.Errorf("ucs %s: error %s: %s", method, out.ErrorCode, out.ErrorDescr)
	}
	return &out, nil
}

// Session is one logged-in cookie; always Close it (UCS caps sessions).
type Session struct {
	c       *Client
	cookie  string
	Version string
}

// Login opens a session.
func (c *Client) Login(ctx context.Context) (*Session, error) {
	pw, err := c.src.Password()
	if err != nil {
		return nil, err
	}
	a, err := c.call(ctx, "aaaLogin", [][2]string{{"inName", c.src.Username}, {"inPassword", pw}})
	if err != nil {
		return nil, err
	}
	if a.OutCookie == "" {
		return nil, errors.New("ucs login: no cookie")
	}
	return &Session{c: c, cookie: a.OutCookie, Version: a.OutVersion}, nil
}

// Close logs out.
// It runs even if ctx is cancelled, for at most httpx.CleanupTimeout.
func (s *Session) Close(ctx context.Context) {
	ctx, cancel := httpx.CleanupContext(ctx)
	defer cancel()
	_, _ = s.c.call(ctx, "aaaLogout", [][2]string{{"inCookie", s.cookie}})
}

// Resolve reads every object of a class (not hierarchical).
func (s *Session) Resolve(ctx context.Context, class string) ([]mo, error) {
	return s.ResolveFilter(ctx, class, nil)
}

// ResolveFilter reads the objects of a class that match f (nil: all).
func (s *Session) ResolveFilter(ctx context.Context, class string, f *filter) ([]mo, error) {
	a, err := s.c.callFilter(ctx, "configResolveClass", [][2]string{{"cookie", s.cookie}, {"classId", class}, {"inHierarchical", "false"}}, f)
	if err != nil {
		return nil, err
	}
	return a.OutConfigs.Items, nil
}

// VHBA is one server vHBA.
type VHBA struct {
	WWPN    string `json:"wwpn"`
	FI      string `json:"fi"` // A or B
	Name    string `json:"name"`
	Profile string `json:"profile"` // service profile name
	Server  string `json:"server"`  // physical server dn, e.g. sys/chassis-1/blade-3
	// Pinned: the FC uplink ("1/25") or SAN port-channel ("pc-10") the FI
	// pinned this vHBA to, from its virtual circuit (dcxVc). "" when the
	// source does not report circuits (Central often does not).
	Pinned string `json:"pinned,omitempty"`
}

// Uplink is one FC uplink port of an FI.
type Uplink struct {
	FI    string `json:"fi"`
	Port  string `json:"port"` // slot/port
	State string `json:"state"`
	WWPN  string `json:"wwpn,omitempty"`
	// PortChannel: the FI's SAN port-channel id this uplink is a member of
	// ("10"), from fabricFcSanPcEp; "" when it is a single uplink or unread.
	PortChannel string `json:"port_channel,omitempty"`
	Speed       int    `json:"speed_gbps,omitempty"` // operating speed, Gbps (0: not reported)
	MaxSpeed    int    `json:"max_speed_gbps,omitempty"`
	Xcvr        string `json:"xcvr,omitempty"` // SFP type as UCS reports it
}

// PortChannel is one FC uplink (SAN) port-channel of an FI.
type PortChannel struct {
	FI    string `json:"fi"`
	ID    string `json:"id"` // "10"
	Name  string `json:"name,omitempty"`
	State string `json:"state"`
	Speed int    `json:"speed_gbps,omitempty"` // operating speed of the whole channel, Gbps
}

// Inventory is one UCS domain; saved hourly as JSON.
type Inventory struct {
	Domain    string    `json:"domain"`           // UCS Manager: source name; Central: the domain's name
	Source    string    `json:"source,omitempty"` // the SANset source it came from
	SysID     string    `json:"sys_id,omitempty"` // Central: the domain's compute/sys-<id>
	Version   string    `json:"version"`
	Collected time.Time `json:"collected"`
	VHBAs     []VHBA    `json:"vhbas"`
	Uplinks   []Uplink  `json:"uplinks"`
	// PortChannels: SAN port-channels (fabricFcSanPc), best effort.
	PortChannels []PortChannel `json:"port_channels,omitempty"`
	// Circuits: true when the source reported vHBA virtual circuits
	// (dcxVc), so Pinned is read, not missing.
	Circuits bool `json:"circuits,omitempty"`
}

// Hash is stable for the same content.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes dir/ucs-<domain>.json atomically.
func (inv *Inventory) Save(dir string) error {
	return sources.SaveJSON(dir, inv.File(), inv)
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// File is the inventory file name in the inventory dir.
func (inv *Inventory) File() string {
	if inv.Source == "" || inv.Source == inv.Domain {
		return "ucs-" + unsafeName.ReplaceAllString(inv.Domain, "_") + ".json"
	}
	return "ucs-" + unsafeName.ReplaceAllString(inv.Source, "_") + "--" + unsafeName.ReplaceAllString(inv.Domain, "_") + ".json"
}

// LoadDir reads every saved UCS inventory in dir.
func LoadDir(dir string) ([]*Inventory, error) {
	files, err := filepath.Glob(filepath.Join(dir, "ucs-*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Inventory
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var inv Inventory
		if err := json.Unmarshal(b, &inv); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, &inv)
	}
	return out, nil
}

var lsDn = regexp.MustCompile(`^(.*/ls-[^/]+)/`)

// fcPortDn: "switch-A/slot-1/switch-fc/port-3", or a breakout FC port
// ("switch-A/slot-1/switch-fc/aggr-port-33/port-1", 6536 FIs), stored as
// "1/33/1" as NX-OS and UCS Manager name it.
var fcPortDn = regexp.MustCompile(`switch-([AB])/slot-(\d+)/switch-fc/(?:aggr-port-(\d+)/)?port-(\d+)$`)

// uplink turns one fcPIo into an FC uplink, or false for a port that is no
// uplink: admin disabled, a storage port (FC direct attach) or a port with no
// SFP. A converted unified-port block often has FC ports nobody cabled; kept,
// every FI showed "uplinks 2 / 4 up" in amber on the fabric and impact pages.
func uplink(m mo) (Uplink, bool) {
	pm := fcPortDn.FindStringSubmatch(m.get("dn"))
	if pm == nil {
		return Uplink{}, false
	}
	if strings.EqualFold(m.get("adminState"), "disabled") {
		return Uplink{}, false
	}
	if r := strings.ToLower(m.get("ifRole")); r != "" && r != "network" {
		return Uplink{}, false
	}
	if strings.EqualFold(m.get("operState"), "sfp-not-present") {
		return Uplink{}, false
	}
	port := pm[2] + "/" + pm[4]
	if pm[3] != "" {
		port = pm[2] + "/" + pm[3] + "/" + pm[4]
	}
	return Uplink{FI: pm[1], Port: port, State: m.get("operState"), WWPN: kuparashit.NormWWPN(m.get("wwn")),
		Speed: gbps(m.get("operSpeed")), MaxSpeed: gbps(m.get("maxSpeed")), Xcvr: m.get("xcvrType")}, true
}

// gbps reads a UCS speed ("16gbps", "32gbps") or a bare number of Gbps;
// 0 for "auto", "indeterminate" or empty.
func gbps(v string) int {
	v = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), "gbps")
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 400 {
		return 0
	}
	return n
}

// ReadInventory logs in, reads the domains and logs out. UCS Manager gives
// one domain, UCS Central every registered domain, in the same few calls.
func (c *Client) ReadInventory(ctx context.Context, now time.Time) ([]*Inventory, error) {
	s, err := c.Login(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close(context.WithoutCancel(ctx))
	return c.readDomains(ctx, s, now)
}

// readDomains reads the inventory over an open session.
func (c *Client) readDomains(ctx context.Context, s *Session, now time.Time) ([]*Inventory, error) {
	var out []*Inventory
	var err error
	if c.src.UCS.Mode == config.UCSManager {
		inv, err := c.readManager(ctx, s, now)
		if err != nil {
			return nil, err
		}
		out = []*Inventory{inv}
	} else if out, err = c.readCentral(ctx, s, now); err != nil {
		return nil, err
	}
	for _, inv := range out {
		sortInventory(inv)
	}
	return out, nil
}

// domainOf gives the domain name of a dn: the only domain for UCS
// Manager, the compute/sys-<id> domain for Central.
func (c *Client) domainOf(invs []*Inventory) func(dn string) string {
	if c.src.UCS.Mode == config.UCSManager {
		return func(string) string { return c.src.Name }
	}
	bySys := map[string]string{}
	for _, inv := range invs {
		if inv.SysID != "" {
			bySys[inv.SysID] = inv.Domain
		}
	}
	return func(dn string) string {
		if mm := centralSys.FindStringSubmatch(dn); mm != nil {
			return bySys[mm[1]]
		}
		return ""
	}
}

func sortInventory(inv *Inventory) {
	sort.Slice(inv.VHBAs, func(i, j int) bool { return inv.VHBAs[i].WWPN < inv.VHBAs[j].WWPN })
	sort.Slice(inv.Uplinks, func(i, j int) bool {
		if inv.Uplinks[i].FI != inv.Uplinks[j].FI {
			return inv.Uplinks[i].FI < inv.Uplinks[j].FI
		}
		return inv.Uplinks[i].Port < inv.Uplinks[j].Port
	})
	sort.Slice(inv.PortChannels, func(i, j int) bool {
		if inv.PortChannels[i].FI != inv.PortChannels[j].FI {
			return inv.PortChannels[i].FI < inv.PortChannels[j].FI
		}
		return inv.PortChannels[i].ID < inv.PortChannels[j].ID
	})
}

// usableWWPN drops unassigned and pool-placeholder addresses.
func usableWWPN(raw string) string {
	w := kuparashit.NormWWPN(raw)
	if w == "" || w == "0" || w == "derived" || strings.HasPrefix(w, "00:00:00:00") {
		return ""
	}
	return w
}

// readManager reads lsServer, vnicFc and fcPIo of one UCS Manager domain.
func (c *Client) readManager(ctx context.Context, s *Session, now time.Time) (*Inventory, error) {
	inv := &Inventory{Domain: c.src.Name, Version: s.Version, Collected: now}
	servers, err := s.Resolve(ctx, "lsServer")
	if err != nil {
		return nil, err
	}
	type prof struct{ name, pn string }
	profiles := map[string]prof{}
	for _, m := range servers {
		profiles[m.get("dn")] = prof{m.get("name"), m.get("pnDn")}
	}
	vhbas, err := s.Resolve(ctx, "vnicFc")
	if err != nil {
		return nil, err
	}
	for _, m := range vhbas {
		mm := lsDn.FindStringSubmatch(m.get("dn"))
		if mm == nil {
			continue // templates and other non-profile vHBAs
		}
		w := usableWWPN(m.get("addr"))
		if w == "" {
			continue // not yet assigned from a pool
		}
		p := profiles[mm[1]]
		inv.VHBAs = append(inv.VHBAs, VHBA{WWPN: w, FI: strings.ToUpper(m.get("switchId")), Name: m.get("name"), Profile: p.name, Server: p.pn})
	}
	ports, err := s.Resolve(ctx, "fcPIo")
	if err != nil {
		return nil, err
	}
	for _, m := range ports {
		if u, ok := uplink(m); ok {
			inv.Uplinks = append(inv.Uplinks, u)
		}
	}
	doms := map[string]*Inventory{"": inv}
	none := func(string) string { return "" }
	setPortChannels(ctx, s, doms, none)
	readSanPCs(ctx, s, doms, none)
	readCircuits(ctx, s, doms, none)
	return inv, nil
}

// pcMemberDn: a SAN port-channel member, "fabric/san/A/pc-10/ep-slot-1-port-3"
// (UCS Manager) or the same under "compute/sys-<id>/" (Central); breakout
// ports add "-aggr-port-<n>". Field names to confirm on site (probe).
var pcMemberDn = regexp.MustCompile(`san/([AB])/pc-(\d+)/ep-slot-(\d+)(?:-aggr-port-(\d+))?-port-(\d+)$`)

// setPortChannels reads the FC uplink port-channel members (fabricFcSanPcEp,
// one call) and marks each uplink with its port-channel. Best effort: an FI
// without SAN port-channels, or a server that refuses the class, leaves them "".
// key gives the domain key of a member's dn (Central: its sys id).
func setPortChannels(ctx context.Context, s *Session, doms map[string]*Inventory, key func(dn string) string) {
	eps, err := s.Resolve(ctx, "fabricFcSanPcEp")
	if err != nil {
		return
	}
	for _, m := range eps {
		pm := pcMemberDn.FindStringSubmatch(m.get("dn"))
		if pm == nil {
			continue
		}
		inv := doms[key(m.get("dn"))]
		if inv == nil {
			continue
		}
		port := pm[3] + "/" + pm[5]
		if pm[4] != "" {
			port = pm[3] + "/" + pm[4] + "/" + pm[5]
		}
		for i := range inv.Uplinks {
			if u := &inv.Uplinks[i]; u.FI == pm[1] && u.Port == port {
				u.PortChannel = pm[2]
			}
		}
	}
}

var (
	centralSys     = regexp.MustCompile(`^compute/sys-(\d+)(/|$)`)
	centralServer  = regexp.MustCompile(`^compute/sys-\d+/(.+?)/adaptor-`)
	centralProfile = regexp.MustCompile(`/ls-([^/]+)/`)
)

// readCentral reads computeSystem (the registered domains), adaptorHostFcIf
// (every server vHBA as the blade adaptor sees it) and fcPIo, and splits them
// per domain by the compute/sys-<id> prefix of each dn.
func (c *Client) readCentral(ctx context.Context, s *Session, now time.Time) ([]*Inventory, error) {
	systems, err := s.Resolve(ctx, "computeSystem")
	if err != nil {
		return nil, err
	}
	doms := map[string]*Inventory{}
	used := map[string]bool{}
	sort.Slice(systems, func(i, j int) bool { return systems[i].get("id") < systems[j].get("id") })
	for _, m := range systems {
		id := m.get("id")
		if id == "" {
			if mm := centralSys.FindStringSubmatch(m.get("dn")); mm != nil {
				id = mm[1]
			}
		}
		if id == "" {
			continue
		}
		name := m.get("name")
		if name == "" || used[name] {
			name = strings.TrimSpace(name + " sys-" + id)
		}
		used[name] = true
		doms[id] = &Inventory{Domain: name, Source: c.src.Name, SysID: id, Version: s.Version, Collected: now}
	}
	domain := func(dn string) *Inventory {
		mm := centralSys.FindStringSubmatch(dn)
		if mm == nil {
			return nil
		}
		return doms[mm[1]]
	}
	ifs, err := s.Resolve(ctx, "adaptorHostFcIf")
	if err != nil {
		return nil, err
	}
	for _, m := range ifs {
		inv := domain(m.get("dn"))
		fi := strings.ToUpper(m.get("switchId"))
		w := usableWWPN(m.get("wwn"))
		if inv == nil || w == "" || (fi != "A" && fi != "B") {
			continue // unknown domain, no vHBA assigned, or not an FC lane
		}
		v := VHBA{WWPN: w, FI: fi, Name: m.get("name")}
		vnic := m.get("vnicDn")
		if pm := centralProfile.FindStringSubmatch(vnic + "/"); pm != nil {
			v.Profile = pm[1]
		}
		if i := strings.LastIndex(vnic, "/fc-"); i >= 0 {
			v.Name = vnic[i+4:] // the vHBA name from the profile (fc0), not the adaptor port
		}
		if sm := centralServer.FindStringSubmatch(m.get("dn")); sm != nil {
			v.Server = sm[1]
		}
		inv.VHBAs = append(inv.VHBAs, v)
	}
	ports, err := s.Resolve(ctx, "fcPIo")
	if err != nil {
		return nil, err
	}
	for _, m := range ports {
		inv := domain(m.get("dn"))
		if u, ok := uplink(m); ok && inv != nil {
			inv.Uplinks = append(inv.Uplinks, u)
		}
	}
	sysKey := func(dn string) string {
		if mm := centralSys.FindStringSubmatch(dn); mm != nil {
			return mm[1]
		}
		return ""
	}
	setPortChannels(ctx, s, doms, sysKey)
	readSanPCs(ctx, s, doms, sysKey)
	readCircuits(ctx, s, doms, sysKey)
	out := make([]*Inventory, 0, len(doms))
	for _, inv := range doms {
		out = append(out, inv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

// Collector reads the inventory hourly and re-emits counts every cycle.
type Collector struct {
	c      *Client
	Dir    string
	invs   []*Inventory
	invAt  time.Time
	hashes map[string]string // file -> hash of what was saved
	// last good inventory per file, and how many reads in a row a domain
	// was missing from Central's answer.
	good    map[string]*Inventory
	missing map[string]int
	guard   sources.Guard
	// live: the last 5-minute read (counters, faults), re-emitted when a
	// read fails. statsOK: the source answered fcStats; asked again hourly
	// when it did not.
	live    Live
	statsOK bool
}

// guardRead keeps the last good inventory of a domain that came back with
// no vHBAs or less than half of them, and of a domain missing from this
// read, until that repeats sources.ConfirmReads reads in a row. Only then is
// the domain's file replaced or removed.
func (col *Collector) guardRead(invs []*Inventory) []*Inventory {
	src := col.c.src.Name
	if col.good == nil {
		col.good, col.missing = map[string]*Inventory{}, map[string]int{}
		if col.Dir != "" { // after a restart, what an earlier run saved
			saved, _ := LoadDir(col.Dir)
			for _, inv := range saved {
				if inv.Source == src || (inv.Source == "" && inv.Domain == src) {
					col.good[inv.File()] = inv
				}
			}
		}
	}
	seen := map[string]bool{}
	out := make([]*Inventory, 0, len(invs))
	for _, inv := range invs {
		f := inv.File()
		seen[f] = true
		delete(col.missing, f)
		if p := col.good[f]; p != nil && !col.guard.Allow(config.TypeUCS, inv.Domain, "vhbas", len(p.VHBAs), len(inv.VHBAs)) {
			inv = p
		}
		col.good[f] = inv
		out = append(out, inv)
	}
	if col.c.src.UCS.Mode != config.UCSManager {
		for f, p := range col.good {
			if seen[f] {
				continue
			}
			col.missing[f]++
			if n := col.missing[f]; n < sources.ConfirmReads {
				sources.Problem(config.TypeUCS, p.Domain, "domain_missing_kept", fmt.Sprintf("domain %s missing from computeSystem (read %d of %d); last good kept", p.Domain, n, sources.ConfirmReads))
				out = append(out, p)
				continue
			}
			sources.Problem(config.TypeUCS, p.Domain, "domain_removed", fmt.Sprintf("domain %s missing %d reads in a row; removed", p.Domain, col.missing[f]))
			delete(col.good, f)
			delete(col.missing, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out
}

// NewCollector wraps a client.
func NewCollector(c *Client, dir string) *Collector {
	return &Collector{c: c, Dir: dir, hashes: map[string]string{}}
}

// Result of one cycle.
type Result struct {
	State []metrics.Sample
	Pull  metrics.PullResult
	// Changed holds the domains whose inventory changed this cycle.
	Changed []*Inventory
}

// Cycle refreshes the inventory when it is an hour old.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	c0, t0 := col.c.http.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeUCS, Instance: col.c.src.Name, Progress: 1}}
	needInv := col.invs == nil || now.Sub(col.invAt) >= time.Hour
	// One session per cycle, always logged out (UCS caps sessions per user).
	s, err := col.c.Login(ctx)
	if err == nil {
		if needInv {
			var invs []*Inventory
			if invs, err = col.c.readDomains(ctx, s, now); err == nil {
				invs = col.guardRead(invs)
				col.invs, col.invAt = invs, now
				if len(invs) > 0 {
					metrics.SourceInfo(config.TypeUCS, col.c.src.Name, invs[0].Version)
				}
				err = col.save(invs, &r)
			}
		}
		if col.invs != nil && ctx.Err() == nil {
			lv := readLive(ctx, s, col.c.domainOf(col.invs), col.statsOK || needInv, now)
			if needInv {
				col.statsOK = lv.StatsAvailable
			}
			if !lv.FaultsRead { // keep the last faults rather than show none
				lv.Faults, lv.FaultsRead = col.live.Faults, col.live.FaultsRead
			}
			if len(lv.Stats) == 0 && col.statsOK {
				lv.Stats = col.live.Stats
			}
			col.live = lv
		}
		s.Close(context.WithoutCancel(ctx))
	}
	if col.invs != nil {
		r.State = append(r.State, liveSamples(col.c.src.Name, col.live, now)...)
		r.State = append(r.State, inventorySamples(col.invs, now)...)
	}
	for _, inv := range col.invs {
		for _, fi := range []string{"A", "B"} {
			n, up := 0, 0
			for _, v := range inv.VHBAs {
				if v.FI == fi {
					n++
				}
			}
			for _, u := range inv.Uplinks {
				if u.FI == fi && strings.EqualFold(u.State, "up") {
					up++
				}
			}
			l := []metrics.Label{metrics.L("instance", inv.Domain), metrics.L("fi", fi)}
			r.State = append(r.State,
				metrics.NewSample("sanset_ucs_vhbas", float64(n), now, l...),
				metrics.NewSample("sanset_ucs_fc_uplinks_up", float64(up), now, l...))
		}
		r.Pull.Objects += len(inv.VHBAs)
	}
	c1 := col.c.http.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

// save writes changed domains and removes files of domains that left Central.
func (col *Collector) save(invs []*Inventory, r *Result) error {
	seen := map[string]bool{}
	var errs []error
	for _, inv := range invs {
		f := inv.File()
		seen[f] = true
		h := inv.Hash()
		// Saved on every (hourly) read, not only on change: a lost or
		// broken file comes back within the hour. The build key ignores
		// collected, so an unchanged domain costs no rebuild.
		if col.Dir != "" {
			if err := inv.Save(col.Dir); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if col.hashes[f] == h {
			continue
		}
		col.hashes[f] = h
		r.Changed = append(r.Changed, inv)
	}
	if col.c.src.UCS.Mode != config.UCSManager && col.Dir != "" {
		// Files this source wrote earlier for a domain no longer registered.
		old, _ := filepath.Glob(filepath.Join(col.Dir, "ucs-"+unsafeName.ReplaceAllString(col.c.src.Name, "_")+"--*.json"))
		for _, p := range old {
			if !seen[filepath.Base(p)] {
				if err := os.Remove(p); err == nil {
					delete(col.hashes, filepath.Base(p))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// Probe reads the inventory once.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeUCS, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	steps := "login, computeSystem, adaptorHostFcIf, fcPIo, fabricFcSanPcEp, fabricFcSanPc, dcxVc, fcStats, fcErrStats, faultInst, logout"
	if c.src.UCS.Mode == config.UCSManager {
		steps = "login, lsServer, vnicFc, fcPIo, fabricFcSanPcEp, fabricFcSanPc, dcxVc, fcStats, fcErrStats, faultInst, logout"
	}
	var invs []*Inventory
	var lv Live
	err := rec.Step(steps, func() (n int, err error) {
		s, err := c.Login(ctx)
		if err != nil {
			return 0, err
		}
		defer s.Close(context.WithoutCancel(ctx))
		if invs, err = c.readDomains(ctx, s, now); err != nil {
			return 0, err
		}
		lv = readLive(ctx, s, c.domainOf(invs), true, now)
		for _, inv := range invs {
			n += len(inv.VHBAs)
		}
		return n, nil
	})
	if len(invs) > 0 {
		rec.R.Version = invs[0].Version
		perFI, uplinks, breakout := map[string]int{}, 0, 0
		for _, inv := range invs {
			rec.R.Objects += len(inv.VHBAs)
			uplinks += len(inv.Uplinks)
			for _, u := range inv.Uplinks {
				if strings.Count(u.Port, "/") == 2 {
					breakout++
				}
			}
			for _, v := range inv.VHBAs {
				perFI[v.FI]++
			}
			if c.src.UCS.Mode != config.UCSManager {
				rec.R.Note("domain "+inv.Domain, fmt.Sprintf("%d vHBAs, %d FC uplinks", len(inv.VHBAs), len(inv.Uplinks)))
			}
		}
		rec.R.Note("domains", strconv.Itoa(len(invs)))
		rec.R.Note("vhbas", fmt.Sprintf("FI-A %d, FI-B %d", perFI["A"], perFI["B"]))
		rec.R.Note("fc uplinks", fmt.Sprintf("%d, %d on breakout ports (6536 FI)", uplinks, breakout))
		pcs, circuits, pinned, speed := 0, 0, 0, 0
		for _, inv := range invs {
			pcs += len(inv.PortChannels)
			if inv.Circuits {
				circuits++
			}
			for _, v := range inv.VHBAs {
				if v.Pinned != "" {
					pinned++
				}
			}
			for _, u := range inv.Uplinks {
				if u.Speed > 0 {
					speed++
				}
			}
		}
		rec.R.Note("san port-channels (fabricFcSanPc)", strconv.Itoa(pcs))
		rec.R.Note("uplinks with a speed (fcPIo operSpeed)", fmt.Sprintf("%d of %d", speed, uplinks))
		rec.R.Note("vhba pinning (dcxVc)", fmt.Sprintf("%d of %d domains report circuits, %d vHBAs pinned", circuits, len(invs), pinned))
		if lv.StatsAvailable {
			rec.R.Note("port counters (fcStats, fcErrStats)", fmt.Sprintf("available: %d FI ports", len(lv.Stats)))
		} else {
			rec.R.Note("port counters (fcStats, fcErrStats)", "NOT available from this source (UCS Central 2.0+ keeps no statistics); FI uplink load and errors come from the MDS port at the other end")
		}
		if lv.FaultsRead {
			rec.R.Note("open faults on FI FC ports (faultInst)", strconv.Itoa(len(lv.Faults)))
		} else {
			rec.R.Note("open faults on FI FC ports (faultInst)", "class refused or filter not supported")
		}
	}
	return rec.Finish(err)
}
