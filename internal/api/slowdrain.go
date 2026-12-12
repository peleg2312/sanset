package api

// Slow-drain protection coverage (docs/slow-drain-protection.md): per switch,
// what protects the fabric from a slow device (FPIN that the host acts on,
// DIRL, port-monitor portguard, slowport monitor, drop timeouts), and the
// host and array ports that stalled again and again in the last 30 days,
// marked unprotected where nothing covers them. Read from what SANset
// already has: topology (logins, hosts, VMs, HBA drivers, ESXi builds, the
// daily config copies), NX-OS versions (sanset_source_info) and two 30-day
// range reads of the MDS counters. No source is called.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

var slowDrainCfg atomic.Pointer[config.SlowDrainCfg]

func init() { SetSlowDrain(config.SlowDrainCfg{}) }

// SetSlowDrain sets the repeat-offender levels and the site's driver rows (hot reload).
func SetSlowDrain(c config.SlowDrainCfg) {
	c = c.WithDefaults()
	slowDrainCfg.Store(&c)
}

func sdCfg() config.SlowDrainCfg { return *slowDrainCfg.Load() }

// SlowDrainSwitch is one switch's protection.
type SlowDrainSwitch struct {
	Switch, Fabric, Site string
	Version              string // NX-OS
	CanFPIN, CanDIRL     string // the release: yes | no | unknown
	ReleaseNote          string `json:",omitempty"`
	ConfigDay            string // the config copy read ("" = none kept)
	FPM                  bool   // feature fpm
	Policies             []string
	Actions              []string // portguard actions of the active edge policy
	SendsFPIN, DIRL      string   // on for host ports: yes | no | unknown
	Portguard            string
	SlowportMs           int            // 0 = slowport monitor off (Cisco's default)
	CongDropMs           int            // edge congestion-drop (500 = default)
	NoCreditDropMs       int            // 0 = off (default)
	Hosts                int            // ESXi hosts logged in
	HostFPIN             map[string]int // hosts by FPIN verdict (yes, no, bug, unknown)
	VMs                  int            // VMs on those hosts
	Offenders            int
	Unprotected          int
	Fix                  []string // what would add protection, plain words
}

// SlowDrainOffender is a port that stalled again and again.
type SlowDrainOffender struct {
	Switch, Fabric, Site, Port string
	Kind                       string // host | fi | array
	Attached                   string
	Host                       string `json:",omitempty"` // vc/host when one host
	Hosts                      int    // ESXi hosts logged in on the port (several behind a UCS uplink)
	Array, ArrayPort           string `json:",omitempty"`
	Windows                    int    // slow-drain 15-minute windows, 30 days
	Days                       int    // days with a window or a credit loss
	CreditLoss                 int    // credit-loss recoveries, 30 days
	VMsOnSwitch                int    // VMs whose hosts log in on the same switch (they share its buffers)
	Score                      int    // (windows + credit losses) x VMs on the switch
	SendsFPIN, DIRL, Portguard string
	HostFPIN                   string // yes | no | bug | unknown ("" for an array port)
	HostFPINWhy                string `json:",omitempty"`
	HostFPINLink               string `json:",omitempty"`
	Coverage                   string // protected | portguard | unprotected | unknown
	How                        string
	Shared                     bool `json:",omitempty"` // several hosts share the port: DIRL and portguard hit them all
	// Drainer: behind a UCS FI uplink, the vHBA SAN Analytics points at
	// ("likely slow drainer: ...", or why it is not known; fidrain.go).
	Drainer string `json:",omitempty"`
}

// SlowDrainRule is a row of the version table, shown on the page.
type SlowDrainRule struct {
	Side, What, From, Verdict, Note, Link string
}

type slowDrainSet struct {
	switches  []SlowDrainSwitch
	offenders []SlowDrainOffender
	errors    []string
	warn      float64
	at        time.Time
}

