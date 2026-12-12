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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	// issues: plain lines about data left out or kept in the last read
	// (probe prints them, the collector reports them as problems).
	issues []string
	// known: the domain name this source gave each Central sys id before
	// (the collector fills it), so names stay put (centralDomains).
	known map[string]string
	// inventory: an inventory read is running (absent classes are named in its issues).
	inventory bool
	mem       classMem // per server: where each class answers, or that it is absent
}

// issue records one problem of the current read.
func (c *Client) issue(kind, instance, line string) {
	c.issues = append(c.issues, line)
	sources.Problem(config.TypeUCS, instance, kind, line)
}

// Issues returns the problem lines of the last inventory read.
func (c *Client) Issues() []string { return c.issues }

// APIError is an error answer of the XML API: errorCode and errorDescr
// in a 200 response.
type APIError struct{ Method, Code, Descr string }

func (e *APIError) Error() string {
	msg := fmt.Sprintf("ucs %s: error %s: %s", e.Method, e.Code, e.Descr)
	if h := e.hint(); h != "" {
		msg += " (" + h + ")"
	}
	return msg
}

// hint says in plain words what an error answer means for the operator
// (Settings > Sources, sanset probe, logs). Codes: 551 "Authentication
// failed" is in Cisco's XML API guides (e.g.
// https://www.cisco.com/en/US/docs/unified_computing/vnmc/sw/1.0.1/VNMC_API_Reference_Guide/VNMC_XML_API_2chap2.html);
// 552 "Authorization required" and 572 for the session cap are what UCS
// Manager and Central answer on site (572: from the site brief, not found in
// a Cisco document; the text "User reached maximum session limit" is,
// https://community.cisco.com/t5/unified-computing-system/failed-login-info-user-reached-maximum-session-limit-ucsm-2-0-2q/td-p/1928900).
func (e *APIError) hint() string {
	d := strings.ToLower(e.Descr)
	switch {
	case sessionLimit(e):
		return "the UCS user has all its sessions open (32 per user by default); sessions another tool or a killed " +
			"process left open end after the session timeout (2 hours by default); SANset logs out after every cycle " +
			"and tries again next cycle; give SANset its own read-only user"
	case e.Method == "aaaLogin" && (e.Code == "551" || strings.Contains(d, "authentication")):
		return "wrong user name or password, an expired or locked account, or a user UCS does not accept for the XML API; check the source's Secret"
	case e.Method == "aaaRefresh":
		return "the session could not be refreshed; SANset logs in again if the next call is refused"
	case e.Code == "552" || strings.Contains(d, "authorization required"):
		return "the session cookie is no longer valid: timed out, refresh period passed or UCS failed over"
	}
	return ""
}

// sessionLimit: UCS refused a login because the user has every session open.
func sessionLimit(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	d := strings.ToLower(ae.Descr)
	return ae.Code == "572" || strings.Contains(d, "maximum session") || strings.Contains(d, "session limit") ||
		strings.Contains(d, "max-userid-sessions") || strings.Contains(d, "session-cache-full")
}

// sessionExpired: the cookie is no longer valid (timed out, refresh period
// passed, Central failed over). UCS answers 552 "Authorization required".
// Never true for "maximum sessions reached": a new login would not help.
func sessionExpired(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) || ae.Method == "aaaLogin" {
		return false
	}
	// Descriptions come as words ("Authorization required") or as the
	// ERR-session-not-found form of the fsm error codes; read both.
	d := strings.ReplaceAll(strings.ToLower(ae.Descr), "-", " ")
	if strings.Contains(d, "maximum") || strings.Contains(d, "limit") || strings.Contains(d, "max userid") || strings.Contains(d, "cache full") {
		return false
	}
	// 555: the session is not known (ucsmsdk and ucscsdk treat 555 on
	// aaaLogout as "already gone", ucssession.py / ucscsession.py).
	return ae.Code == "552" || ae.Code == "555" || strings.Contains(d, "authorization required") || strings.Contains(d, "cookie") ||
		strings.Contains(d, "session expired") || strings.Contains(d, "invalid session") || strings.Contains(d, "session not found")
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
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: append([]string{src.UCS.Endpoint, "/nuova", "/xmlIM/central-mgr"}, centralDMEs...), // only read methods are built, see call; the others are asked only for a class the first does not have (classes.go)
		Transport:     transport,
		// UCS builds a whole class answer before it sends a byte: on a
		// busy Central adaptorHostFcIf for every domain takes well over
		// the default 30 s. A call that timed out is not sent again: the
		// same heavy query would time out again, and a repeated aaaLogin
		// whose first try did reach Central leaves a session open that
		// SANset never got a cookie for (32 sessions per user).
		ResponseHeaderTimeout: AnswerWait,
		NoTimeoutRetry:        true,
		BodyIdleTimeout:       time.Minute,
	})
	return c, err
}

// The only methods this package sends.
var readMethods = map[string]bool{"aaaLogin": true, "aaaRefresh": true, "aaaLogout": true, "configResolveClass": true}

// AnswerWait is how long a UCS call may take to start answering.
var AnswerWait = 2 * time.Minute

type answer struct {
	XMLName    xml.Name
	ErrorCode  string `xml:"errorCode,attr"`
	ErrorDescr string `xml:"errorDescr,attr"`
	OutCookie  string `xml:"outCookie,attr"`
	OutVersion string `xml:"outVersion,attr"`
	// OutRefreshPeriod: seconds the cookie stays valid without aaaRefresh
	// (600 in Cisco's examples).
	OutRefreshPeriod string `xml:"outRefreshPeriod,attr"`
	OutConfigs       struct {
		Items []mo `xml:",any"`
	} `xml:"outConfigs"`
	// cleaned: characters DecodeStream had to change to read the answer.
	cleaned int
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
	// Another Central version writes the attribute in another case
	// (operstate, OperState, switch_id): compared squashed.
	sq := squashAttr(name)
	for _, a := range m.Attrs {
		if squashAttr(a.Name.Local) == sq {
			return a.Value
		}
	}
	return ""
}

// getAny is the first of names the object carries with a value
// (a vHBA's address is "addr" in a vnicFc, "wwn" or "pwwn" in other classes).
func (m mo) getAny(names ...string) string {
	for _, n := range names {
		if v := m.get(n); strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func squashAttr(k string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 32
		}
		return -1
	}, k)
}

