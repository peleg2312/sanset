package api

// The Interop page: each ESXi host's HBA model, driver and firmware, ESXi
// build and UCS release, and the arrays and switches it uses, checked
// against compatibility rows imported offline (internal/interop): a signed
// interop pack, or CSV / Broadcom Compatibility Guide files and model
// drafts that an admin confirms. Mixed drivers and firmware inside a
// cluster or UCS domain need no pack. docs/interop.md.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/interop"
	"github.com/peleg2312/sanset/internal/topology"
)

// InteropConf is where the interop pack, imports and drafts are kept. The
// signing keys are the advisory pack's (advisories.keys_file).
type InteropConf struct {
	Store SettingsStore
	Keys  func() ([]ed25519.PublicKey, error) // nil: the advisory pack's keys
	Demo  bool
	Off   string // why the page cannot load packs ("" = it can)

	mu    sync.Mutex
	at    time.Time
	state *iopState
	ver   string
}

// iopState is what the store keeps.
type iopState struct {
	Pack     *interop.Pack        `json:"pack,omitempty"`
	LoadedAt time.Time            `json:"loaded_at"`
	LoadedBy string               `json:"loaded_by"`
	Drafts   map[string]*iopDraft `json:"drafts"` // "doc:<id>" (model) or "file:<name>" (an unsigned import)
}

// iopDraft is rows waiting for an admin: drafted by the model from a text
// doc of the pack, or read from a file an admin imported without a
// signature. Only an "active" draft's rows are matched.
type iopDraft struct {
	Key      string             `json:"key"`
	Kind     string             `json:"kind"` // doc | file
	Name     string             `json:"name"` // doc id or file name
	Format   string             `json:"format,omitempty"`
	Applies  bool               `json:"applies"`
	Rows     []interop.DraftRow `json:"rows"`
	Problems []string           `json:"problems,omitempty"` // file rows left out
	Ignored  []string           `json:"ignored,omitempty"`  // file columns not used
	Status   string             `json:"status"`             // draft | active | rejected
	By       string             `json:"by"`
	At       time.Time          `json:"at"`
	Model    string             `json:"model,omitempty"`
}

const (
	maxIopStateBytes  = 900 << 10 // under a ConfigMap's 1 MiB
	maxIopImportBytes = 8 << 20
)

func (s *Server) interopConf() *InteropConf {
	if s.Interop != nil {
		return s.Interop
	}
	s.iopMu.Lock()
	defer s.iopMu.Unlock()
	var c config.Interop
	demo := false
	if s.Settings != nil && s.Settings.Demo {
		demo = true
	} else if s.Settings != nil && s.Settings.Base != nil {
		if b, err := s.Settings.Base(); err == nil {
			c, demo = b.API.Interop, b.API.Advisories.Demo
		}
	}
	c = c.WithDefaults()
	if s.iopAuto == nil || c != s.iopFrom || demo != s.iopDemo {
		s.iopAuto, s.iopFrom, s.iopDemo = NewInteropConf(c, demo), c, demo
	}
	return s.iopAuto
}

// NewInteropConf builds the store from config (demo: the sample pack in memory).
func NewInteropConf(c config.Interop, demo bool) *InteropConf {
	c = c.WithDefaults()
	if demo {
		return demoInteropConf()
	}
	ic := &InteropConf{}
	if c.ConfigMap != "" {
		cm, err := InClusterConfigMap(c.Namespace, c.ConfigMap, "interop.json")
		if err != nil {
			ic.Off = err.Error()
			ic.Store = &MemStore{}
			return ic
		}
		ic.Store = cm
	} else {
		ic.Store = &FileStore{Path: c.File}
	}
	return ic
}

// demoInteropConf: the sample pack signed by a key made up at start, and
// one model draft waiting for review (the demo has no model).
func demoInteropConf() *InteropConf {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	ic := &InteropConf{Demo: true, Store: &MemStore{}, Keys: func() ([]ed25519.PublicKey, error) { return []ed25519.PublicKey{pub}, nil }}
	files := interop.SampleFiles()
	if err := interop.SignFiles(files, advisory.Manifest{Name: "Interop lists (sample)", Version: "2026-12-01", BuiltBy: "demo"}, priv); err != nil {
		ic.Off = err.Error()
		return ic
	}
	pk, err := interop.FromFiles(files, []ed25519.PublicKey{pub})
	if err != nil {
		ic.Off = err.Error()
		return ic
	}
	st := &iopState{Pack: pk, LoadedAt: time.Now().Add(-30 * time.Hour).UTC(), LoadedBy: "gilad", Drafts: map[string]*iopDraft{}}
	for _, d := range pk.Docs {
		rng := func(from, to, prefix string) []any {
			return []any{map[string]any{"from": from, "to": to, "below": "", "prefix": prefix}}
		}
		row := func(drv, fw, ev string) map[string]any {
			return map[string]any{"component": "hba", "status": "supported", "source": "cisco", "models": []any{"Cisco UCS VIC 1440"}, "driver": "nfnic",
				"driver_versions": rng(drv, drv, ""), "firmware": rng(fw, fw, ""), "esxi": rng("", "", "8.0U3"), "ucs": rng("", "", "4.3"),
				"server_models": []any{"UCSB-B200-M6"}, "os": []any{}, "title": "B200 M6, UCS 4.3, ESXi 8.0 U3", "note": "", "evidence": ev}
		}
		raw := map[string]any{"applies": true, "rows": []any{
			row("5.0.0.43", "5.2(3c)", "Cisco UCS VIC 1440   nfnic 5.0.0.43     5.2(3c)"),
			row("5.0.0.45", "5.2(3e)", "Cisco UCS VIC 1440   nfnic 5.0.0.45     5.2(3e)"),
		}}
		if applies, rows, err := interop.ParseDraft(raw, d); err == nil {
			st.Drafts["doc:"+d.ID] = &iopDraft{Key: "doc:" + d.ID, Kind: "doc", Name: d.ID, Applies: applies, Rows: rows, Status: "draft",
				By: "model", At: time.Now().Add(-29 * time.Hour).UTC(), Model: "claude (demo)"}
		}
	}
	b, _ := json.Marshal(st)
	if _, err := ic.Store.Write(context.Background(), b, hashVersion(nil)); err != nil {
		ic.Off = err.Error()
	}
	return ic
}