type slowDrainResp struct {
	Switches   []SlowDrainSwitch
	Offenders  []SlowDrainOffender
	Total      int            // offenders matching the filters
	Coverage   map[string]int // offenders matching site/fabric/switch, by coverage
	Fabrics    []slowDrainFabric
	Rules      []SlowDrainRule
	MinWindows int
	MinDays    int
	TxWaitWarn float64
	Errors     []string
	At         time.Time
}

type slowDrainFabric struct {
	Fabric                           string
	Switches, WithDIRL, WithFPIN     int
	WithPortguard, NoRelease, NoCopy int
	Offenders, Unprotected           int
}

func (s *Server) slowDrain(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	if s.Metrics == nil {
		return nil, httpErr{http.StatusServiceUnavailable, errors.New("metrics store not configured")}
	}
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	// Per snapshot and hour: the 30-day reads move slowly, a failed read is retried within the hour.
	v, err := s.pageCache.get(t, "slowdrain|"+time.Now().UTC().Format("2006-01-02T15"), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return s.loadSlowDrain(ctx, t)
	})
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	f := slowDrainFilter{site: site, fabric: q.Get("fabric"), sw: q.Get("switch"), coverage: q.Get("coverage"), kind: q.Get("kind"), q: strings.ToLower(q.Get("q"))}
	return slowDrainView(v.(*slowDrainSet), f, intParam(r, "offset", 0, 1<<30), intParam(r, "limit", 50, 500)), nil
}

type slowDrainFilter struct{ site, fabric, sw, coverage, kind, q string }

func (f slowDrainFilter) place(site, fabric, sw string) bool {
	return (f.site == "" || site == f.site) && (f.fabric == "" || fabric == f.fabric) && (f.sw == "" || sw == f.sw)
}

// slowDrainView filters and pages the cached answer. Pure, for tests.
func slowDrainView(v *slowDrainSet, f slowDrainFilter, offset, limit int) *slowDrainResp {
	c := sdCfg()
	out := &slowDrainResp{Switches: []SlowDrainSwitch{}, Offenders: []SlowDrainOffender{}, Coverage: map[string]int{},
		Rules: slowDrainRules(), MinWindows: c.MinWindows, MinDays: c.MinDays, TxWaitWarn: v.warn, Errors: v.errors, At: v.at}
	fab := map[string]*slowDrainFabric{}
	for _, sw := range v.switches {
		if !f.place(sw.Site, sw.Fabric, sw.Switch) {
			continue
		}
		out.Switches = append(out.Switches, sw)
		x := fab[sw.Fabric]
		if x == nil {
			x = &slowDrainFabric{Fabric: sw.Fabric}
			fab[sw.Fabric] = x
		}
		x.Switches++
		x.Offenders += sw.Offenders
		x.Unprotected += sw.Unprotected
		if sw.DIRL == sdYes {
			x.WithDIRL++
		}
		if sw.SendsFPIN == sdYes {
			x.WithFPIN++
		}
		if sw.Portguard == sdYes {
			x.WithPortguard++
		}
		if sw.CanDIRL == sdNo {
			x.NoRelease++
		}
		if sw.ConfigDay == "" {
			x.NoCopy++
		}
	}
	for _, x := range fab {
		out.Fabrics = append(out.Fabrics, *x)
	}
	sort.Slice(out.Fabrics, func(i, j int) bool { return out.Fabrics[i].Fabric < out.Fabrics[j].Fabric })
	var rows []SlowDrainOffender
	for _, o := range v.offenders {
		if !f.place(o.Site, o.Fabric, o.Switch) {
			continue
		}
		out.Coverage[o.Coverage]++
		if f.coverage != "" && o.Coverage != f.coverage || f.kind != "" && o.Kind != f.kind {
			continue
		}
		if f.q != "" && !strings.Contains(strings.ToLower(o.Switch+" "+o.Port+" "+o.Attached+" "+o.Host+" "+o.Array), f.q) {
			continue
		}
		rows = append(rows, o)
	}
	out.Total = len(rows)
	if offset < len(rows) {
		out.Offenders = rows[offset:min(len(rows), offset+limit)]
	}
	return out
}