// fiSide reads which fabric interconnect a switchId names: "A", "b",
// "fabric-A", "FI-B", "Fabric A", "fabricB" -> "A"/"B"; "" for anything else.
func fiSide(s string) string {
	t := strings.ToUpper(strings.TrimSpace(s))
	for _, p := range []string{"FABRIC", "FI", "SWITCH"} {
		if r, ok := strings.CutPrefix(t, p); ok {
			t = strings.Trim(r, " -_:")
			break
		}
	}
	if t == "A" || t == "B" {
		return t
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
	return c.callFilterAt(ctx, c.path, method, attrs, f)
}

func (c *Client) callFilterAt(ctx context.Context, path, method string, attrs [][2]string, f *filter) (*answer, error) {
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
	if err := c.http.PostXML(ctx, path, b.Bytes(), &answerReader{method: method, out: &out}); err != nil {
		return nil, err
	}
	if out.ErrorCode != "" {
		return nil, &APIError{Method: method, Code: out.ErrorCode, Descr: out.ErrorDescr}
	}
	if out.cleaned > 0 {
		what := method
		for _, a := range attrs {
			if a[0] == "classId" {
				what = a[1]
			}
		}
		c.issue("xml_cleaned", c.src.Name, cleanedNote(what, out.cleaned))
	}
	return &out, nil
}

// Session is one logged-in cookie; always Close it (UCS caps sessions).
type Session struct {
	c       *Client
	cookie  string
	Version string
	// relogins: new logins after the cookie expired mid-read (at most one
	// per session, so a Central that keeps refusing costs one extra call).
	relogins int
	// since: when the cookie was last issued (login, refresh, re-login);
	// refresh: how long it lives without aaaRefresh (outRefreshPeriod).
	since   time.Time
	refresh time.Duration
	// Refreshes counts aaaRefresh calls (probe, tests).
	Refreshes int
	closed    bool
}

// DefaultRefreshPeriod is the cookie life when the login answer names none
// (Cisco's examples: outRefreshPeriod="600").
const DefaultRefreshPeriod = 600 * time.Second

// clock is time.Now (tests move it).
var clock = time.Now

func refreshPeriod(v string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return DefaultRefreshPeriod
}

// Login opens a session.
func (c *Client) Login(ctx context.Context) (*Session, error) {
	pw, err := c.src.Password()
	if err != nil {
		return nil, err
	}
	login := [][2]string{{"inName", c.src.Username}, {"inPassword", pw}}
	a, err := c.call(ctx, "aaaLogin", login)
	if err != nil && notHere(err) && !errors.As(err, new(*APIError)) {
		// The configured endpoint is not there (404, 405, 501, a web page):
		// try the mode's own, and keep the one that answers.
		def := "/xmlIM/central-mgr"
		if c.src.UCS.Mode == config.UCSManager {
			def = "/nuova"
		}
		if def != c.path {
			if a2, err2 := c.callFilterAt(ctx, def, "aaaLogin", login, nil); err2 == nil {
				c.issue("endpoint_fallback", c.src.Name, fmt.Sprintf("UCS has no XML API at %s: %s answered and is used", c.path, def))
				c.path, a, err = def, a2, nil
			}
		}
	}
	if err != nil {
		if isTimeout(err) {
			// UCS may have opened the session after all; SANset has no
			// cookie to log it out. It ends after UCS's session timeout.
			c.issue("login_timeout", c.src.Name, "UCS did not answer aaaLogin in time ("+err.Error()+"): not tried again this cycle; if UCS opened the session anyway it stays open until UCS's session timeout")
		}
		return nil, err
	}
	if a.OutCookie == "" {
		return nil, errors.New("ucs login: no cookie in the aaaLogin answer")
	}
	return &Session{c: c, cookie: a.OutCookie, Version: a.OutVersion, since: clock(), refresh: refreshPeriod(a.OutRefreshPeriod)}, nil
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Close logs out. It runs even if ctx is cancelled (leader lost, shutdown,
// cycle deadline), for at most httpx.CleanupTimeout, and only once. A
// failed logout is logged and reported: that session stays open on UCS
// until its session timeout and counts against the user's 32.
func (s *Session) Close(ctx context.Context) {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	ctx, cancel := httpx.CleanupContext(ctx)
	defer cancel()
	if _, err := s.c.call(ctx, "aaaLogout", [][2]string{{"inCookie", s.cookie}}); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && sessionExpired(err) {
			return // the session is already gone on UCS
		}
		s.c.issue("logout_failed", s.c.src.Name, "UCS logout failed ("+err.Error()+"): the session stays open on UCS until its session timeout")
	}
}

// keepAlive refreshes the cookie (aaaRefresh) when less than a minute of
// its refresh period is left, as Cisco's own SDK does (ucscsdk
// ucscsession.__start_refresh_timer: refresh_period - 60 s,
// https://github.com/CiscoUcs/ucscsdk/blob/master/ucscsdk/ucscsession.py).
// A normal cycle (deadline 60% of 5 minutes) never needs it; a slow hourly
// read or a long probe does. A refused refresh is not an error: the next
// call gets 552 and the session logs in again once.
func (s *Session) keepAlive(ctx context.Context) {
	margin := time.Minute
	if s.refresh <= 2*margin {
		margin = s.refresh / 2
	}
	if s.since.IsZero() || clock().Sub(s.since) < s.refresh-margin {
		return
	}
	pw, err := s.c.src.Password()
	if err != nil {
		return
	}
	s.Refreshes++
	a, err := s.c.call(ctx, "aaaRefresh", [][2]string{{"inName", s.c.src.Username}, {"inPassword", pw}, {"inCookie", s.cookie}})
	if err != nil || a.OutCookie == "" {
		why := "no cookie in the answer"
		if err != nil {
			why = err.Error()
		}
		s.c.issue("refresh_failed", s.c.src.Name, "UCS aaaRefresh failed ("+why+"): the read goes on and logs in again if the cookie is refused")
		s.since = clock() // try once per period, not before every call
		return
	}
	s.cookie, s.since = a.OutCookie, clock()
	if a.OutRefreshPeriod != "" {
		s.refresh = refreshPeriod(a.OutRefreshPeriod)
	}
}

// Resolve reads every object of a class (not hierarchical).
func (s *Session) Resolve(ctx context.Context, class string) ([]mo, error) {
	return s.ResolveFilter(ctx, class, nil)
}

// ResolveFilter reads the objects of a class that match f (nil: all).
func (s *Session) ResolveFilter(ctx context.Context, class string, f *filter) ([]mo, error) {
	s.keepAlive(ctx)
	a, err := s.c.resolveClass(ctx, [][2]string{{"cookie", s.cookie}, {"classId", class}, {"inHierarchical", "false"}}, class, f)
	if err != nil && sessionExpired(err) && s.relogins == 0 {
		// The cookie expired mid-read: log in again once and repeat the
		// call. The old cookie is gone on the server side; Close logs out
		// the new one, so no session is left open.
		s.relogins++
		ns, lerr := s.c.Login(ctx)
		if lerr != nil {
			return nil, fmt.Errorf("%w (login again: %v)", err, lerr)
		}
		s.cookie, s.since, s.refresh = ns.cookie, ns.since, ns.refresh
		s.c.issue("session_expired", s.c.src.Name, "UCS session expired during the read ("+err.Error()+"): logged in again once")
		a, err = s.c.resolveClass(ctx, [][2]string{{"cookie", s.cookie}, {"classId", class}, {"inHierarchical", "false"}}, class, f)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", class, err)
	}
	return a.OutConfigs.Items, nil
}

// VHBA is one server vHBA.
type VHBA struct {
	// WWPN: "" when no class gave a readable one (derived, 0, N/A, pending
	// everywhere): the vHBA is then keyed by Profile + Name + FI (v.key()), and
	// the topology matches it to its ESXi host by profile or server name.
	WWPN string `json:"wwpn"`
	// WWPNFrom: the class the WWPN was read from when it was not the first
	// choice ("vnicFc addr", "vnicFcIf initiator", "adaptorHostFcIf wwn").
	WWPNFrom string `json:"wwpn_from,omitempty"`
	FI       string `json:"fi"` // A or B
	Name     string `json:"name"`
	Profile  string `json:"profile"` // service profile name
	Server   string `json:"server"`  // physical server dn, e.g. sys/chassis-1/blade-3
	// Pinned: the FC uplink ("1/25") or SAN port-channel ("pc-10") the FI
	// pinned this vHBA to, from its virtual circuit (dcxVc). "" when the
	// source does not report circuits (Central often does not).
	Pinned string `json:"pinned,omitempty"`
	// VSAN: the vHBA's VSAN id, from the answers already read (vnicFcIf vnet
	// when that class was read for WWPNs, else the circuit's dcxVc vnet).
	// 0 when neither gave it: not known. VSANFrom says which.
	VSAN     int    `json:"vsan,omitempty"`
	VSANFrom string `json:"vsan_from,omitempty"`
	// HostIf: the VIC interface carrying this vHBA ("adaptor-1/host-fc-1"),
	// which names the VIC's own counters (adaptorVnicStats); "" when unread.
	HostIf string `json:"host_if,omitempty"`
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
	// ServerLinks and HostPorts: the blade side of the paths (IOM fabric
	// ports to FI server ports, IOM host ports to blades; serverports.go).
	// Not part of Hash: a link state change needs no topology rebuild.
	ServerLinks     []IOMLink     `json:"server_links,omitempty"`
	HostPorts       []IOMHostPort `json:"iom_host_ports,omitempty"`
	ServerPortsRead bool          `json:"server_ports_read,omitempty"`
	// Stale: UCS Central says it cannot see this domain now (lost
	// visibility, unregistered, suspended, connection lost; extpolClient).
	// The inventory is the last good read, kept as is, never shrunk or
	// removed while the state lasts. StaleReason says why, StaleSince
	// since when.
	Stale       bool      `json:"stale,omitempty"`
	StaleReason string    `json:"stale_reason,omitempty"`
	StaleSince  time.Time `json:"stale_since,omitzero"`
	// unread: parts whose class was refused in this read (partUplinks ...);
	// the collector keeps them from the last good read. Not saved.
	unread map[string]bool
	// state: Central's word for a domain it is not in touch with
	// ("lost-visibility", "suspended"); "" when in sync. Not saved.
	state string
}

// Hash is stable for the same content.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	c.ServerLinks, c.HostPorts, c.ServerPortsRead = nil, nil, false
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
	// One unreadable file is left out and reported, not the whole build.
	return sources.LoadJSONFiles[Inventory](dir, "ucs-", config.TypeUCS, nil)
}

var lsDn = regexp.MustCompile(`^(.*/ls-[^/]+)/`)

// fcPortDn: "switch-A/slot-1/switch-fc/port-3", or a breakout FC port
// ("switch-A/slot-1/switch-fc/aggr-port-33/port-1", 6536 FIs), stored as
// "1/33/1" as NX-OS and UCS Manager name it.
// The FI letter is matched in either case and stored upper case.
var fcPortDn = regexp.MustCompile(`switch-([ABab])/slot-(\d+)/switch-fc/(?:aggr-port-(\d+)/)?port-(\d+)$`)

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
	return Uplink{FI: strings.ToUpper(pm[1]), Port: port, State: m.get("operState"), WWPN: kuparashit.NormWWPN(m.get("wwn")),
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
	c.issues = nil
	c.inventory = true
	defer func() { c.inventory = false }()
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
		if n, ex := dedupeVHBAs(inv); n > 0 {
			c.issue("vhba_duplicate", c.src.Name, fmt.Sprintf("domain %s: %d vHBA WWPNs answered more than once (e.g. %s): counted once", inv.Domain, n, ex))
		}
	}
	return out, nil
}