func (s *Server) interopKeys() ([]ed25519.PublicKey, error) {
	if ic := s.interopConf(); ic.Keys != nil {
		return ic.Keys()
	}
	return s.advisoryConf().Keys()
}

// load reads the state, at most every 30 s per pod.
func (c *InteropConf) load(ctx context.Context, fresh bool) (*iopState, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !fresh && c.state != nil && time.Since(c.at) < 30*time.Second {
		return c.state, c.ver, nil
	}
	b, ver, err := c.Store.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	st := &iopState{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, st); err != nil {
			return nil, "", fmt.Errorf("interop store: %w", err)
		}
	}
	if st.Drafts == nil {
		st.Drafts = map[string]*iopDraft{}
	}
	c.state, c.ver, c.at = st, ver, time.Now()
	return st, ver, nil
}

// save writes the state if nobody saved in between.
func (c *InteropConf) save(ctx context.Context, st *iopState, ver string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(b) > maxIopStateBytes {
		return fmt.Errorf("the interop pack and imports take %d KiB; at most %d KiB fit (a ConfigMap): keep only the site's models and releases", len(b)>>10, maxIopStateBytes>>10)
	}
	nv, err := c.Store.Write(ctx, b, ver)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.state, c.ver, c.at = st, nv, time.Now()
	c.mu.Unlock()
	return nil
}

func (st *iopState) clone() *iopState {
	ns := *st
	ns.Drafts = make(map[string]*iopDraft, len(st.Drafts))
	for k, v := range st.Drafts {
		ns.Drafts[k] = v
	}
	return &ns
}

// activeRows: the pack's rows and the rows of every confirmed draft (a row
// id already in use is left out).
func (st *iopState) activeRows() []interop.Row {
	var out []interop.Row
	seen := map[string]bool{}
	if st.Pack != nil {
		for _, r := range st.Pack.Rows {
			seen[r.ID] = true
			out = append(out, r)
		}
	}
	keys := make([]string, 0, len(st.Drafts))
	for k := range st.Drafts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		d := st.Drafts[k]
		if d.Status != "active" {
			continue
		}
		for _, dr := range d.Rows {
			if dr.Problem == "" && !seen[dr.Row.ID] {
				seen[dr.Row.ID] = true
				out = append(out, dr.Row)
			}
		}
	}
	return out
}

// iopSet is the whole estate judged: built once per snapshot and state,
// kept 5 minutes (the versions it reads refresh hourly).
type iopSet struct {
	hosts    []interop.HostResult
	mixed    []interop.MixedGroup
	coverage []iopCoverage
	errors   []string
	combos   int
	rows     []interop.Row
}

type iopHostsSet struct {
	hosts []topology.InteropHost
	ucs   map[string]topology.UCSRelease
}

type iopCoverage struct {
	Field   string // what is matched
	Known   int    // hosts (or systems) with a value
	Unknown int
	From    string // the source
}

// interopEstate judges every host. Hosts come from the topology; array and
// switch versions from the same series as the Advisories page.
func (s *Server) interopEstate(ctx context.Context, t *topology.Snapshot, st *iopState, ver string) (*iopSet, error) {
	return s.iopCache.getTTL(fmt.Sprintf("%p|%s", t, ver), 5*time.Minute, func() (*iopSet, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return s.loadInterop(ctx, t, st)
	})
}