// slowDrainRules is the version table as the page shows it.
func slowDrainRules() []SlowDrainRule {
	out := []SlowDrainRule{
		{Side: "ESXi", What: "FPIN handling in the storage stack", From: esxiFPINFirst, Verdict: sdYes, Link: linkCiscoNfnicPathLoss,
			Note: "ESXi before 8.0 U2 ignores FPIN"},
		{Side: "ESXi", What: "StorageFPIN memory bug fixed", From: esxiFPINFixed, Verdict: sdBug, Link: linkFPINFixedU3e,
			Note: "8.0 U2 to 8.0 U3d: Broadcom and Cisco advise FPIN off (paths lost with nfnic)"},
	}
	for _, r := range sdCfg().HostFPIN {
		from := r.MinVersion
		if r.MinESXi != "" {
			from += " on ESXi " + r.MinESXi
		}
		v := sdYes
		if strings.EqualFold(r.Verdict, sdNo) {
			v = sdNo
		}
		out = append(out, SlowDrainRule{Side: "HBA driver (site row)", What: r.Driver, From: strings.TrimSpace(from), Verdict: v, Note: r.Note})
	}
	for _, r := range hostFPINTable {
		from := r.MinVersion
		if r.MinESXi != "" {
			from += " on ESXi " + r.MinESXi
		}
		out = append(out, SlowDrainRule{Side: "HBA driver", What: r.Driver, From: strings.TrimSpace(from), Verdict: r.Verdict, Note: r.Note, Link: r.Link})
	}
	out = append(out,
		SlowDrainRule{Side: "NX-OS", What: "FPIN and congestion signals (feature fpm)", From: nxosFPIN, Verdict: sdYes, Link: linkMDSCongestion,
			Note: "a preview until 9.2(1); FPIN without PLOGI from 9.4(5)"},
		SlowDrainRule{Side: "NX-OS", What: "DIRL (feature fpm, portguard DIRL)", From: nxosDIRL, Verdict: sdYes, Link: linkMDSCongestion,
			Note: "on a port with many logins (UCS uplink) it slows every host behind the port"},
		SlowDrainRule{Side: "NX-OS", What: "Congestion isolation (portguard cong-isolate)", From: "8.1(1)", Verdict: sdNo, Link: linkMDSCongestion,
			Note: "moves traffic to a slow lane on ISLs; with no ISLs it protects nothing, so it is not counted"},
		SlowDrainRule{Side: "NX-OS", What: "Slowport monitor, congestion-drop, no-credit-drop timeouts", From: "8.1(1) syntax", Verdict: sdYes, Link: linkMDSCongestion,
			Note: "slowport monitor and no-credit-drop are off by default; congestion-drop is 500 ms by default (200 ms lowest)"},
	)
	return out
}

func (s *Server) loadSlowDrain(ctx context.Context, t *topology.Snapshot) (*slowDrainSet, error) {
	out := &slowDrainSet{at: time.Now().UTC(), warn: lim().TxWaitWarn, errors: []string{}}
	switches, err := t.Switches(ctx)
	if err != nil {
		return nil, err
	}
	ports, err := t.FabricPorts(ctx)
	if err != nil {
		return nil, err
	}
	logins, err := t.SlowDrainLogins(ctx)
	if err != nil {
		return nil, err
	}
	ihosts, _, err := t.InteropHosts(ctx)
	if err != nil {
		return nil, err
	}
	cfgs, err := t.LatestConfigs(ctx)
	if err != nil {
		out.errors = append(out.errors, "config copies: "+shortErr(err))
	}
	versions := map[string]string{}
	if est, err := s.advEstate(ctx); err != nil {
		out.errors = append(out.errors, "NX-OS versions: "+shortErr(err))
	} else {
		for _, o := range est.objects {
			if o.Product == "mds" {
				versions[o.Name] = o.Version
			}
		}
	}
	hist, herrs := s.slowDrainHistory(ctx)
	out.errors = append(out.errors, herrs...)
	in := slowDrainInput{switches: switches, ports: ports, logins: logins, hosts: ihosts, configs: cfgs, versions: versions,
		hist: hist, cfg: sdCfg()}
	out.switches, out.offenders = buildSlowDrain(in)
	s.fiDrainers(ctx, t, len(out.offenders), func(i int) (string, string, bool) {
		o := out.offenders[i]
		return o.Switch, o.Port, o.Kind == "fi"
	}, func(i int, d *FIDrain) { out.offenders[i].Drainer = d.Text })
	return out, nil
}

