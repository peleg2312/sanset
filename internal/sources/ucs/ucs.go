// Package ucs reads the vHBAs of a Cisco UCS domain (one fabric interconnect
// pair) through the UCS XML API: which FI (A or B) carries each server vHBA
// WWPN, its service profile and blade. That fills the "fabric interconnect"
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
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Retries:            src.Budget.Retries,
		PostAllowlist:      []string{src.UCS.Endpoint}, // only read methods are built, see call
		Transport:          transport,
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
	b.WriteString("/>")
	var out answer
	if err := c.http.PostXML(ctx, c.path, b.Bytes(), &out); err != nil {
		return nil, err
	}
	if out.ErrorCode != "" {
		return nil, fmt.Errorf("ucs %s: error %s: %s", method, out.ErrorCode, out.ErrorDescr)
	}
	return &out, nil
}

// Session is one logged-in cookie; always Close it (UCS Manager caps sessions).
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
func (s *Session) Close(ctx context.Context) {
	_, _ = s.c.call(ctx, "aaaLogout", [][2]string{{"inCookie", s.cookie}})
}

// Resolve reads every object of a class (not hierarchical).
func (s *Session) Resolve(ctx context.Context, class string) ([]mo, error) {
	a, err := s.c.call(ctx, "configResolveClass", [][2]string{{"cookie", s.cookie}, {"classId", class}, {"inHierarchical", "false"}})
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
}

// Uplink is one FC uplink port of an FI.
type Uplink struct {
	FI    string `json:"fi"`
	Port  string `json:"port"` // slot/port
	State string `json:"state"`
	WWPN  string `json:"wwpn,omitempty"`
}

// Inventory is one UCS domain; saved hourly as JSON.
type Inventory struct {
	Domain    string    `json:"domain"` // source name
	Version   string    `json:"version"`
	Collected time.Time `json:"collected"`
	VHBAs     []VHBA    `json:"vhbas"`
	Uplinks   []Uplink  `json:"uplinks"`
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
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, "ucs-"+inv.Domain+".json")
	if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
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
var fcPortDn = regexp.MustCompile(`switch-([AB])/slot-(\d+)/switch-fc/port-(\d+)$`)

// ReadInventory logs in, reads vnicFc, lsServer and fcPIo, and logs out (5 calls).
func (c *Client) ReadInventory(ctx context.Context, now time.Time) (*Inventory, error) {
	s, err := c.Login(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close(context.WithoutCancel(ctx))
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
		dn := m.get("dn")
		mm := lsDn.FindStringSubmatch(dn)
		if mm == nil {
			continue // templates and other non-profile vHBAs
		}
		w := kuparashit.NormWWPN(m.get("addr"))
		if w == "" || w == "derived" || strings.HasPrefix(w, "00:00:00:00") {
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
		pm := fcPortDn.FindStringSubmatch(m.get("dn"))
		if pm == nil {
			continue
		}
		inv.Uplinks = append(inv.Uplinks, Uplink{FI: pm[1], Port: pm[2] + "/" + pm[3], State: m.get("operState"), WWPN: kuparashit.NormWWPN(m.get("wwn"))})
	}
	sort.Slice(inv.VHBAs, func(i, j int) bool { return inv.VHBAs[i].WWPN < inv.VHBAs[j].WWPN })
	sort.Slice(inv.Uplinks, func(i, j int) bool {
		if inv.Uplinks[i].FI != inv.Uplinks[j].FI {
			return inv.Uplinks[i].FI < inv.Uplinks[j].FI
		}
		return inv.Uplinks[i].Port < inv.Uplinks[j].Port
	})
	return inv, nil
}

// Collector reads the inventory hourly and re-emits counts every cycle.
type Collector struct {
	c        *Client
	Dir      string
	inv      *Inventory
	invAt    time.Time
	lastHash string
}

// NewCollector wraps a client.
func NewCollector(c *Client, dir string) *Collector { return &Collector{c: c, Dir: dir} }

// Result of one cycle.
type Result struct {
	State     []metrics.Sample
	Pull      metrics.PullResult
	Inventory *Inventory
}

// Cycle refreshes the inventory when it is an hour old.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	c0, t0 := col.c.http.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeUCS, Instance: col.c.src.Name, Progress: 1}}
	var err error
	if col.inv == nil || now.Sub(col.invAt) >= time.Hour {
		var inv *Inventory
		if inv, err = col.c.ReadInventory(ctx, now); err == nil {
			col.inv, col.invAt = inv, now
			if h := inv.Hash(); h != col.lastHash {
				if col.Dir != "" {
					err = inv.Save(col.Dir)
				}
				col.lastHash, r.Inventory = h, inv
			}
		}
	}
	if inv := col.inv; inv != nil {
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
		r.Pull.Objects = len(inv.VHBAs)
	}
	c1 := col.c.http.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

// Probe reads the inventory once.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeUCS, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	var inv *Inventory
	err := rec.Step("login, lsServer, vnicFc, fcPIo, logout", func() (n int, err error) {
		inv, err = c.ReadInventory(ctx, now)
		if inv != nil {
			n = len(inv.VHBAs)
		}
		return n, err
	})
	if inv != nil {
		rec.R.Version = inv.Version
		rec.R.Objects = len(inv.VHBAs)
		perFI := map[string]int{}
		for _, v := range inv.VHBAs {
			perFI[v.FI]++
		}
		rec.R.Note("vhbas", fmt.Sprintf("FI-A %d, FI-B %d", perFI["A"], perFI["B"]))
		rec.R.Note("fc uplinks", strconv.Itoa(len(inv.Uplinks)))
	}
	return rec.Finish(err)
}