func (s *Server) loadInterop(ctx context.Context, t *topology.Snapshot, st *iopState) (*iopSet, error) {
	// The host stacks change only with the snapshot (hourly): kept per snapshot.
	hs, err := s.iopHosts.getTTL(fmt.Sprintf("%p", t), time.Hour, func() (*iopHostsSet, error) {
		th, rel, err := t.InteropHosts(ctx)
		return &iopHostsSet{hosts: th, ucs: rel}, err
	})
	if err != nil {
		return nil, err
	}
	th, ucsRel := hs.hosts, hs.ucs
	out := &iopSet{errors: []string{}, rows: st.activeRows()}
	// Array and switch versions: the Advisories page's (sanset_powermax_array_info,
	// sanset_source_info, Harvest node_labels).
	pmax, mds, pflex := map[string]string{}, map[string]string{}, map[string]string{}
	ontap := map[string][]string{}
	if est, err := s.advEstate(ctx); err != nil {
		out.errors = append(out.errors, "array and switch versions: "+shortErr(err))
	} else {
		out.errors = append(out.errors, est.errors...)
		for _, o := range est.objects {
			switch o.Product {
			case "powermax":
				pmax[o.Name] = o.Version
			case "mds":
				mds[o.Name] = o.Version
			case "powerflex":
				pflex[o.Name] = o.Version
			case "ontap":
				if o.Version != "" && !slicesContains(ontap[o.Where], o.Version) {
					ontap[o.Where] = append(ontap[o.Where], o.Version)
				}
			}
		}
	}
	sites := t.SiteMap(ctx, topology.SiteVCenter)
	hosts := make([]interop.Host, 0, len(th))
	cov := map[string][2]int{}
	count := func(field string, known bool) {
		c := cov[field]
		if known {
			c[0]++
		} else {
			c[1]++
		}
		cov[field] = c
	}
	for _, x := range th {
		h := interop.Host{VC: x.VC, Name: x.Name, Cluster: x.Cluster, Site: sites[x.VC], ESXi: x.ESXi, UCSDomain: x.UCSDomain, UCSServer: x.UCSServer}
		model, drv, fw := false, false, false
		for _, b := range x.HBAs {
			hb := interop.HBA{WWPN: b.WWPN, Model: b.Model, Driver: b.Driver, Firmware: b.Firmware}
			if hb.Driver == "" {
				hb.Driver = x.HostDriver // the export's one host-level driver field
			}
			model, drv, fw = model || hb.Model != "", drv || hb.Driver != "", fw || hb.Firmware != ""
			h.HBAs = append(h.HBAs, hb)
		}
		count("HBA model", model)
		count("HBA driver", drv)
		count("HBA firmware", fw)
		count("ESXi build", h.ESXi != "")
		if h.UCSDomain != "" {
			r, ok := ucsRel[h.UCSDomain]
			switch {
			case ok && r.Direct:
				h.UCS = r.Version
			case ok:
				h.UCSWhy = "read through UCS Central: the version SANset has is Central's, not the domain's UCS Manager release"
			default:
				h.UCSWhy = "the UCS domain's version is not read"
			}
			count("UCS release", h.UCS != "")
			count("UCS server model", false)
		}
		for _, a := range x.PowerMax {
			h.Targets = append(h.Targets, interop.Target{Component: interop.CompPowerMax, Name: a, Version: pmax[a]})
		}
		for _, c := range x.ONTAP {
			vs := ontap[c]
			if len(vs) == 0 {
				vs = []string{""}
			}
			for _, v := range vs {
				h.Targets = append(h.Targets, interop.Target{Component: interop.CompONTAP, Name: c, Version: v})
			}
		}
		for _, p := range x.PowerFlex {
			h.Targets = append(h.Targets, interop.Target{Component: interop.CompPowerFlex, Name: p, Version: pflex[p]})
		}
		for _, sw := range x.Switches {
			h.Targets = append(h.Targets, interop.Target{Component: interop.CompMDS, Name: sw, Version: mds[sw]})
		}
		hosts = append(hosts, h)
	}
	m := interop.NewMatcher(out.rows)
	out.hosts = make([]interop.HostResult, len(hosts))
	for i, h := range hosts {
		out.hosts[i] = m.Host(h)
	}
	out.combos = m.Combos()
	out.mixed = interop.Mixed(hosts)
	// Systems the hosts use, and whether SANset has their version.
	sys := map[string]map[string]bool{}
	for _, h := range hosts {
		for _, tg := range h.Targets {
			k := interop.CompName(tg.Component) + " version"
			if sys[k] == nil {
				sys[k] = map[string]bool{}
			}
			sys[k][tg.Name] = sys[k][tg.Name] || tg.Version != ""
		}
	}
	from := map[string]string{
		"HBA model":           "kuparashit esx export (HBA details)",
		"HBA driver":          "kuparashit esx export (per HBA, else the host's hba_driver field)",
		"HBA firmware":        "kuparashit esx export (HBA details)",
		"ESXi build":          "kuparashit esx export (build field)",
		"UCS release":         "UCS Manager version, when the domain is read directly (not through UCS Central)",
		"UCS server model":    "not polled",
		"PowerMaxOS version":  "Unisphere array details (arrays these hosts use; Advisories counts every array)",
		"ONTAP version":       "Harvest node_labels (clusters these hosts use; Advisories counts nodes)",
		"PowerFlex version":   "PowerFlex gateway version (systems these hosts use; Advisories counts every system)",
		"NX-OS version":       "MDS show version (the topology's, as Switch inventory and Advisories)",
		"HBA PCI id":          "not polled",
		"Arrays and switches": "",
	}
	for _, f := range []string{"HBA model", "HBA driver", "HBA firmware", "ESXi build", "UCS release", "UCS server model"} {
		if c, ok := cov[f]; ok {
			out.coverage = append(out.coverage, iopCoverage{Field: f, Known: c[0], Unknown: c[1], From: from[f]})
		}
	}
	out.coverage = append(out.coverage, iopCoverage{Field: "HBA PCI id", Unknown: len(hosts), From: from["HBA PCI id"]})
	for _, f := range []string{"PowerMaxOS version", "ONTAP version", "PowerFlex version", "NX-OS version"} {
		if v, ok := sys[f]; ok {
			c := iopCoverage{Field: f, From: from[f]}
			for _, known := range v {
				if known {
					c.Known++
				} else {
					c.Unknown++
				}
			}
			out.coverage = append(out.coverage, c)
		}
	}
	return out, nil
}