// sdHist is one port's 30 days: slow-drain windows and credit losses per day.
type sdHist struct{ windows, loss map[int64]float64 }

// slowDrainHistory reads 30 days, one point a day: per port, the 15-minute
// windows with TxWait over the warning level on a link under the busy level
// (slow drain, not a full link), and the credit-loss recoveries.
func (s *Server) slowDrainHistory(ctx context.Context) (map[string]*sdHist, []string) {
	end := time.Now().UTC().Truncate(time.Hour)
	start := end.Add(-29 * 24 * time.Hour)
	thr := lim().TxWaitWarn / 100 * 900 / 2.5e-6 // ticks of 2.5 µs in 15 minutes
	txq := fmt.Sprintf("max by (instance, port) (count_over_time((%s >= %g and on (instance, port) avg_over_time(sanset_mds_port_utilization_ratio[15m]) < %g)[1d:15m]))",
		counterStep("sanset_mds_port_txwait_total", ""), thr, lim().PortWarn/100)
	lossq := "max by (instance, port) (sum_over_time(" + counterStep("sanset_mds_port_credit_loss_total", "") + "[1d:15m]))"
	out := map[string]*sdHist{}
	var errs []string
	for i, q := range []string{txq, lossq} {
		ser, err := s.Metrics.QueryRange(ctx, q, start, end, 24*time.Hour)
		if err != nil {
			errs = append(errs, []string{"TxWait history", "credit-loss history"}[i]+": "+shortErr(err))
			continue
		}
		for _, x := range ser {
			k := x.Labels["instance"] + "/" + x.Labels["port"]
			h := out[k]
			if h == nil {
				h = &sdHist{windows: map[int64]float64{}, loss: map[int64]float64{}}
				out[k] = h
			}
			m := h.windows
			if i == 1 {
				m = h.loss
			}
			for _, p := range x.Points {
				if p[1] > 0 && p[1] < 1e9 {
					m[int64(p[0])/86400] = max(m[int64(p[0])/86400], p[1])
				}
			}
		}
	}
	return out, errs
}

type slowDrainInput struct {
	switches []topology.Switch
	ports    []topology.FabricPort
	logins   []topology.SlowDrainLogin
	hosts    []topology.InteropHost
	configs  map[string]topology.LatestConfig
	versions map[string]string // NX-OS by switch (sanset_source_info)
	hist     map[string]*sdHist
	cfg      config.SlowDrainCfg
}

var sdVerdictRank = map[string]int{sdNo: 0, sdBug: 1, sdUnknown: 2, sdYes: 3}

// worse is the weaker of two FPIN verdicts ("" = none yet).
func worse(a, b string) string {
	if a == "" || sdVerdictRank[b] < sdVerdictRank[a] {
		return b
	}
	return a
}