// dedupeVHBAs keeps one vHBA per WWPN in a sorted domain. Central can
// answer a WWPN twice: the adaptor of the old and the new blade while a
// profile moves, or a global service profile and its copy in the domain
// (lsServer fallback). Counted twice, the FI's vHBA counts doubled and the
// pick between them changed from read to read. The one with the most
// detail is kept (profile, server, pinning), then the first by server.
func dedupeVHBAs(inv *Inventory) (n int, example string) {
	v := inv.VHBAs
	score := func(x VHBA) int {
		s := 0
		for _, f := range []string{x.Profile, x.Server, x.Pinned, x.Name} {
			if f != "" {
				s++
			}
		}
		return s
	}
	sort.SliceStable(v, func(i, j int) bool {
		if a, b := v[i].key(), v[j].key(); a != b {
			return a < b
		}
		if a, b := score(v[i]), score(v[j]); a != b {
			return a > b
		}
		if v[i].Server != v[j].Server {
			return v[i].Server < v[j].Server
		}
		return v[i].Name < v[j].Name
	})
	out := v[:0]
	for _, x := range v {
		if len(out) > 0 && x.key() == out[len(out)-1].key() {
			if n == 0 {
				example = x.key()
			}
			n++
			continue
		}
		out = append(out, x)
	}
	inv.VHBAs = out
	return n, example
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
	sort.Slice(inv.VHBAs, func(i, j int) bool { return inv.VHBAs[i].key() < inv.VHBAs[j].key() })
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

// needsIndex: some vHBA of the profiles has no readable addr (derived, 0,
// pending), so the other classes are read for it.
func needsIndex(servers, vnics []mo) bool {
	bound := map[string]bool{}
	for _, m := range servers {
		if m.get("pnDn") != "" {
			bound[m.get("dn")] = true
		}
	}
	for _, m := range vnics {
		if mm := lsDn.FindStringSubmatch(m.get("dn")); mm != nil && bound[mm[1]] {
			if w, _ := usableWWPN(m.getAny("addr", "wwpn", "pwwn", "wwn")); w == "" {
				return true
			}
		}
	}
	return false
}

var wwpnForm = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){7}$`)

// usableWWPN drops unassigned and pool-placeholder addresses. bad is true
// for a value that is neither a WWPN nor a known placeholder ("N/A",
// "not-applicable", a short or garbled string): left out and counted, so
// it never becomes a vHBA named "n/a" that every host would share.
func usableWWPN(raw string) (w string, bad bool) {
	w = kuparashit.NormWWPN(raw)
	switch {
	case w == "" || w == "0" || w == "derived" || w == "pending" || w == "unassigned" || w == "none" || w == "-" || strings.HasPrefix(w, "00:00:00:00"):
		return "", false
	case !wwpnForm.MatchString(w):
		return "", true
	}
	return w, false
}

// skips counts what a read left out, by reason, with one example each.
type skips struct {
	n   map[string]int
	ex  map[string]string
	ord []string
	// kept: vHBAs whose WWPN the first class did not give: read from another
	// class (recovered) or kept with no WWPN, by profile and name (keyless).
	recovered, keyless int
	exRecovered        string
	exKeyless          string
}

func (k *skips) add(reason, example string) {
	if k.n == nil {
		k.n, k.ex = map[string]int{}, map[string]string{}
	}
	if k.n[reason] == 0 {
		k.ord = append(k.ord, reason)
		k.ex[reason] = example
	}
	k.n[reason]++
}

// report turns the counts into issues: "3 vHBAs with a WWPN SANset cannot
// read ("N/A"): left out".
func (k *skips) report(c *Client) {
	if k.recovered > 0 {
		c.issue("vhba_wwpn_recovered", c.src.Name, fmt.Sprintf("%d vHBAs had no readable WWPN in their first class (e.g. %q): read from vnicFc, vnicFcIf or adaptorHostFcIf instead", k.recovered, k.exRecovered))
	}
	if k.keyless > 0 {
		c.issue("vhba_no_wwpn", c.src.Name, fmt.Sprintf("%d vHBAs have no readable WWPN in any UCS class (e.g. %s): kept by service profile, vHBA name and FI, matched to their ESXi host by name", k.keyless, k.exKeyless))
	}
	for _, r := range k.ord {
		c.issue("vhba_skipped", c.src.Name, fmt.Sprintf("%d %s (%q): left out", k.n[r], r, k.ex[r]))
	}
}

const (
	skipBadWWPN = "vHBAs with a WWPN SANset cannot read"
	skipNoFI    = "vHBAs not on fabric interconnect A or B (switchId)"
	skipUnassoc = "vHBAs of service profiles not associated with a server"
)

// readManager reads lsServer, vnicFc and fcPIo of one UCS Manager domain.
func (c *Client) readManager(ctx context.Context, s *Session, now time.Time) (*Inventory, error) {
	inv := &Inventory{Domain: c.src.Name, Version: s.Version, Collected: now}
	servers, err := s.Resolve(ctx, "lsServer")
	if err != nil {
		return nil, err
	}
	vhbas, err := s.Resolve(ctx, "vnicFc")
	if err != nil {
		return nil, err
	}
	var sk skips
	var idx *vnicIndex
	if needsIndex(servers, vhbas) {
		idx = c.loadVnicIndex(ctx, s, true)
	}
	profileVHBAs(servers, vhbas, &sk, idx, func(string, string) *Inventory { return inv })
	sk.report(c)
	doms := map[string]*Inventory{"": inv}
	none := func(string) string { return "" }
	c.readUplinks(ctx, s, doms, none)
	setPortChannels(ctx, s, doms, none)
	readSanPCs(ctx, s, doms, none)
	readCircuits(ctx, s, doms, none)
	c.readServerPorts(ctx, s, doms, none)
	c.readHostIfs(ctx, s, inv)
	return inv, nil
}

// profileVHBAs turns service profiles (lsServer) and their vHBAs (vnicFc)
// into vHBAs. place gives the domain of a vHBA from its vnicFc dn and its
// profile's server (pnDn); nil leaves it out. A profile with no server
// (not associated, or gone between the two reads) is left out and counted:
// its WWPN is logged in nowhere.
func profileVHBAs(servers, vnics []mo, sk *skips, idx *vnicIndex, place func(vnicDn, pnDn string) *Inventory) {
	type prof struct{ name, pn string }
	profiles := map[string]prof{}
	for _, m := range servers {
		profiles[m.get("dn")] = prof{m.get("name"), m.get("pnDn")}
	}
	for _, m := range vnics {
		mm := lsDn.FindStringSubmatch(m.get("dn"))
		if mm == nil {
			continue // templates and other non-profile vHBAs
		}
		p := profiles[mm[1]]
		if p.pn == "" {
			sk.add(skipUnassoc, mm[1])
			continue
		}
		fi := fiSide(m.getAny("switchId", "fiId", "fabricId"))
		if fi != "A" && fi != "B" {
			if fi = idx.side(m.get("dn")); fi == "" {
				sk.add(skipNoFI, m.get("switchId"))
				continue
			}
		}
		w, _ := usableWWPN(m.getAny("addr", "wwpn", "pwwn", "wwn"))
		from := ""
		if w == "" {
			if w, from = idx.wwpn(m.get("dn")); w != "" {
				sk.recovered++
				if sk.exRecovered == "" {
					sk.exRecovered = m.get("addr")
				}
			}
		}
		inv := place(m.get("dn"), p.pn)
		if inv == nil {
			continue
		}
		name := m.get("name")
		if name == "" {
			if i := strings.LastIndex(m.get("dn"), "/fc-"); i >= 0 {
				name = m.get("dn")[i+4:]
			}
		}
		profile := p.name
		if profile == "" {
			profile = strings.TrimPrefix(mm[1][strings.LastIndex(mm[1], "/")+1:], "ls-")
		}
		if w == "" {
			sk.keyless++
			if sk.exKeyless == "" {
				sk.exKeyless = profile + "/" + name + " on FI " + fi
			}
		}
		vs, vsFrom := idx.vsan(m.get("dn"))
		inv.VHBAs = append(inv.VHBAs, VHBA{WWPN: w, WWPNFrom: from, FI: fi, Name: name, Profile: profile, Server: p.pn, VSAN: vs, VSANFrom: vsFrom})
	}
}

// readUplinks reads fcPIo (one call). Best effort: a refused class leaves
// the uplinks unread, and the collector keeps the last good ones, instead
// of failing the whole hourly read (and with it every vHBA change).
func (c *Client) readUplinks(ctx context.Context, s *Session, doms map[string]*Inventory, key func(dn string) string) {
	ports, err := s.Resolve(ctx, "fcPIo")
	if errors.Is(err, ErrClassAbsent) && ctx.Err() == nil {
		// fcPIo (the FI's physical FC port) is not on every release or data
		// manager: the FC uplink port configuration (fabricFcSanEp) names the
		// same ports with their state, without the WWPN, speed and SFP.
		eps, eerr := s.Resolve(ctx, "fabricFcSanEp")
		if eerr == nil {
			c.issue("class_alternative", c.src.Name, "fcPIo is not on this UCS version: FC uplinks read from fabricFcSanEp instead (no WWPN, speed or SFP type)")
			for _, m := range eps {
				if u, ok := uplinkFromSanEp(m); ok {
					if inv := doms[key(m.get("dn"))]; inv != nil {
						inv.Uplinks = append(inv.Uplinks, u)
					}
				}
			}
			return
		}
	}
	if err != nil {
		markUnread(doms, partUplinks)
		c.issue("class_refused", c.src.Name, "fcPIo refused ("+err.Error()+"): FC uplinks kept from the last read")
		return
	}
	for _, m := range ports {
		if u, ok := uplink(m); ok {
			if inv := doms[key(m.get("dn"))]; inv != nil {
				inv.Uplinks = append(inv.Uplinks, u)
			}
		}
	}
}

// uplinkFromSanEp turns one fabricFcSanEp (an FI port configured as an FC
// uplink; ucsmsdk FabricFcSanEp: switchId, slotId, portId, aggrPortId,
// adminState, ifRole, operState) into an uplink; false when disabled.
func uplinkFromSanEp(m mo) (Uplink, bool) {
	fi, slot, port := strings.ToUpper(strings.TrimSpace(m.get("switchId"))), m.get("slotId"), m.get("portId")
	if (fi != "A" && fi != "B") || slot == "" || port == "" || strings.EqualFold(m.get("adminState"), "disabled") {
		return Uplink{}, false
	}
	if r := strings.ToLower(m.get("ifRole")); r != "" && r != "network" {
		return Uplink{}, false
	}
	if strings.EqualFold(m.get("operState"), "sfp-not-present") {
		return Uplink{}, false
	}
	p := slot + "/" + port
	if a := m.get("aggrPortId"); a != "" && a != "0" {
		p = slot + "/" + a + "/" + port
	}
	return Uplink{FI: fi, Port: p, State: m.get("operState")}, true
}

// Parts of an inventory read by a best-effort class.
const (
	partUplinks   = "uplinks"    // fcPIo
	partPCMembers = "pc_members" // fabricFcSanPcEp
	partPCs       = "pcs"        // fabricFcSanPc
	partCircuits  = "circuits"   // dcxVc
)

// markUnread notes that a class was refused for every domain.
func markUnread(doms map[string]*Inventory, part string) {
	for _, inv := range doms {
		if inv.unread == nil {
			inv.unread = map[string]bool{}
		}
		inv.unread[part] = true
	}
}

// keepUnread fills the parts of inv that this read could not get from p,
// the last good inventory of the same domain, so one refused call does not
// empty the uplinks, port-channels or pinning (and rebuild the topology).
func keepUnread(inv, p *Inventory) (kept []string) {
	if p == nil || len(inv.unread) == 0 {
		return nil
	}
	if inv.unread[partUplinks] && len(p.Uplinks) > 0 {
		inv.Uplinks = append([]Uplink(nil), p.Uplinks...)
		kept = append(kept, "FC uplinks")
	} else if inv.unread[partPCMembers] {
		prev := map[[2]string]string{}
		for _, u := range p.Uplinks {
			prev[[2]string{u.FI, u.Port}] = u.PortChannel
		}
		for i := range inv.Uplinks {
			if pc := prev[[2]string{inv.Uplinks[i].FI, inv.Uplinks[i].Port}]; pc != "" {
				inv.Uplinks[i].PortChannel = pc
				kept = append(kept, "port-channel members")
			}
		}
	}
	if inv.unread[partPCs] && len(p.PortChannels) > 0 {
		inv.PortChannels = append([]PortChannel(nil), p.PortChannels...)
		kept = append(kept, "SAN port-channels")
	}
	if inv.unread[partServerPorts] && p.ServerPortsRead {
		inv.ServerLinks = append([]IOMLink(nil), p.ServerLinks...)
		inv.HostPorts = append([]IOMHostPort(nil), p.HostPorts...)
		inv.ServerPortsRead = true
		kept = append(kept, "server ports")
	}
	if inv.unread[partCircuits] && p.Circuits {
		inv.Circuits = true
		prev := map[string]string{}
		for _, v := range p.VHBAs {
			prev[v.key()+"|"+v.FI] = v.Pinned
		}
		for i := range inv.VHBAs {
			inv.VHBAs[i].Pinned = prev[inv.VHBAs[i].key()+"|"+inv.VHBAs[i].FI]
		}
		kept = append(kept, "vHBA pinning")
	}
	return slices.Compact(kept)
}

// pcMemberDn: a SAN port-channel member, "fabric/san/A/pc-10/ep-slot-1-port-3"
// (UCS Manager) or the same under "compute/sys-<id>/" (Central); breakout
// ports add "-aggr-port-<n>". Field names to confirm on site (probe).
var pcMemberDn = regexp.MustCompile(`san/([ABab])/pc-(\d+)/ep-slot-(\d+)(?:-aggr-port-(\d+))?-port-(\d+)$`)

// setPortChannels reads the FC uplink port-channel members (fabricFcSanPcEp,
// one call) and marks each uplink with its port-channel. Best effort: an FI
// without SAN port-channels, or a server that refuses the class, leaves them "".
// key gives the domain key of a member's dn (Central: its sys id).
func setPortChannels(ctx context.Context, s *Session, doms map[string]*Inventory, key func(dn string) string) {
	eps, err := s.Resolve(ctx, "fabricFcSanPcEp")
	if err != nil {
		markUnread(doms, partPCMembers)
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
			if u := &inv.Uplinks[i]; u.FI == strings.ToUpper(pm[1]) && u.Port == port {
				u.PortChannel = pm[2]
			}
		}
	}
}

var (
	centralSys     = regexp.MustCompile(`^(?:compute/)?sys-(\d+)(/|$)`)
	centralServer  = regexp.MustCompile(`^(?:compute/)?sys-\d+/(.+?)/adaptor-`)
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
	if len(systems) == 0 {
		// A Central with no domain is never the real answer on site; it is a
		// Central whose inventory is not up (restart, database problem) or a
		// user that sees no domain. An error keeps every domain's last good
		// file instead of counting them all as gone.
		return nil, fmt.Errorf("ucs computeSystem: %w", ErrNoDomains)
	}
	doms := map[string]*Inventory{}
	for _, d := range centralDomains(systems, c.known) {
		inv := &Inventory{Domain: d.name, Source: c.src.Name, SysID: d.id, Version: s.Version, Collected: now, state: d.state}
		if d.state != "" {
			inv.Stale, inv.StaleReason, inv.StaleSince = true, "UCS Central says the domain is "+d.state, now
		}
		doms[d.id] = inv
	}
	c.readDomainStates(ctx, s, doms, now)
	domain := func(dn string) *Inventory {
		mm := centralSys.FindStringSubmatch(dn)
		if mm == nil {
			return nil
		}
		return doms[mm[1]]
	}
	var sk skips
	ifs, ierr := s.Resolve(ctx, "adaptorHostFcIf")
	var idx *vnicIndex
	index := func() *vnicIndex {
		if idx == nil {
			idx = c.loadVnicIndex(ctx, s, false)
		}
		return idx
	}
	for _, m := range ifs {
		inv := domain(m.get("dn"))
		if inv == nil {
			continue // unknown domain
		}
		vnic := m.get("vnicDn")
		w, _ := usableWWPN(m.getAny("wwn", "pwwn", "wwpn", "addr"))
		from := ""
		if w == "" && vnic == "" {
			continue // an adaptor lane no vHBA is bound to
		}
		if w == "" {
			if w, from = index().wwpn(vnic); w != "" {
				sk.recovered++
				if sk.exRecovered == "" {
					sk.exRecovered = m.get("wwn")
				}
			}
		}
		fi := fiSide(m.getAny("switchId", "fiId", "fabricId"))
		if fi != "A" && fi != "B" {
			if fi = index().side(vnic); fi == "" {
				sk.add(skipNoFI, m.get("switchId"))
				continue // not an FC lane of an FI
			}
		}
		v := VHBA{WWPN: w, WWPNFrom: from, FI: fi, Name: m.get("name")}
		v.VSAN, v.VSANFrom = idx.vsan(vnic) // only when the index was read anyway: no extra call
		if pm := centralProfile.FindStringSubmatch(vnic + "/"); pm != nil {
			v.Profile = pm[1]
		}
		if i := strings.LastIndex(vnic, "/fc-"); i >= 0 {
			v.Name = vnic[i+4:] // the vHBA name from the profile (fc0), not the adaptor port
		}
		if sm := centralServer.FindStringSubmatch(m.get("dn")); sm != nil {
			v.Server = sm[1]
		}
		if hm := hostFcDn.FindStringSubmatch(m.get("dn")); hm != nil {
			v.HostIf = hm[2]
		}
		if w == "" {
			if v.Profile == "" {
				sk.add(skipBadWWPN, m.get("wwn"))
				continue // nothing to key it by
			}
			sk.keyless++
			if sk.exKeyless == "" {
				sk.exKeyless = v.Profile + "/" + v.Name + " on FI " + fi
			}
		}
		inv.VHBAs = append(inv.VHBAs, v)
	}
	if (ierr != nil || len(ifs) == 0) && len(doms) > 0 {
		// Central answered no adaptor vHBAs at all (refused, or a version
		// or inventory state that keeps none): read them from the service
		// profiles instead, two calls, only in this case.
		why := "no objects"
		if ierr != nil {
			why = ierr.Error()
		}
		n, err := c.centralProfiles(ctx, s, doms, &sk)
		switch {
		case err != nil && ierr != nil:
			return nil, ierr
		case err != nil:
			c.issue("vhbas_fallback", c.src.Name, "adaptorHostFcIf answered "+why+" and lsServer/vnicFc failed ("+err.Error()+"): no vHBAs read")
		default:
			c.issue("vhbas_fallback", c.src.Name, fmt.Sprintf("adaptorHostFcIf answered %s: %d vHBAs read from service profiles (lsServer, vnicFc) instead", why, n))
		}
	}
	sk.report(c)
	sysKey := func(dn string) string {
		if mm := centralSys.FindStringSubmatch(dn); mm != nil {
			return mm[1]
		}
		return ""
	}
	c.readUplinks(ctx, s, doms, sysKey)
	setPortChannels(ctx, s, doms, sysKey)
	readSanPCs(ctx, s, doms, sysKey)
	readCircuits(ctx, s, doms, sysKey)
	c.readServerPorts(ctx, s, doms, sysKey)
	out := make([]*Inventory, 0, len(doms))
	for _, inv := range doms {
		out = append(out, inv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

// ErrNoDomains: UCS Central answered computeSystem with no domain.
var ErrNoDomains = errors.New("UCS Central answered no UCS domains: its inventory is not ready, or this user sees no domain (check the user's locale/role in Central); every domain's last good data is kept")

func sysNum(m mo) int {
	id := m.get("id")
	if id == "" {
		if mm := centralSys.FindStringSubmatch(m.get("dn")); mm != nil {
			id = mm[1]
		}
	}
	n, err := strconv.Atoi(id)
	if err != nil {
		return int(^uint(0) >> 1)
	}
	return n
}

// readDomainStates reads Central's registration record of each domain
// (extpolClient, one call per hourly read: operState registered /
// lost-visibility / unregistered / registering / synchronizing /
// version-mismatch, suspendState on/off, connectionState connected /
// lost-connectivity; ucscsdk mometa/extpol/ExtpolClient.py,
// https://github.com/CiscoUcs/ucscsdk/blob/master/ucscsdk/mometa/extpol/ExtpolClient.py).
// A domain Central cannot see is marked Stale: the collector keeps its last
// good inventory instead of shrinking or removing it. extpolClient's id is
// matched with computeSystem's id (both the domain id Central assigned,
// 1008 in compute/sys-1008; to confirm with the probe), else by name.
// Best effort: a refused class leaves every domain as read.
func (c *Client) readDomainStates(ctx context.Context, s *Session, doms map[string]*Inventory, now time.Time) {
	clients, err := s.Resolve(ctx, "extpolClient")
	if err != nil {
		c.issue("class_refused", c.src.Name, "extpolClient refused ("+err.Error()+"): domain registration state (lost visibility, suspended) not known")
		return
	}
	byName := map[string]*Inventory{}
	for _, inv := range doms {
		byName[strings.ToLower(inv.Domain)] = inv
	}
	for _, m := range clients {
		inv := doms[m.get("id")]
		if inv == nil {
			inv = byName[strings.ToLower(m.get("name"))]
		}
		if inv == nil {
			continue
		}
		if why := domainStale(m.get("operState"), m.get("suspendState"), m.get("connectionState")); why != "" {
			inv.Stale, inv.StaleReason, inv.StaleSince = true, why, now
		}
	}
}

// domainStale says why Central cannot be trusted for a domain now, "" when
// it can.
func domainStale(oper, suspend, conn string) string {
	var why []string
	switch o := strings.ToLower(strings.TrimSpace(oper)); o {
	case "", "registered":
	default:
		why = append(why, "Central state "+o)
	}
	if strings.EqualFold(suspend, "on") {
		why = append(why, "suspended in Central")
	}
	if strings.EqualFold(conn, "lost-connectivity") {
		why = append(why, "Central lost connectivity")
	}
	return strings.Join(why, ", ")
}

// centralProfiles reads the vHBAs from service profiles (lsServer, vnicFc)
// when Central's adaptorHostFcIf has none. A profile's server (pnDn,
// "compute/sys-1008/chassis-1/blade-3") names its domain; a domain-local
// profile also has it in its own dn. Server is kept in the same short form
// as adaptorHostFcIf gives ("chassis-1/blade-3").
func (c *Client) centralProfiles(ctx context.Context, s *Session, doms map[string]*Inventory, sk *skips) (int, error) {
	servers, err := s.Resolve(ctx, "lsServer")
	if err != nil {
		return 0, err
	}
	vnics, err := s.Resolve(ctx, "vnicFc")
	if err != nil {
		return 0, err
	}
	n := 0
	var idx *vnicIndex
	if needsIndex(servers, vnics) {
		idx = c.loadVnicIndex(ctx, s, true)
	}
	profileVHBAs(servers, vnics, sk, idx, func(vnicDn, pnDn string) *Inventory {
		mm := centralSys.FindStringSubmatch(pnDn)
		if mm == nil {
			mm = centralSys.FindStringSubmatch(vnicDn)
		}
		if mm == nil || doms[mm[1]] == nil {
			return nil
		}
		n++
		return doms[mm[1]]
	})
	for _, inv := range doms {
		for i := range inv.VHBAs {
			if k := serverKey.FindString(inv.VHBAs[i].Server); k != "" {
				inv.VHBAs[i].Server = k
			}
		}
	}
	return n, nil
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
	// links: the last server-port, IOM and VIC counters; linksOK: the
	// source answered them at the last hourly read (asked every 5 minutes
	// only then).
	links   []LinkStats
	linksOK bool
}

// guardRead keeps the last good inventory of a domain that came back with
// no vHBAs or less than half of them, and of a domain missing from this
// read, until that repeats sources.ConfirmReads reads in a row. Only then is
// the domain's file replaced or removed.
func (col *Collector) guardRead(invs []*Inventory) []*Inventory {
	col.loadGood()
	seen := map[string]bool{}
	sysOf := map[string]string{} // sys id -> domain name in this read
	out := make([]*Inventory, 0, len(invs))
	for _, inv := range invs {
		f := inv.File()
		seen[f] = true
		if inv.SysID != "" {
			sysOf[inv.SysID] = inv.Domain
		}
		delete(col.missing, f)
		p := col.good[f]
		// The shrink guard counts per domain: with one key for every
		// domain, a healthy domain reset the count of a shrunk one (kept
		// forever) and two shrunk domains reached 3 in two reads. Problems
		// carry the Central's name (its Sources row), the domain in the text.
		key := "domain " + inv.Domain + " vhbas"
		if inv.Stale {
			if p != nil && len(p.VHBAs) > 0 {
				// Central cannot see the domain: what it answers for it now
				// is not news about the domain. Keep the last good read as is.
				since := inv.StaleSince
				if p.Stale && !p.StaleSince.IsZero() {
					since = p.StaleSince
				}
				kept := *p
				kept.Stale, kept.StaleReason, kept.StaleSince = true, inv.StaleReason, since
				inv = &kept
				sources.Problem(config.TypeUCS, col.c.src.Name, "domain_stale_kept", fmt.Sprintf("domain %s: %s; FI data kept from the read of %s (stale since %s)",
					inv.Domain, inv.StaleReason, p.Collected.UTC().Format(time.RFC3339), since.UTC().Format(time.RFC3339)))
			} else {
				sources.Problem(config.TypeUCS, col.c.src.Name, "domain_stale", fmt.Sprintf("domain %s: %s; no earlier read to keep, data as Central answered (%d vHBAs)", inv.Domain, inv.StaleReason, len(inv.VHBAs)))
			}
		} else if p != nil && !col.guard.Allow(config.TypeUCS, col.c.src.Name, key, len(p.VHBAs), len(inv.VHBAs)) {
			inv = p
		} else if kept := keepUnread(inv, p); len(kept) > 0 {
			sources.Problem(config.TypeUCS, col.c.src.Name, "class_refused_kept", "domain "+inv.Domain+": "+strings.Join(kept, ", ")+" kept from the last read (class refused)")
		}
		col.good[f] = inv
		out = append(out, inv)
	}
	if col.c.src.UCS.Mode != config.UCSManager {
		for f, p := range col.good {
			if seen[f] {
				continue
			}
			if nf := sysOf[p.SysID]; p.SysID != "" && nf != "" {
				// The same domain under a new name: drop the old file now,
				// or its vHBAs sit in two domains for three hours.
				sources.Problem(config.TypeUCS, col.c.src.Name, "domain_renamed", fmt.Sprintf("domain %s (sys-%s) is now named %s in Central; old name removed", p.Domain, p.SysID, nf))
				delete(col.good, f)
				delete(col.missing, f)
				continue
			}
			col.missing[f]++
			if n := col.missing[f]; n < sources.ConfirmReads {
				sources.Problem(config.TypeUCS, col.c.src.Name, "domain_missing_kept", fmt.Sprintf("domain %s missing from computeSystem (read %d of %d); last good kept", p.Domain, n, sources.ConfirmReads))
				out = append(out, p)
				continue
			}
			sources.Problem(config.TypeUCS, col.c.src.Name, "domain_removed", fmt.Sprintf("domain %s missing %d reads in a row; removed", p.Domain, col.missing[f]))
			delete(col.good, f)
			delete(col.missing, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	col.rememberNames(out)
	return out
}

// loadGood fills the last good inventories, after a restart from what an
// earlier run saved, and the domain names they used.
func (col *Collector) loadGood() {
	if col.good != nil {
		return
	}
	src := col.c.src.Name
	col.good, col.missing = map[string]*Inventory{}, map[string]int{}
	if col.Dir != "" {
		saved, _ := LoadDir(col.Dir)
		for _, inv := range saved {
			if inv.Source == src || (inv.Source == "" && inv.Domain == src) {
				col.good[inv.File()] = inv
			}
		}
	}
	var invs []*Inventory
	for _, inv := range col.good {
		invs = append(invs, inv)
	}
	col.rememberNames(invs)
}

// rememberNames keeps the name each Central sys id has now, for the next read.
func (col *Collector) rememberNames(invs []*Inventory) {
	known := map[string]string{}
	for _, inv := range invs {
		if inv.SysID != "" && inv.Source == col.c.src.Name {
			known[inv.SysID] = inv.Domain
		}
	}
	col.c.known = known
}

// Client is the collector's client (its Issues name what the last read left out).
func (col *Collector) Client() *Client { return col.c }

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
	col.c.issues = nil
	// One session per cycle, always logged out (UCS caps sessions per user).
	s, err := col.c.Login(ctx)
	if err == nil {
		// Deferred, so the session is logged out also when a read panics
		// (the deferred logout runs while the panic unwinds).
		defer s.Close(context.WithoutCancel(ctx))
		if needInv {
			var invs []*Inventory
			col.loadGood()
			invs, err = col.c.readDomains(ctx, s, now)
			if err == nil && ctx.Err() != nil {
				// Cancelled mid-read (leader lost, shutdown): classes that failed on the
				// cancel were "kept from the last read"; never save or report that as a read.
				err = ctx.Err()
			}
			if err == nil {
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
			if col.c.src.UCS.ServerPortsOn() && ctx.Err() == nil && (col.linksOK || needInv) {
				links, ok := readLinkStats(ctx, s, col.invs, col.c.domainOf(col.invs), now)
				if needInv {
					col.linksOK = ok
				}
				if ok {
					col.links = links
				}
			}
		}
	}
	if col.invs != nil {
		r.State = append(r.State, liveSamples(col.c.src.Name, col.live, now)...)
		r.State = append(r.State, inventorySamples(col.c.src.Name, col.invs, now)...)
		if col.c.src.UCS.ServerPortsOn() {
			r.State = append(r.State, serverPortSamples(col.c.src.Name, col.invs, now)...)
			if col.linksOK {
				r.State = append(r.State, linkSamples(col.c.src.Name, col.links)...)
			}
			avail := 0.0
			if col.linksOK {
				avail = 1
			}
			r.State = append(r.State, metrics.NewSample("sanset_ucs_server_stats_available", avail, now, metrics.L("instance", col.c.src.Name), metrics.L("source", col.c.src.Name)))
		}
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
			l := []metrics.Label{metrics.L("instance", inv.Domain), metrics.L("source", col.c.src.Name), metrics.L("fi", fi)}
			r.State = append(r.State,
				metrics.NewSample("sanset_ucs_vhbas", float64(n), now, l...),
				metrics.NewSample("sanset_ucs_fc_uplinks_up", float64(up), now, l...))
		}
		r.Pull.Objects += len(inv.VHBAs)
		if col.c.src.UCS.Mode != config.UCSManager {
			stale := 0.0
			if inv.Stale {
				stale = 1
			}
			// 1 while Central cannot see the domain and its last good data is shown.
			r.State = append(r.State, metrics.NewSample("sanset_ucs_domain_stale", stale, now, metrics.L("instance", inv.Domain), metrics.L("source", col.c.src.Name)))
		}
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
	steps := "login, computeSystem, extpolClient, adaptorHostFcIf, fcPIo, fabricFcSanPcEp, fabricFcSanPc, dcxVc, fcStats, fcErrStats, faultInst, logout"
	if c.src.UCS.Mode == config.UCSManager {
		steps = "login, lsServer, vnicFc, fcPIo, fabricFcSanPcEp, fabricFcSanPc, dcxVc, fcStats, fcErrStats, faultInst, logout"
	}
	if c.src.UCS.ServerPortsOn() {
		extra := "etherSwitchIntFIo, etherServerIntFIo, etherErrStats, etherTxStats, adaptorVnicStats"
		if c.src.UCS.Mode == config.UCSManager {
			extra = "etherSwitchIntFIo, etherServerIntFIo, adaptorHostFcIf, etherErrStats, etherTxStats, adaptorVnicStats"
		}
		steps = strings.Replace(steps, ", logout", ", "+extra+", logout", 1)
	}
	var invs []*Inventory
	var lv Live
	var links []LinkStats
	linksOK := false
	err := rec.Step(steps, func() (n int, err error) {
		s, err := c.Login(ctx)
		if err != nil {
			return 0, err
		}
		defer s.Close(context.WithoutCancel(ctx))
		rec.R.Note("ucs session", fmt.Sprintf("cookie refresh period %s (aaaRefresh 1 min before it ends), logged out at the end", s.refresh))
		if invs, err = c.readDomains(ctx, s, now); err != nil {
			return 0, err
		}
		lv = readLive(ctx, s, c.domainOf(invs), true, now)
		if c.src.UCS.ServerPortsOn() {
			links, linksOK = readLinkStats(ctx, s, invs, c.domainOf(invs), now)
		}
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
				line := fmt.Sprintf("%d vHBAs, %d FC uplinks", len(inv.VHBAs), len(inv.Uplinks))
				if inv.Stale {
					line += "; STALE: " + inv.StaleReason + " (the collector keeps its last good data)"
					rec.R.Check(probe.Warn, "ucs domain "+inv.Domain, inv.StaleReason)
				}
				rec.R.Note("domain "+inv.Domain, line)
			}
		}
		rec.R.Note("domains", strconv.Itoa(len(invs)))
		if d := dupWWPNs(invs); d != "" {
			rec.R.Check(probe.Warn, "ucs vHBA WWPNs in more than one domain", d)
		}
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
		if c.src.UCS.ServerPortsOn() {
			probeServerPorts(rec.R, invs, links, linksOK)
		} else {
			rec.R.Note("server ports, IOMs, VIC (ucs.server_ports)", "off for this source")
		}
		if lv.FaultsRead {
			rec.R.Note("open faults on FI FC ports (faultInst)", strconv.Itoa(len(lv.Faults)))
		} else {
			rec.R.Note("open faults on FI FC ports (faultInst)", "class refused or filter not supported")
		}
	}
	for _, line := range c.issues {
		rec.R.Check(probe.Warn, "ucs data", line)
	}
	return rec.Finish(err)
}

// dupWWPNs says how many vHBA WWPNs appear in more than one domain (two
// domains handing out the same default pool), with one example; "" when
// none. Such a WWPN joins an ESXi HBA to a guessed FI.
func dupWWPNs(invs []*Inventory) string {
	where := map[string][]string{}
	for _, inv := range invs {
		for _, v := range inv.VHBAs {
			if v.WWPN == "" {
				continue
			}
			if d := where[v.WWPN]; len(d) == 0 || d[len(d)-1] != inv.Domain {
				where[v.WWPN] = append(d, inv.Domain)
			}
		}
	}
	n, ex := 0, ""
	for w, d := range where {
		if len(d) > 1 {
			n++
			if ex == "" || w < ex[:23] {
				ex = w + " in " + strings.Join(d, ", ")
			}
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d WWPNs (e.g. %s): the path uses the first domain by name for them; check the WWPN pools", n, ex)
}