func slicesContains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

type iopPackInfo struct {
	Name, Version, Built, BuiltBy, Notes, Signer string
	LoadedAt                                     time.Time
	LoadedBy                                     string
	Rows, Docs                                   int
	Files                                        []interop.FileInfo
	Problems                                     []string
}

// iopHostRow is one host on the page.
type iopHostRow struct {
	Host      string // vc/host
	VC        string
	Name      string
	Cluster   string
	Site      string `json:",omitempty"`
	Verdict   string
	ESXi      string
	UCSDomain string `json:",omitempty"`
	UCS       string `json:",omitempty"`
	UCSWhy    string `json:",omitempty"`
	Checks    []interop.Check
}

// iopCluster is one cluster's counts, for the grouped view.
type iopCluster struct {
	Cluster                                     string // vc/cluster ("vc/" for hosts in no cluster)
	VC                                          string
	Site                                        string `json:",omitempty"`
	Hosts, Bad, OffList, Unknown, Listed, Mixed int
}

type iopDraftView struct {
	iopDraft
	Title   string `json:"title,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
	Valid   int    `json:"valid"` // rows with no problem
}

type interopResp struct {
	Pack       *iopPackInfo
	Rows       int            // rows in use (pack and confirmed drafts)
	ByComp     map[string]int // rows in use per component
	Counts     map[string]int // hosts per verdict (after site and cluster filters)
	Total      int            // hosts in Hosts' filter
	Offset     int
	Limit      int
	Hosts      []iopHostRow
	Clusters   []iopCluster
	Mixed      []interop.MixedGroup
	Drafts     []iopDraftView
	Coverage   []iopCoverage
	Combos     int // distinct combinations judged
	CanEdit    bool
	Why        string
	Model      string
	Where      string
	Demo       bool
	Off        string `json:",omitempty"`
	Errors     []string
	At         time.Time
	ChecksLink string // the Health checks that cover the mixed part
}

func (s *Server) interopRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/interop", s.snap(s.getInterop))
	mux.HandleFunc("GET /api/interop/rows", s.getInteropRows)
	mux.HandleFunc("POST /api/interop/pack", s.postInteropPack)
	mux.HandleFunc("DELETE /api/interop/pack", s.deleteInteropPack)
	mux.HandleFunc("POST /api/interop/import", s.postInteropImport)
	mux.HandleFunc("POST /api/interop/docs/{id}/draft", s.draftInterop)
	mux.HandleFunc("PUT /api/interop/drafts/{key}", s.reviewInterop)
}

// interopFilter: what GET /api/interop and the MCP tool narrow to.
type interopFilter struct {
	site, verdict, component, cluster, q string
}

func (f interopFilter) host(h interop.HostResult) bool {
	if f.site != "" && h.Host.Site != f.site {
		return false
	}
	if f.cluster != "" && h.Host.VC+"/"+h.Host.Cluster != f.cluster {
		return false
	}
	if f.q != "" && !strings.Contains(strings.ToLower(h.Host.Key()+" "+h.Host.Cluster), strings.ToLower(f.q)) {
		return false
	}
	return true
}

func (f interopFilter) verdictOK(h interop.HostResult) bool {
	if f.component != "" {
		v := interop.VerdictNotChecked
		for _, c := range h.Checks {
			if c.Component == f.component && interop.VerdictRank(c.Verdict) < interop.VerdictRank(v) {
				v = c.Verdict
			}
		}
		return f.verdict == "" && v != interop.VerdictNotChecked || f.verdict != "" && v == f.verdict
	}
	return f.verdict == "" || h.Verdict == f.verdict
}

// interopView builds the page's answer.
func (s *Server) interopView(ctx context.Context, t *topology.Snapshot, f interopFilter, offset, limit int) (*interopResp, error) {
	ic := s.interopConf()
	out := &interopResp{ByComp: map[string]int{}, Counts: map[string]int{}, Hosts: []iopHostRow{}, Clusters: []iopCluster{}, Mixed: []interop.MixedGroup{},
		Drafts: []iopDraftView{}, Coverage: []iopCoverage{}, Errors: []string{}, Where: ic.Store.Where(), Demo: ic.Demo, Off: ic.Off,
		At: time.Now().UTC(), Offset: offset, Limit: limit, ChecksLink: "/checks?open=hba_mixed_cluster"}
	if m := s.aiModel(); m != nil {
		out.Model = m.Name()
	}
	st, ver, err := ic.load(ctx, false)
	if err != nil {
		return nil, err
	}
	set, err := s.interopEstate(ctx, t, st, ver)
	if err != nil {
		return nil, err
	}
	out.Coverage, out.Errors, out.Combos = set.coverage, append(out.Errors, set.errors...), set.combos
	out.Rows = len(set.rows)
	for _, r := range set.rows {
		out.ByComp[r.Component]++
	}
	if st.Pack != nil {
		m := st.Pack.Manifest
		out.Pack = &iopPackInfo{Name: m.Name, Version: m.Version, Built: m.Built, BuiltBy: m.BuiltBy, Notes: m.Notes, Signer: st.Pack.Signer,
			LoadedAt: st.LoadedAt, LoadedBy: st.LoadedBy, Rows: len(st.Pack.Rows), Docs: len(st.Pack.Docs), Files: st.Pack.Files, Problems: st.Pack.Problems}
	}
	// Drafts: every text doc of the pack (drafted or not), then file imports.
	if st.Pack != nil {
		for _, d := range st.Pack.Docs {
			v := iopDraftView{iopDraft: iopDraft{Key: "doc:" + d.ID, Kind: "doc", Name: d.ID, Status: "none", Rows: []interop.DraftRow{}}, Title: d.Title, Excerpt: advisory.Clip(d.Text, 600)}
			if dr := st.Drafts["doc:"+d.ID]; dr != nil {
				v.iopDraft = *dr
			}
			out.Drafts = append(out.Drafts, v)
		}
	}
	var files []string
	for k, d := range st.Drafts {
		if d.Kind == "file" {
			files = append(files, k)
		}
	}
	sort.Strings(files)
	for _, k := range files {
		out.Drafts = append(out.Drafts, iopDraftView{iopDraft: *st.Drafts[k], Title: st.Drafts[k].Name})
	}
	for i := range out.Drafts {
		for _, r := range out.Drafts[i].Rows {
			if r.Problem == "" {
				out.Drafts[i].Valid++
			}
		}
	}
	// Mixed groups per cluster, for the cluster rows.
	mixedBy := map[string]int{}
	for _, g := range set.mixed {
		if f.site != "" && g.Site != f.site {
			continue
		}
		if g.Scope == "cluster" {
			mixedBy[g.Name]++
		}
		if f.cluster == "" || g.Scope == "cluster" && g.Name == f.cluster {
			out.Mixed = append(out.Mixed, g)
		}
	}
	cl := map[string]*iopCluster{}
	var rows []iopHostRow
	for _, h := range set.hosts {
		if f.site != "" && h.Host.Site != f.site {
			continue
		}
		ck := h.Host.VC + "/" + h.Host.Cluster
		c := cl[ck]
		if c == nil {
			c = &iopCluster{Cluster: ck, VC: h.Host.VC, Site: h.Host.Site, Mixed: mixedBy[ck]}
			cl[ck] = c
		}
		c.Hosts++
		switch h.Verdict {
		case interop.VerdictBad:
			c.Bad++
		case interop.VerdictOffList:
			c.OffList++
		case interop.VerdictUnknown:
			c.Unknown++
		case interop.VerdictListed:
			c.Listed++
		}
		if !f.host(h) {
			continue
		}
		fv := f
		fv.verdict = ""
		if fv.verdictOK(h) {
			out.Counts[h.Verdict]++
		}
		if !f.verdictOK(h) {
			continue
		}
		rows = append(rows, iopHostRow{Host: h.Host.Key(), VC: h.Host.VC, Name: h.Host.Name, Cluster: h.Host.Cluster, Site: h.Host.Site,
			Verdict: h.Verdict, ESXi: h.Host.ESXi, UCSDomain: h.Host.UCSDomain, UCS: h.Host.UCS, UCSWhy: h.Host.UCSWhy, Checks: h.Checks})
	}
	for _, c := range cl {
		out.Clusters = append(out.Clusters, *c)
	}
	sort.Slice(out.Clusters, func(i, j int) bool {
		a, b := out.Clusters[i], out.Clusters[j]
		if a.Bad != b.Bad {
			return a.Bad > b.Bad
		}
		if a.OffList+a.Mixed != b.OffList+b.Mixed {
			return a.OffList+a.Mixed > b.OffList+b.Mixed
		}
		if a.Unknown != b.Unknown {
			return a.Unknown > b.Unknown
		}
		return a.Cluster < b.Cluster
	})
	// Worst first, then by name.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := interop.VerdictRank(rows[i].Verdict), interop.VerdictRank(rows[j].Verdict)
		if a != b {
			return a < b
		}
		return rows[i].Host < rows[j].Host
	})
	out.Total = len(rows)
	out.Hosts = zcut(rows, offset, limit)
	return out, nil
}

var iopVerdicts = []string{interop.VerdictBad, interop.VerdictOffList, interop.VerdictUnknown, interop.VerdictListed, interop.VerdictNotChecked}

func (s *Server) interopFilterOf(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (interopFilter, error) {
	q := r.URL.Query()
	f := interopFilter{verdict: q.Get("verdict"), component: q.Get("component"), cluster: q.Get("cluster"), q: strings.TrimSpace(q.Get("q"))}
	if f.verdict != "" && !slicesContains(iopVerdicts, f.verdict) {
		return f, httpErr{http.StatusBadRequest, fmt.Errorf("verdict is one of %s", strings.Join(iopVerdicts, ", "))}
	}
	if f.component != "" && !slicesContains(interop.Components, f.component) {
		return f, httpErr{http.StatusBadRequest, fmt.Errorf("component is one of %s", strings.Join(interop.Components, ", "))}
	}
	site, err := siteParam(w, r, t)
	f.site = site
	return f, err
}

func (s *Server) getInterop(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	f, err := s.interopFilterOf(w, r, t)
	if err != nil {
		return nil, err
	}
	offset, limit := pageParams(r)
	out, err := s.interopView(r.Context(), t, f, offset, limit)
	if err != nil {
		return nil, err
	}
	out.CanEdit, out.Why, _ = s.canEditInterop(r)
	return out, nil
}

// getInteropRows lists the rows in use (pack and confirmed drafts), paged.
func (s *Server) getInteropRows(w http.ResponseWriter, r *http.Request) {
	st, _, err := s.interopConf().load(r.Context(), false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	comp := r.URL.Query().Get("component")
	type rowView struct {
		interop.Row
		Summary string `json:"summary"`
	}
	out := []rowView{}
	for _, x := range st.activeRows() {
		sum := x.Summary()
		if comp != "" && x.Component != comp || q != "" && !strings.Contains(strings.ToLower(x.ID+" "+sum+" "+x.Title+" "+x.Note), q) {
			continue
		}
		out = append(out, rowView{Row: x, Summary: sum})
	}
	offset, limit := pageParams(r)
	writeJSON(w, map[string]any{"Total": len(out), "Rows": zcut(out, offset, limit), "Offset": offset, "Limit": limit})
}

// canEditInterop: the same people who may change Settings (admins).
func (s *Server) canEditInterop(r *http.Request) (bool, string, string) {
	if s.Settings == nil {
		return false, "The Settings screen is off here (api.settings), so nobody can load interop lists from the UI.", "anonymous"
	}
	if ic := s.interopConf(); ic.Off != "" {
		return false, ic.Off, "anonymous"
	}
	return s.canEditSettings(r)
}

// interopAnswer writes the page's answer after a change (no filters).
func (s *Server) interopAnswer(w http.ResponseWriter, r *http.Request) {
	s.iopCache.reset()
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeJSON(w, map[string]any{"OK": true})
		return
	}
	defer ref.Release()
	out, err := s.interopView(r.Context(), ref.Snap, interopFilter{}, 0, 50)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out.CanEdit, out.Why, _ = s.canEditInterop(r)
	writeJSON(w, out)
}

func (s *Server) postInteropPack(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditInterop(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/octet-stream") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send the file as application/octet-stream"))
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, advisory.MaxPackBytes))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("upload: %w", err))
		return
	}
	keys, err := s.interopKeys()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	pk, err := interop.Read(b, keys)
	if err != nil {
		slog.Warn("interop pack refused", "user", user, "err", err)
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ic := s.interopConf()
	st, ver, err := ic.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if st.Pack != nil && advisory.Compare(pk.Manifest.Version, st.Pack.Manifest.Version) < 0 && r.URL.Query().Get("older") != "1" {
		writeErr(w, http.StatusConflict, fmt.Errorf("this pack (%s) is older than the loaded one (%s)", pk.Manifest.Version, st.Pack.Manifest.Version))
		return
	}
	// File imports stay; model drafts carry over for docs still in the pack.
	ns := &iopState{Pack: pk, LoadedAt: time.Now().UTC(), LoadedBy: user, Drafts: map[string]*iopDraft{}}
	for k, d := range st.Drafts {
		if d.Kind == "file" {
			ns.Drafts[k] = d
		}
	}
	for _, d := range pk.Docs {
		if dr := st.Drafts["doc:"+d.ID]; dr != nil {
			ns.Drafts["doc:"+d.ID] = dr
		}
	}
	if err := ic.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("interop pack loaded", "user", user, "name", pk.Manifest.Name, "version", pk.Manifest.Version, "signer", pk.Signer,
		"rows", len(pk.Rows), "docs", len(pk.Docs), "problems", len(pk.Problems))
	s.interopAnswer(w, r)
}

func (s *Server) deleteInteropPack(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditInterop(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	ic := s.interopConf()
	st, ver, err := ic.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	ns := &iopState{Drafts: map[string]*iopDraft{}}
	for k, d := range st.Drafts {
		if d.Kind == "file" {
			ns.Drafts[k] = d // imports are removed one by one (Reset)
		}
	}
	if err := ic.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("interop pack removed", "user", user)
	s.interopAnswer(w, r)
}

var reSafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// postInteropImport reads one unsigned file (our CSV or JSON, or a Broadcom
// Compatibility Guide export) into a draft: its rows are matched only after
// an admin confirms them.
func (s *Server) postInteropImport(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditInterop(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/octet-stream") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send the file as application/octet-stream"))
		return
	}
	name := reSafeName.ReplaceAllString(path.Base(strings.ReplaceAll(r.URL.Query().Get("name"), "\\", "/")), "_")
	if name == "" || name == "." || name == "/" {
		name = "import.csv"
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIopImportBytes))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("upload: %w", err))
		return
	}
	if len(b) > 2 && (b[0] == 0x1f && b[1] == 0x8b || b[0] == 'P' && b[1] == 'K') {
		writeErr(w, http.StatusBadRequest, errors.New("this is an archive: load a signed interop pack with Load a pack"))
		return
	}
	res, err := interop.Import(name, b)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(res.Rows) == 0 {
		msg := "no usable row in " + name
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0]
		}
		writeErr(w, http.StatusBadRequest, errors.New(msg))
		return
	}
	ic := s.interopConf()
	st, ver, err := ic.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	d := &iopDraft{Key: "file:" + name, Kind: "file", Name: name, Format: res.Format, Applies: true, Status: "draft", By: user, At: time.Now().UTC(),
		Ignored: res.Ignored}
	if len(res.Problems) > interop.MaxProblems {
		res.Problems = append(res.Problems[:interop.MaxProblems], fmt.Sprintf("and %d more", len(res.Problems)-interop.MaxProblems))
	}
	d.Problems = res.Problems
	for _, x := range res.Rows {
		d.Rows = append(d.Rows, interop.DraftRow{Row: x})
	}
	ns := st.clone()
	ns.Drafts[d.Key] = d
	if err := ic.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("interop file imported", "user", user, "file", name, "format", res.Format, "rows", len(res.Rows), "problems", len(res.Problems))
	s.interopAnswer(w, r)
}

// interopDraftTool is the forced tool the model fills from a matrix's text.
var interopDraftTool = Tool{Name: "interop_rows", Description: "The compatibility matrix as rows SANset can match.", Schema: interop.DraftSchema()}

// draftInterop asks the model to draft rows from one text doc of the pack.
func (s *Server) draftInterop(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditInterop(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	asst := s.assistant()
	if asst == nil || asst.Model == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no model is set (api.ai): import the rows as CSV, or write them in the pack as JSON"))
		return
	}
	ic := s.interopConf()
	st, _, err := ic.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	doc, ok := st.doc(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such doc in the loaded interop pack"))
		return
	}
	if !asst.acquire() {
		writeErr(w, http.StatusTooManyRequests, errBusy)
		return
	}
	defer asst.release()
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	prompt := fmt.Sprintf("Matrix %s: %s\nVendor: %s\n\n%s", doc.ID, doc.Title, doc.Vendor, doc.Text)
	raw, err := asst.Model.Extract(ctx, interop.DraftSystem, prompt, interopDraftTool)
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("model: %s", shortErr(err)))
		return
	}
	applies, rows, err := interop.ParseDraft(raw, doc)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	st, ver, err := ic.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	key := "doc:" + doc.ID
	if old := st.Drafts[key]; old != nil && old.Status == "active" {
		writeErr(w, http.StatusConflict, errors.New("this doc's rows are already confirmed; reset them first"))
		return
	}
	ns := st.clone()
	ns.Drafts[key] = &iopDraft{Key: key, Kind: "doc", Name: doc.ID, Applies: applies, Rows: rows, Status: "draft", By: user, At: time.Now().UTC(), Model: asst.Model.Name()}
	if err := ic.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("interop draft", "user", user, "doc", doc.ID, "rows", len(rows))
	s.interopAnswer(w, r)
}

func (st *iopState) doc(id string) (advisory.Doc, bool) {
	if st.Pack == nil {
		return advisory.Doc{}, false
	}
	for _, d := range st.Pack.Docs {
		if d.ID == id {
			return d, true
		}
	}
	return advisory.Doc{}, false
}

type iopReview struct {
	Action string        // confirm | reject | reset
	Rows   []interop.Row // the rows as the admin edited them (confirm); empty: the draft's own
}

// reviewInterop: an admin confirms (as is or edited), rejects or resets a
// draft. Confirmed rows must validate; rows with a problem are left out.
func (s *Server) reviewInterop(w http.ResponseWriter, r *http.Request) {
	can, why, user := s.canEditInterop(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("send JSON"))
		return
	}
	var in iopReview
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	key := r.PathValue("key")
	ic := s.interopConf()
	st, ver, err := ic.load(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	cur := st.Drafts[key]
	kind, name, _ := strings.Cut(key, ":")
	if cur == nil && kind == "doc" {
		if _, ok := st.doc(name); ok {
			cur = &iopDraft{Key: key, Kind: "doc", Name: name}
		}
	}
	if cur == nil {
		writeErr(w, http.StatusNotFound, errors.New("no such draft or import"))
		return
	}
	ns := st.clone()
	now := time.Now().UTC()
	switch in.Action {
	case "confirm":
		d := *cur
		if len(in.Rows) > 0 {
			d.Rows = nil
			for i, x := range in.Rows {
				if x.Origin == "" {
					x.Origin = cur.Kind + ":" + cur.Name
				}
				if err := x.Validate(); err != nil {
					writeErr(w, http.StatusBadRequest, fmt.Errorf("row %d: %w", i+1, err))
					return
				}
				d.Rows = append(d.Rows, interop.DraftRow{Row: x, EvidenceFound: findEvidence(cur, x.ID)})
			}
		}
		valid := 0
		for _, x := range d.Rows {
			if x.Problem == "" {
				valid++
			}
		}
		if valid == 0 {
			writeErr(w, http.StatusBadRequest, errors.New("no valid row to confirm: edit the rows first"))
			return
		}
		ids := map[string]bool{}
		if st.Pack != nil {
			for _, x := range st.Pack.Rows {
				ids[x.ID] = true
			}
		}
		for _, x := range d.Rows {
			if ids[x.Row.ID] {
				writeErr(w, http.StatusConflict, fmt.Errorf("the pack already has a row %s", x.Row.ID))
				return
			}
		}
		d.Status, d.By, d.At = "active", user, now
		ns.Drafts[key] = &d
	case "reject":
		d := *cur
		d.Status, d.By, d.At = "rejected", user, now
		ns.Drafts[key] = &d
	case "reset":
		delete(ns.Drafts, key)
	default:
		writeErr(w, http.StatusBadRequest, errors.New("action is confirm, reject or reset"))
		return
	}
	if err := ic.save(r.Context(), ns, ver); err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	slog.Info("interop review", "user", user, "draft", key, "action", in.Action)
	s.interopAnswer(w, r)
}

// findEvidence keeps a row's "quote found" mark when the admin edits it.
func findEvidence(d *iopDraft, id string) bool {
	for _, x := range d.Rows {
		if x.Row.ID == id {
			return x.EvidenceFound
		}
	}
	return false
}

// interopTool is the MCP answer: counts, the worst clusters and hosts with
// what is off, the mixed groups, and what SANset cannot see.
func (s *Server) interopTool(ctx context.Context, verdict, cluster, host, component string) (any, error) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, err
	}
	defer ref.Release()
	f := interopFilter{verdict: verdict, cluster: cluster, q: host, component: component}
	v, err := s.interopView(ctx, ref.Snap, f, 0, 30)
	if err != nil {
		return nil, err
	}
	type hostLine struct {
		Host    string
		Verdict string
		Issues  []string `json:",omitempty"`
	}
	var hosts []hostLine
	for _, h := range v.Hosts {
		if h.Verdict == interop.VerdictListed && verdict == "" && host == "" {
			continue // the healthy ones are counted, not listed
		}
		hl := hostLine{Host: h.Host, Verdict: h.Verdict}
		for _, c := range h.Checks {
			if c.Verdict == interop.VerdictListed && len(c.MaybeBad) == 0 && host == "" {
				continue
			}
			line := interop.CompName(c.Component)
			if c.Target != "" {
				line += " " + c.Target
			}
			line += ": " + c.Verdict + " (" + c.Have + ")"
			switch {
			case len(c.Rows) > 0:
				line += " rows " + strings.Join(c.Rows, ", ")
			case len(c.Missing) > 0:
				line += " not known: " + strings.Join(c.Missing, ", ")
			case len(c.Nearest) > 0:
				line += "; listed for this model: " + strings.Join(c.Nearest, "; ")
			}
			hl.Issues = append(hl.Issues, line)
		}
		hosts = append(hosts, hl)
	}
	var mixed []string
	for i, g := range v.Mixed {
		if i >= 20 {
			mixed = append(mixed, fmt.Sprintf("and %d more groups", len(v.Mixed)-20))
			break
		}
		var vals []string
		for _, x := range g.Values {
			vals = append(vals, fmt.Sprintf("%s on %d", x.Value, x.Hosts))
		}
		what := g.What
		if g.Model != "" {
			what = g.Model + " " + strings.ToLower(g.What)
		}
		mixed = append(mixed, fmt.Sprintf("%s %s: %s: %s; odd hosts: %s", g.Scope, g.Name, what, strings.Join(vals, ", "), strings.Join(g.Odd, ", ")))
	}
	var clusters []iopCluster
	for _, c := range v.Clusters {
		if c.Bad+c.OffList+c.Mixed > 0 && len(clusters) < 15 {
			clusters = append(clusters, c)
		}
	}
	pack := "none loaded (Interop page, admins): only the mixed-version part works"
	if v.Pack != nil {
		pack = v.Pack.Name + " " + v.Pack.Version
	}
	return map[string]any{"Pack": pack, "RowsInUse": v.Rows, "HostsByVerdict": v.Counts, "HostsListed": v.Total, "Hosts": hosts,
		"WorstClusters": clusters, "Mixed": mixed, "Coverage": v.Coverage, "Errors": v.Errors,
		"Note": "Verdicts: bad (a row marks it bad), off_list (no row lists it), unknown (a field the rows need is not known: never guessed), listed."}, nil
}