// buildSlowDrain joins it all. Pure, for tests.
func buildSlowDrain(in slowDrainInput) ([]SlowDrainSwitch, []SlowDrainOffender) {
	// Each HBA's FPIN verdict, by WWPN.
	type hv struct{ verdict, why, link string }
	hba := map[string]hv{}
	for _, h := range in.hosts {
		for _, b := range h.HBAs {
			d := b.Driver
			if d == "" {
				d = h.HostDriver
			}
			v, why, link := hostFPIN(h.ESXi, d, in.cfg.HostFPIN)
			hba[strings.ToLower(b.WWPN)] = hv{v, why, link}
		}
	}
	verdictOf := func(wwpn string) hv {
		if v, ok := hba[strings.ToLower(wwpn)]; ok {
			return v
		}
		return hv{sdUnknown, "HBA not in the kuparashit export", ""}
	}
	// Per switch: hosts (worst verdict of their HBAs there) and VMs; per port: logins.
	type swAgg struct {
		hosts map[string]string
		vms   map[string]int
	}
	agg := map[string]*swAgg{}
	byPort := map[string][]topology.SlowDrainLogin{}
	for _, l := range in.logins {
		a := agg[l.Switch]
		if a == nil {
			a = &swAgg{hosts: map[string]string{}, vms: map[string]int{}}
			agg[l.Switch] = a
		}
		a.hosts[l.Host] = worse(a.hosts[l.Host], verdictOf(l.WWPN).verdict)
		a.vms[l.Host] = l.VMs
		byPort[l.Switch+"/"+l.Port] = append(byPort[l.Switch+"/"+l.Port], l)
	}
	sws := make([]SlowDrainSwitch, 0, len(in.switches))
	swIdx := map[string]int{}
	for _, sw := range in.switches {
		c, known := in.configs[sw.Name]
		p := switchProt{}
		if known {
			p = parseProtection(c.Text)
		}
		ver := in.versions[sw.Name]
		if ver == "" {
			ver = p.Version
		}
		x := SlowDrainSwitch{Switch: sw.Name, Fabric: sw.Fabric, Site: sw.Site, Version: ver, FPM: p.FPM, Policies: p.Policies, Actions: p.Actions,
			SlowportMs: p.SlowportMs, CongDropMs: p.CongDropMs, NoCreditDropMs: p.NoCreditDropMs, HostFPIN: map[string]int{}}
		if known {
			x.ConfigDay = c.Day
		}
		x.CanFPIN, x.CanDIRL, x.ReleaseNote = nxosCan(ver)
		x.SendsFPIN, x.DIRL, x.Portguard = switchSides(ver, p)
		if a := agg[sw.Name]; a != nil {
			x.Hosts = len(a.hosts)
			for _, v := range a.hosts {
				x.HostFPIN[v]++
			}
			for _, n := range a.vms {
				x.VMs += n
			}
		}
		x.Fix = switchFix(x, known)
		swIdx[sw.Name] = len(sws)
		sws = append(sws, x)
	}
	// Offenders: host, UCS uplink and array ports with repeat stalls.
	var offs []SlowDrainOffender
	for _, p := range in.ports {
		h := in.hist[p.Switch+"/"+p.Port]
		if h == nil {
			continue
		}
		kind := p.KindOf()
		if kind != "host" && kind != "fi" && kind != "array" {
			continue
		}
		days := map[int64]bool{}
		win, loss := 0, 0
		for d, n := range h.windows {
			win += int(n + 0.5)
			days[d] = true
		}
		for d, n := range h.loss {
			loss += int(n + 0.5)
			if n >= 0.5 {
				days[d] = true
			}
		}
		if win+loss < in.cfg.MinWindows || len(days) < in.cfg.MinDays {
			continue
		}
		i, ok := swIdx[p.Switch]
		if !ok {
			continue
		}
		sw := &sws[i]
		o := SlowDrainOffender{Switch: p.Switch, Fabric: p.Fabric, Site: sw.Site, Port: p.Port, Kind: kind, Attached: attachedName(p, kind),
			Array: arrayOf(p, kind), ArrayPort: arrayPortOf(p, kind), Windows: win, Days: len(days), CreditLoss: loss, VMsOnSwitch: sw.VMs,
			SendsFPIN: sw.SendsFPIN, DIRL: sw.DIRL, Portguard: sw.Portguard}
		o.Score = (win + loss) * max(1, sw.VMs)
		if kind == "array" {
			o.HostFPIN, o.HostFPINWhy = sdUnknown, "the array's FPIN handling is not read"
		} else {
			hosts := map[string]bool{}
			for _, l := range byPort[p.Switch+"/"+p.Port] {
				hosts[l.Host] = true
				v := verdictOf(l.WWPN)
				if w := worse(o.HostFPIN, v.verdict); w != o.HostFPIN {
					o.HostFPIN, o.HostFPINWhy, o.HostFPINLink = w, v.why, v.link
				}
			}
			o.Hosts = len(hosts)
			o.Shared = len(hosts) > 1
			if len(hosts) == 1 {
				for k := range hosts {
					o.Host = k
				}
			} else if p.Host != "" && len(hosts) == 0 {
				o.Host = p.Host
			}
			if o.HostFPIN == "" {
				o.HostFPIN, o.HostFPINWhy = sdUnknown, "no known ESXi HBA logged in on the port"
				if kind == "fi" {
					o.HostFPINWhy = "the hosts behind this UCS uplink are not known (no NPIV logins of ESXi HBAs on it)"
				}
			}
			if o.Shared && o.HostFPIN != sdYes {
				o.HostFPINWhy = fmt.Sprintf("%d hosts behind the port; the weakest: %s", len(hosts), o.HostFPINWhy)
			}
		}
		o.Coverage, o.How = coverage(sideCover{SwitchFPIN: o.SendsFPIN, DIRL: o.DIRL, Portguard: o.Portguard, HostFPIN: o.HostFPIN})
		if o.Shared && (o.DIRL == sdYes || o.Portguard == sdYes) {
			o.How += fmt.Sprintf("; acts on the whole port, so all %d hosts behind it", o.Hosts)
		}
		sw.Offenders++
		if o.Coverage == "unprotected" {
			sw.Unprotected++
		}
		offs = append(offs, o)
	}
	// Unprotected first, then unknown, portguard only, protected; then the score.
	rank := map[string]int{"unprotected": 0, "unknown": 1, "portguard": 2, "protected": 3}
	sort.SliceStable(offs, func(i, j int) bool {
		a, b := offs[i], offs[j]
		if rank[a.Coverage] != rank[b.Coverage] {
			return rank[a.Coverage] < rank[b.Coverage]
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.Switch+"/"+a.Port < b.Switch+"/"+b.Port
	})
	return sws, offs
}

// switchFix names what would add protection on a switch, plainly. Text for a
// person to apply in a change window: SANset changes nothing.
func switchFix(x SlowDrainSwitch, known bool) []string {
	var out []string
	if !known {
		return []string{"No config copy kept for this switch: check the daily config backup (docs/config-backup.md)."}
	}
	if x.CanDIRL == sdNo {
		out = append(out, "Upgrade NX-OS to 8.5(1) or later (9.2(1)+ for production FPIN) to get DIRL and FPIN.")
	}
	if x.CanDIRL != sdNo && x.DIRL != sdYes {
		if !x.FPM {
			out = append(out, "Turn on Fabric Performance Monitor: feature fpm.")
		}
		out = append(out, "Add a DIRL action to the active edge port-monitor policy, e.g. counter txwait ... portguard DIRL.")
	}
	if x.CanFPIN != sdNo && x.SendsFPIN != sdYes {
		out = append(out, "Add FPIN to the active edge policy (counter txwait ... portguard FPIN), once the hosts act on it.")
	}
	if x.SlowportMs == 0 {
		out = append(out, "Slowport monitor is off (the default): system timeout slowport-monitor <ms> logical-type edge.")
	}
	if x.NoCreditDropMs == 0 {
		out = append(out, "No-credit-drop is off (the default): system timeout no-credit-drop <ms> logical-type edge drops frames for a stuck device sooner.")
	}
	return out
}
