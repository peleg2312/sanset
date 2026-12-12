package mds

// Switch health (docs/switch-health.md): the checks Cisco TAC runs first on
// an MDS, read with plain show commands only, every few hours (default 6 h),
// in ONE NX-API call per switch. Never tac-pac or show tech: those write
// files and run for minutes.
//
// The JSON layout of most of these commands is not in Cisco's MDS NX-API
// reference and differs by release, so each parser picks rows by the keys
// they carry and records which keys it read (sanset probe prints them).
// A command a release refuses leaves only its own checks "unknown".

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// HealthCommands are read together in one call (NX-API takes at most 10).
// "show version" carries the uptime and last reset reason, so "show system
// uptime" is not needed.
var HealthCommands = []string{
	"show system resources",
	"show system internal flash",
	"show cores",
	"show cfs lock",
	"show zone status",
	"show fcns database local",
	"show flogi database",
	"show module",
	"show process creditmon credit-loss-events",
	"show version",
}

// Health is one switch's last health read.
type Health struct {
	At      time.Time
	Values  map[string]float64  // see healthKeys
	Details map[string]string   // check -> one line: core files, lock holders, versions, reset reason
	Keys    map[string][]string // command -> NX-OS keys it read (probe)
	Refused map[string]string   // command -> the switch's error
	// SmartZoning: VSAN -> smart zoning on, from "show zone status" (nil: not read).
	SmartZoning map[int]bool
}

// Check is one judged health check.
type Check struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	State  string `json:"state"` // pass | warn | fail | unknown
	Reason string `json:"reason"`
}

// HealthChecks are the checks in display order, with the value keys each needs.
var HealthChecks = []struct{ Name, Title, Command string }{
	{"cpu", "CPU", "show system resources"},
	{"memory", "Memory", "show system resources"},
	{"bootflash", "Bootflash", "show system internal flash"},
	{"cores", "Core files", "show cores"},
	{"locks", "CFS and zone locks", "show cfs lock"},
	{"fcns", "FCNS vs FLOGI", "show fcns database local"},
	{"modules", "Modules", "show module"},
	{"creditloss", "Credit loss (7 days)", "show process creditmon credit-loss-events"},
	{"uptime", "Uptime and reloads", "show version"},
}

// Limits (the usual TAC rule-of-thumb levels).
const (
	CPUWarnPct, CPUFailPct           = 70, 90
	MemWarnPct, MemFailPct           = 80, 90
	FlashWarnFreePct, FlashFailPct   = 25, 10
	CreditLossFail                   = 10 // events in 7 days
	RecentReload                     = 7 * 24 * time.Hour
	recentCore                       = 7 * 24 * time.Hour
	healthStateFail, healthStateWarn = 2, 1
)

// ParseHealth reads the answers of one health call (outs in HealthCommands order).
func ParseHealth(outs []Output, now time.Time) *Health {
	var loc *time.Location
	for _, o := range outs {
		if o.Cmd == ClockCommand && o.Err == nil {
			loc, _ = ClockZone(o.Body, now)
		}
	}
	if loc == nil {
		loc = time.Local // TZ from Helm global.timeZone: the zone the site's switches run
	}
	return ParseHealthIn(outs, now, loc)
}

// ParseHealthIn is ParseHealth with the zone the switch prints its times in.
func ParseHealthIn(outs []Output, now time.Time, loc *time.Location) *Health {
	h := &Health{At: now, Values: map[string]float64{"read_at": float64(now.Unix())}, Details: map[string]string{},
		Keys: map[string][]string{}, Refused: map[string]string{}}
	var fcns map[int]int
	var flogi map[int]int
	fcnsOK, flogiOK := false, false
	for _, o := range outs {
		if o.Err != nil {
			h.Refused[o.Cmd] = o.Err.Error()
			continue
		}
		k := &keySet{loc: loc}
		switch o.Cmd {
		case "show system resources":
			parseResources(o.Body, h, k)
		case "show system internal flash":
			parseFlash(o.Body, h, k)
		case "show cores":
			parseCores(o.Body, h, k, now)
		case "show cfs lock":
			parseCFSLock(o.Body, h, k)
		case "show zone status":
			parseZoneStatus(o.Body, h, k)
		case "show fcns database local":
			fcns, fcnsOK = parseFCNS(o.Body, k), true
		case "show flogi database":
			flogi, flogiOK = map[int]int{}, true
			for _, l := range ParseFLOGI(o.Body) {
				flogi[l.VSAN]++
			}
		case "show module":
			parseModules(o.Body, h, k)
		case "show process creditmon credit-loss-events":
			parseCreditLoss(o.Body, h, k, now)
		case "show version":
			parseUptime(o.Body, h, k, now)
		}
		if len(k.l) > 0 {
			h.Keys[o.Cmd] = k.l
		}
	}
	if fcnsOK && flogiOK {
		compareFCNS(fcns, flogi, h)
	}
	return h
}

type keySet struct {
	seen map[string]bool
	l    []string
	loc  *time.Location // the switch's clock zone; nil = UTC
}

func (k *keySet) zone() *time.Location {
	if k.loc == nil {
		return time.UTC
	}
	return k.loc
}

// when reads a switch-printed time in the switch's own zone.
func (k *keySet) when(s string) (time.Time, bool) { return parseSwitchTimeIn(s, k.loc) }

func (k *keySet) add(key string) {
	if k.seen == nil {
		k.seen = map[string]bool{}
	}
	if !k.seen[key] {
		k.seen[key] = true
		k.l = append(k.l, key)
		sort.Strings(k.l)
	}
}

// pct reads 12.5, "12.5", "12.5%".
func pct(v any) (float64, bool) {
	if f, ok := num(v); ok {
		return f, true
	}
	if s, ok := v.(string); ok {
		return dbm(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	}
	return 0, false
}

// parseResources: cpu_state_idle (or user + kernel), memory_usage_total /
// _used / _free, current_memory_status. The first (top-level) value wins
// over per-CPU rows.
func parseResources(body any, h *Health, k *keySet) {
	if txt, ok := body.(string); ok {
		parseResourcesText(txt, h, k)
		return
	}
	var idle, user, kern, mTot, mUsed, mFree = math.NaN(), math.NaN(), math.NaN(), math.NaN(), math.NaN(), math.NaN()
	status := ""
	setOnce := func(p *float64, key string, v any) {
		if f, ok := pct(v); ok && math.IsNaN(*p) {
			*p = f
			k.add(key)
		}
	}
	walk(body, nil, func(o, _ map[string]any) {
		for key, v := range o {
			sk := squash(key)
			switch {
			case strings.Contains(sk, "cpu") && strings.Contains(sk, "idle"):
				setOnce(&idle, key, v)
			case strings.Contains(sk, "cpu") && strings.Contains(sk, "user"):
				setOnce(&user, key, v)
			case strings.Contains(sk, "cpu") && strings.Contains(sk, "kernel"):
				setOnce(&kern, key, v)
			case strings.Contains(sk, "mem") && strings.Contains(sk, "status"):
				if s := str(v); s != "" && status == "" {
					status = s
					k.add(key)
				}
			case strings.Contains(sk, "mem") && strings.Contains(sk, "total"):
				setOnce(&mTot, key, v)
			case strings.Contains(sk, "mem") && strings.Contains(sk, "used"):
				setOnce(&mUsed, key, v)
			case strings.Contains(sk, "mem") && strings.Contains(sk, "free"):
				setOnce(&mFree, key, v)
			}
		}
	})
	switch {
	case !math.IsNaN(idle):
		h.Values["cpu_used_pct"] = round1(100 - idle)
	case !math.IsNaN(user) || !math.IsNaN(kern):
		h.Values["cpu_used_pct"] = round1(nz(user) + nz(kern))
	}
	if math.IsNaN(mUsed) && !math.IsNaN(mTot) && !math.IsNaN(mFree) {
		mUsed = mTot - mFree
	}
	if !math.IsNaN(mTot) && mTot > 0 && !math.IsNaN(mUsed) {
		h.Values["mem_used_pct"] = round1(100 * mUsed / mTot)
	}
	if status != "" {
		s := strings.ToLower(status)
		switch {
		case strings.Contains(s, "crit") || strings.Contains(s, "severe"):
			h.Values["mem_status"] = 2
		case strings.Contains(s, "low") || strings.Contains(s, "minor") || strings.Contains(s, "major"):
			h.Values["mem_status"] = 1
		default:
			h.Values["mem_status"] = 0
		}
	}
}

func nz(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// parseFlash: the row whose mount point or file system names bootflash, with
// df-style columns (1K-blocks, Used, Available, Use%).
func parseFlash(body any, h *Health, k *keySet) {
	if txt, ok := body.(string); ok {
		parseFlashText(txt, h, k)
		return
	}
	done := false
	walk(body, nil, func(o, _ map[string]any) {
		if done {
			return
		}
		isFlash := false
		for _, v := range o {
			if s, ok := v.(string); ok && strings.Contains(strings.ToLower(s), "bootflash") {
				isFlash = true
			}
		}
		if !isFlash {
			return
		}
		free, used, total, use := math.NaN(), math.NaN(), math.NaN(), math.NaN()
		for key, v := range o {
			sk := squash(key)
			f, ok := pct(v)
			if !ok {
				continue
			}
			switch {
			case sk == "use" || strings.Contains(sk, "pct") || strings.Contains(sk, "percent") || strings.Contains(sk, "capacity"):
				use = f
			case strings.Contains(sk, "avail") || strings.Contains(sk, "free"):
				free = f
			case strings.Contains(sk, "used"):
				used = f
			case strings.Contains(sk, "total") || strings.Contains(sk, "blocks") || strings.Contains(sk, "size"):
				total = f
			default:
				continue
			}
			k.add(key)
		}
		if math.IsNaN(total) && !math.IsNaN(free) && !math.IsNaN(used) {
			total = free + used
		}
		switch {
		case !math.IsNaN(free) && !math.IsNaN(total) && total > 0:
			h.Values["bootflash_free_pct"] = round1(100 * free / total)
		case !math.IsNaN(use):
			h.Values["bootflash_free_pct"] = round1(100 - use)
		default:
			return
		}
		if !math.IsNaN(free) {
			h.Values["bootflash_free_mb"] = math.Round(free / 1024) // df reports 1K blocks
		}
		done = true
	})
}

// parseCores: one row per core file, with a process name and usually a date.
// No rows (an empty body) means no core files.
func parseCores(body any, h *Health, k *keySet, now time.Time) {
	if txt, ok := body.(string); ok {
		parseCoresText(txt, h, k, now)
		return
	}
	type core struct {
		name string
		at   time.Time
	}
	var cores []core
	seen := map[string]bool{}
	walk(body, nil, func(o, _ map[string]any) {
		var c core
		id := ""
		for key, v := range o {
			sk := squash(key)
			switch {
			case strings.Contains(sk, "process") || strings.Contains(sk, "procname") || sk == "name":
				c.name = str(v)
				k.add(key)
			case sk == "pid" || strings.HasSuffix(sk, "pid"):
				id = str(v)
				k.add(key)
			case strings.Contains(sk, "date") || strings.Contains(sk, "time"):
				if t, ok := k.when(str(v)); ok {
					c.at = t
					k.add(key)
				}
			}
		}
		if c.name == "" && id == "" {
			return
		}
		if key := fmt.Sprint(o); !seen[key] {
			seen[key] = true
			cores = append(cores, c)
		}
	})
	h.Values["cores"] = float64(len(cores))
	recent := 0
	var names []string
	for _, c := range cores {
		if !c.at.IsZero() && now.Sub(c.at) <= recentCore {
			recent++
		}
		if len(names) < 3 {
			n := c.name
			if n == "" {
				n = "unknown process"
			}
			if !c.at.IsZero() {
				n += " " + c.at.In(k.zone()).Format("2006-01-02")
			}
			names = append(names, n)
		}
	}
	h.Values["cores_7d"] = float64(recent)
	if len(names) > 0 {
		h.Details["cores"] = strings.Join(names, ", ")
	}
}

// parseCFSLock: one row per application holding a fabric lock.
func parseCFSLock(body any, h *Health, k *keySet) {
	if txt, ok := body.(string); ok {
		parseCFSLockText(txt, h, k)
		return
	}
	var held []string
	seen := map[string]bool{}
	walk(body, nil, func(o, ctx map[string]any) {
		app := ""
		for key, v := range o {
			sk := squash(key)
			if strings.Contains(sk, "app") || strings.Contains(sk, "feature") {
				if s := str(v); s != "" {
					app = s
					k.add(key)
				}
			}
		}
		if app == "" {
			return
		}
		who, from := "", ""
		for key, v := range o {
			sk := squash(key)
			s := str(v)
			switch {
			case s == "":
			case strings.Contains(sk, "username") || sk == "user" || strings.Contains(sk, "owner"):
				who = s
				k.add(key)
			case strings.Contains(sk, "ipaddr") || sk == "ip":
				from = s
				k.add(key)
			}
		}
		if who == "" {
			who = from
		}
		if vs := str(first(o, ctx, "vsan_id", "vsan", "vsan_num")); vs != "" {
			app += " VSAN " + vs
		}
		line := app
		if who != "" {
			line += " by " + who
		}
		if !seen[line] {
			seen[line] = true
			held = append(held, line)
		}
	})
	h.Values["cfs_locks"] = float64(len(held))
	if len(held) > 0 {
		h.Details["cfs"] = strings.Join(held, ", ")
	}
}

// parseZoneStatus: one row per VSAN; a "session" (or "lock") value other
// than none means a zone change session is open and holds the fabric lock.
func parseZoneStatus(body any, h *Health, k *keySet) {
	if txt, ok := body.(string); ok {
		parseZoneStatusText(txt, h, k)
		return
	}
	var locked []string
	seen := map[string]bool{}
	walk(body, nil, func(o, ctx map[string]any) {
		vs := str(first(o, ctx, "vsan_id", "vsan", "vsan_num", "vsanid"))
		if vs == "" {
			return
		}
		for key, v := range o {
			if strings.Contains(squash(key), "smartzon") {
				if on, ok := smartOn(str(v)); ok {
					if h.SmartZoning == nil {
						h.SmartZoning = map[int]bool{}
					}
					n, _ := strconv.Atoi(vs)
					h.SmartZoning[n] = on
				}
			}
			if !zoneSessionKey(key) {
				continue
			}
			k.add(key)
			s := str(v)
			if !sessionOpen(s) {
				continue
			}
			if !seen[vs] {
				seen[vs] = true
				locked = append(locked, "VSAN "+vs+" ("+s+")")
			}
		}
	})
	h.Values["zone_locks"] = float64(len(locked))
	if len(locked) > 0 {
		h.Details["zone"] = strings.Join(locked, ", ")
	}
}

// parseFCNS counts the local name-server entries per VSAN (rows with an FCID).
func parseFCNS(body any, k *keySet) map[int]int {
	if txt, ok := body.(string); ok {
		return parseFCNSText(txt, k)
	}
	out := map[int]int{}
	seen := map[string]bool{}
	walk(body, nil, func(o, ctx map[string]any) {
		for key, v := range o {
			if !strings.Contains(squash(key), "fcid") {
				continue
			}
			k.add(key)
			vs := intOf(first(o, ctx, "vsan_id", "vsan", "vsan_num", "vsanid"))
			id := strconv.Itoa(vs) + "/" + str(v)
			if !seen[id] {
				seen[id] = true
				out[vs]++
			}
			return
		}
	})
	return out
}

// compareFCNS: every local FLOGI/FDISC login should be registered in the name
// server. A login that is not leaves its host without a path.
func compareFCNS(fcns, flogi map[int]int, h *Health) {
	nf, nl := 0, 0
	var diff []string
	vsans := map[int]bool{}
	for v, n := range fcns {
		vsans[v], nf = true, nf+n
	}
	for v, n := range flogi {
		vsans[v], nl = true, nl+n
	}
	vl := make([]int, 0, len(vsans))
	for v := range vsans {
		vl = append(vl, v)
	}
	sort.Ints(vl)
	// If the name server rows carried no VSAN, only the totals can be compared.
	perVSAN := !(len(fcns) == 1 && fcns[0] > 0)
	for _, v := range vl {
		if perVSAN && fcns[v] != flogi[v] && len(diff) < 4 {
			diff = append(diff, fmt.Sprintf("VSAN %d: %d FLOGI, %d in FCNS", v, flogi[v], fcns[v]))
		}
	}
	h.Values["fcns_local"], h.Values["flogi"] = float64(nf), float64(nl)
	mis := 0
	if nf != nl {
		mis = 1
	}
	if perVSAN && len(diff) > 0 {
		mis = 1
	}
	h.Values["fcns_mismatch"] = float64(mis)
	if mis == 1 {
		if len(diff) == 0 {
			diff = []string{fmt.Sprintf("%d FLOGI, %d in FCNS", nl, nf)}
		}
		h.Details["fcns"] = strings.Join(diff, "; ")
	}
}

// parseModules: per module its software version and status. Versions "NA"
// (fabric modules, empty slots) are ignored.
func parseModules(body any, h *Health, k *keySet) {
	if txt, ok := body.(string); ok {
		parseModuleText(txt, h, k)
		return
	}
	vers := map[string]string{} // module -> version
	var bad []string
	walk(body, nil, func(o, ctx map[string]any) {
		mod := ""
		for key, v := range o {
			sk := squash(key)
			if sk == "mod" || sk == "modinf" || sk == "modwwn" || sk == "modmac" || sk == "module" || sk == "slot" || sk == "modnum" {
				mod = str(v)
				k.add(key)
				break
			}
		}
		if mod == "" {
			return
		}
		for key, v := range o {
			sk := squash(key)
			switch {
			case sk == "sw" || strings.Contains(sk, "swver") || strings.Contains(sk, "software") || strings.Contains(sk, "firmware") || sk == "fw":
				s := str(v)
				switch strings.ToLower(s) {
				case "", "na", "n/a", "--", "-":
					continue
				}
				vers[mod] = s
				k.add(key)
			case sk == "status" || sk == "modstatus":
				s := strings.ToLower(str(v))
				k.add(key)
				if strings.Contains(s, "fail") || strings.Contains(s, "err") || strings.Contains(s, "denied") || strings.Contains(s, "unknown") {
					bad = append(bad, "module "+mod+" "+str(v))
				}
			}
		}
	})
	distinct := map[string][]string{}
	for m, v := range vers {
		distinct[v] = append(distinct[v], m)
	}
	h.Values["module_versions"] = float64(len(distinct))
	h.Values["modules_bad"] = float64(len(bad))
	var parts []string
	sort.Strings(bad)
	parts = append(parts, bad...)
	if len(distinct) > 1 {
		vl := sortedKeys(distinct)
		for _, v := range vl {
			ms := distinct[v]
			sort.Strings(ms)
			parts = append(parts, "module "+strings.Join(ms, ",")+" on "+v)
		}
	}
	if len(parts) > 0 {
		h.Details["modules"] = strings.Join(parts, "; ")
	}
}

// parseCreditLoss: one row per credit-loss event, with an interface and a time.
// A row whose time cannot be read is counted (better a false warning than a
// missed one); the probe shows which keys were read.
func parseCreditLoss(body any, h *Health, k *keySet, now time.Time) {
	if txt, ok := body.(string); ok {
		parseCreditLossText(txt, h, k, now)
		return
	}
	per := map[string]int{}
	n := 0
	seen := map[string]bool{}
	walk(body, nil, func(o, ctx map[string]any) {
		port := ""
		var at time.Time
		hasTime := false
		for key, v := range o {
			sk := squash(key)
			switch {
			case strings.Contains(sk, "interface") || strings.Contains(sk, "intf") || sk == "port" || sk == "ifname":
				if s := str(v); s != "" {
					port = s
					k.add(key)
				}
			case strings.Contains(sk, "time") || strings.Contains(sk, "date"):
				hasTime = true
				if t, ok := k.when(str(v)); ok {
					at = t
					k.add(key)
				}
			}
		}
		if port == "" || !hasTime {
			return
		}
		id := fmt.Sprint(o)
		if seen[id] {
			return
		}
		seen[id] = true
		if !at.IsZero() && now.Sub(at) > 7*24*time.Hour {
			return
		}
		n++
		per[port]++
	})
	h.Values["credit_loss_7d"] = float64(n)
	if n > 0 {
		ports := sortedKeys(per)
		sort.SliceStable(ports, func(i, j int) bool { return per[ports[i]] > per[ports[j]] })
		var parts []string
		for i, p := range ports {
			if i == 4 {
				parts = append(parts, fmt.Sprintf("+%d more", len(ports)-4))
				break
			}
			parts = append(parts, fmt.Sprintf("%s (%d)", p, per[p]))
		}
		h.Details["creditloss"] = strings.Join(parts, ", ")
	}
}

// parseUptime: kern_uptm_{days,hrs,mins,secs} (or sys_up_*), rr_reason and rr_ctime.
func parseUptime(body any, h *Health, k *keySet, now time.Time) {
	if txt, ok := body.(string); ok {
		parseVersionText(txt, h, k, now)
		return
	}
	m, ok := body.(map[string]any)
	if !ok {
		return
	}
	// One uptime per answer: a release that prints both the kernel's and
	// the system's uptime (kern_uptm_* and sys_up_*) must not add them up.
	groups := map[string]float64{}
	gkeys := map[string][]string{}
	for key, v := range m {
		sk := squash(key)
		if !strings.Contains(sk, "uptm") && !strings.Contains(sk, "uptime") && !strings.Contains(sk, "sysup") {
			continue
		}
		f, ok := num(v)
		if !ok || !finite(f) || f < 0 {
			continue
		}
		var mul float64
		var unit string
		for _, u := range []struct {
			s string
			m float64
		}{{"days", 86400}, {"hrs", 3600}, {"hours", 3600}, {"mins", 60}, {"minutes", 60}, {"secs", 1}, {"seconds", 1}} {
			if strings.HasSuffix(sk, u.s) {
				mul, unit = u.m, u.s
				break
			}
		}
		if mul == 0 {
			continue
		}
		g := strings.TrimSuffix(sk, unit)
		groups[g] += f * mul
		gkeys[g] = append(gkeys[g], key)
	}
	if len(groups) > 0 {
		gs := sortedKeys(groups)
		pick := gs[0]
		for _, g := range gs {
			if strings.Contains(g, "kern") {
				pick = g
				break
			}
		}
		h.Values["uptime_seconds"] = groups[pick]
		for _, key := range gkeys[pick] {
			k.add(key)
		}
	}
	reason := str(first(m, nil, "rr_reason", "reset_reason", "last_reset_reason"))
	if reason != "" {
		k.add("rr_reason")
		d := reason
		if t, ok := k.when(str(first(m, nil, "rr_ctime", "rr_time", "last_reset_time"))); ok {
			k.add("rr_ctime")
			d += " (" + t.In(k.zone()).Format("2006-01-02 15:04") + ")"
		}
		h.Details["uptime"] = d
	}
}

var switchTimeLayouts = []string{
	"Mon Jan 2 15:04:05 2006", "Mon Jan 2 15:04:05 MST 2006", "Mon Jan 2 15:04:05.000000 2006",
	"Jan 2 15:04:05 2006", "Jan 2 2006 15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04:05", "2006 Jan 2 15:04:05", "01/02/2006 15:04:05",
}

// parseSwitchTime reads the time formats NX-OS prints, switch-local time read as UTC.
func parseSwitchTime(s string) (time.Time, bool) { return parseSwitchTimeIn(s, nil) }

// parseSwitchTimeIn reads them as local time in loc (nil = UTC); a layout that
// carries its own offset keeps it. The result is in UTC.
func parseSwitchTimeIn(s string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.UTC
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return time.Time{}, false
	}
	for _, l := range switchTimeLayouts {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// Judge turns the values and details into pass / warn / fail with one plain
// line each. A check whose values are missing is "unknown". Pure: the API
// calls it on what VictoriaMetrics holds, the collector on what it just read.
func Judge(v map[string]float64, d map[string]string) []Check {
	out := make([]Check, 0, len(HealthChecks))
	for _, c := range HealthChecks {
		st, why := judgeOne(c.Name, v, d)
		if st == "unknown" && why == "" {
			why = "Not read: the switch did not answer " + c.Command + " in a form SANset understands (see sanset probe)."
		}
		out = append(out, Check{Name: c.Name, Title: c.Title, State: st, Reason: why})
	}
	return out
}

func judgeOne(name string, v map[string]float64, d map[string]string) (string, string) {
	has := func(k string) (float64, bool) { x, ok := v[k]; return x, ok }
	with := func(s, key string) string {
		if d[key] != "" {
			return s + ": " + d[key] + "."
		}
		return s + "."
	}
	switch name {
	case "cpu":
		x, ok := has("cpu_used_pct")
		switch {
		case !ok:
			return "unknown", ""
		case x >= CPUFailPct:
			return "fail", fmt.Sprintf("CPU %.0f%% busy: control-plane work (logins, zoning, name server) will be slow.", x)
		case x >= CPUWarnPct:
			return "warn", fmt.Sprintf("CPU %.0f%% busy, above %d%%.", x, CPUWarnPct)
		}
		return "pass", fmt.Sprintf("CPU %.0f%% busy.", x)
	case "memory":
		x, ok := has("mem_used_pct")
		st, okS := has("mem_status")
		switch {
		case !ok && !okS:
			return "unknown", ""
		case st == 2 || ok && x >= MemFailPct:
			return "fail", fmt.Sprintf("Memory %.0f%% used, the switch reports it critical: processes may restart.", x)
		case st == 1 || ok && x >= MemWarnPct:
			return "warn", fmt.Sprintf("Memory %.0f%% used, above %d%%.", x, MemWarnPct)
		}
		return "pass", fmt.Sprintf("Memory %.0f%% used.", x)
	case "bootflash":
		x, ok := has("bootflash_free_pct")
		mb := ""
		if f, ok := has("bootflash_free_mb"); ok {
			mb = fmt.Sprintf(" (%.0f MB)", f)
		}
		switch {
		case !ok:
			return "unknown", ""
		case x < FlashFailPct:
			return "fail", fmt.Sprintf("Bootflash only %.0f%% free%s: an upgrade or a core dump will not fit. Delete old images and logs.", x, mb)
		case x < FlashWarnFreePct:
			return "warn", fmt.Sprintf("Bootflash %.0f%% free%s, under %d%%: clean up before the next upgrade.", x, mb, FlashWarnFreePct)
		}
		return "pass", fmt.Sprintf("Bootflash %.0f%% free%s.", x, mb)
	case "cores":
		n, ok := has("cores")
		switch {
		case !ok:
			return "unknown", ""
		case n == 0:
			return "pass", "No core files."
		case v["cores_7d"] > 0:
			return "fail", with(plural(n, "core file")+", from the last 7 days: a process crashed. Open a TAC case with the core", "cores")
		}
		return "warn", with(plural(n, "old core file")+": a process crashed. Send to TAC if not done, then clear", "cores")
	case "locks":
		cfs, okC := has("cfs_locks")
		zone, okZ := has("zone_locks")
		switch {
		case !okC && !okZ:
			return "unknown", ""
		case zone > 0:
			return "fail", with("Zone change session open: nobody else can change zoning in that VSAN. Commit or abort it if nobody is working on it", "zone")
		case cfs > 0:
			return "warn", with("CFS lock held: changes to that feature are blocked fabric-wide until it is released", "cfs")
		}
		if !okC || !okZ {
			return "pass", "No lock held (only one of show cfs lock / show zone status answered)."
		}
		return "pass", "No CFS or zone lock held."
	case "fcns":
		nf, ok := has("fcns_local")
		nl, _ := has("flogi")
		switch {
		case !ok:
			return "unknown", ""
		case v["fcns_mismatch"] > 0:
			return "warn", with("Logins missing from the name server (or stale entries in it): a host may see fewer paths", "fcns")
		}
		return "pass", fmt.Sprintf("%.0f FLOGI logins, %.0f in the name server.", nl, nf)
	case "modules":
		n, ok := has("module_versions")
		switch {
		case !ok:
			return "unknown", ""
		case v["modules_bad"] > 0:
			return "fail", with("Module not healthy", "modules")
		case n > 1:
			return "fail", with("Modules run different software: finish or roll back the upgrade", "modules")
		case n == 0:
			return "unknown", "show module answered, but no module version was read (see sanset probe)."
		}
		return "pass", "All modules on the same software and healthy."
	case "creditloss":
		n, ok := has("credit_loss_7d")
		switch {
		case !ok:
			return "unknown", ""
		case n >= CreditLossFail:
			return "fail", with(plural(n, "credit-loss recovery")+" in 7 days: a slow-drain device or a bad link", "creditloss")
		case n > 0:
			return "warn", with(plural(n, "credit-loss recovery")+" in 7 days", "creditloss")
		}
		return "pass", "No credit loss in 7 days."
	case "uptime":
		s, ok := has("uptime_seconds")
		switch {
		case !ok:
			return "unknown", ""
		case time.Duration(s)*time.Second < RecentReload:
			return "warn", with("Reloaded "+ago(s)+" ago. Last reset", "uptime")
		}
		return "pass", "Up " + ago(s) + "."
	}
	return "unknown", ""
}

func plural(n float64, what string) string {
	if n == 1 {
		return "1 " + what
	}
	if strings.HasSuffix(what, "y") {
		return fmt.Sprintf("%.0f %sies", n, what[:len(what)-1])
	}
	return fmt.Sprintf("%.0f %ss", n, what)
}

func ago(secs float64) string {
	switch d := secs / 86400; {
	case d >= 2:
		return fmt.Sprintf("%.0f days", d)
	case secs >= 7200:
		return fmt.Sprintf("%.0f hours", secs/3600)
	}
	return fmt.Sprintf("%.0f minutes", secs/60)
}

// HealthState is the value of sanset_mds_health_check: 0 pass, 1 warn, 2 fail, -1 unknown.
func HealthState(s string) float64 {
	switch s {
	case "pass":
		return 0
	case "warn":
		return healthStateWarn
	case "fail":
		return healthStateFail
	}
	return -1
}

// HealthSamples turns a read into state series (true until the next read):
// sanset_mds_health_value{key}, sanset_mds_health_check{check} and
// sanset_mds_health_detail{check,detail} whose value is the read time, so the
// newest detail of a check wins.
func HealthSamples(sw, fabric string, h *Health) []metrics.Sample {
	base := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric)}
	with := func(n, v string) []metrics.Label { return append(append([]metrics.Label{}, base...), metrics.L(n, v)) }
	var out []metrics.Sample
	for _, k := range sortedKeys(h.Values) {
		out = append(out, metrics.NewSample("sanset_mds_health_value", h.Values[k], h.At, with("key", k)...))
	}
	for _, c := range Judge(h.Values, h.Details) {
		out = append(out, metrics.NewSample("sanset_mds_health_check", HealthState(c.State), h.At, with("check", c.Name)...))
	}
	for _, k := range sortedKeys(h.Details) {
		l := append(with("check", k), metrics.L("detail", trimDetail(h.Details[k])))
		out = append(out, metrics.NewSample("sanset_mds_health_detail", float64(h.At.Unix()), h.At, l...))
	}
	return out
}

func trimDetail(s string) string {
	if len(s) > 200 {
		return s[:197] + "..."
	}
	return s
}

// zoneSessionKey: a key that says whether a zone session (the zone lock) is
// open: "session", "session_owner", "lock_status"... Real NX-OS also prints
// the pending session database sizes ("Pending (Session) DB size", "0
// bytes") and other words that contain "lock" ("block"): those say nothing
// about a lock, and read as one they failed the check on every switch.
func zoneSessionKey(key string) bool {
	sk := squash(key)
	if !strings.Contains(sk, "session") && !(strings.Contains(sk, "lock") && !strings.Contains(sk, "block")) {
		return false
	}
	// "single_session": NX-OS 9.4 prints whether single-session zoning is
	// supported ("unsupported"), which is not a lock (site probe 2026-12-09).
	return !hasAny(sk, "size", "db", "copy", "count", "byte", "usage", "pending", "time", "date", "format", "mode", "type", "timeout", "control",
		"single", "support", "enable", "capab")
}

// sessionOpen: the value names an open session (who holds it, "cli
// [admin]", "locked", "yes"), not one of the ways NX-OS says there is none,
// and not a number or size.
func sessionOpen(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	switch s {
	case "", "none", "-", "--", "no", "false", "n/a", "na", "0", "free", "unlocked", "not locked", "no session",
		"not applicable", "disabled", "inactive", "idle", "released", "not set", "null", "nil",
		"unsupported", "not supported", "supported", "enabled", "off", "unknown":
		return false
	}
	if _, isNum := num(s); isNum {
		return false
	}
	if leadingNum.MatchString(s) && hasAny(s, "byte", "%") {
		return false
	}
	return true
}

var (
	zsVSANLine    = regexp.MustCompile(`(?i)^\s*VSAN:?\s+(\d+)`)
	zsSessionLine = regexp.MustCompile(`(?i)(?:^|\s)session\s*:\s*(.*?)\s*$`)
	// zsNextKey cuts a value where the next "key:" of the same line starts.
	zsNextKey  = regexp.MustCompile(`\s+[a-z][\w-]*:(?:\s|$)`)
	cfsAppLine = regexp.MustCompile(`(?i)^\s*Application\s*:\s*(\S+)`)
	ipv4Re     = regexp.MustCompile(`^\d{1,3}(?:\.\d{1,3}){3}$`)
)

// parseZoneStatusText reads the printed "show zone status": a "VSAN: 10
// default-zone: deny ..." line per VSAN and, under it, "session: none"
// (or "session: cli [admin]" while a zone change is open).
func parseZoneStatusText(text string, h *Health, k *keySet) {
	var locked []string
	vs, smartVS := "", "" // smartVS: the VSAN block a smart-zoning line belongs to

	for _, ln := range textLines(text) {
		if m := zsVSANLine.FindStringSubmatch(ln); m != nil {
			vs, smartVS = m[1], m[1]
		}
		if m := zsSmartLine.FindStringSubmatch(ln); m != nil && smartVS != "" {
			if on, ok := smartOn(m[1]); ok {
				if h.SmartZoning == nil {
					h.SmartZoning = map[int]bool{}
				}
				n, _ := strconv.Atoi(smartVS)
				h.SmartZoning[n] = on
			}
		}
		m := zsSessionLine.FindStringSubmatch(ln)
		if m == nil || vs == "" {
			continue
		}
		k.add("text:session")
		val := m[1]
		if loc := zsNextKey.FindStringIndex(val); loc != nil {
			val = val[:loc[0]]
		}
		if sessionOpen(val) {
			locked = append(locked, "VSAN "+vs+" ("+val+")")
		}
		vs = "" // one session line per VSAN
	}
	h.Values["zone_locks"] = float64(len(locked))
	if len(locked) > 0 {
		h.Details["zone"] = strings.Join(locked, ", ")
	}
}

// parseCFSLockText reads the printed "show cfs lock": one block per locked
// application ("Application: ntp", "Scope : Physical"), then a table of who
// holds it (switch WWN or VSAN, IP address, user name, user type).
// Nothing printed means no lock.
func parseCFSLockText(text string, h *Health, k *keySet) {
	var held []string
	app, rows := "", 0
	flush := func(line string) {
		if line != "" {
			held = append(held, line)
		}
	}
	for _, ln := range textLines(text) {
		if m := cfsAppLine.FindStringSubmatch(ln); m != nil {
			if app != "" && rows == 0 {
				flush(app)
			}
			app, rows = m[1], 0
			k.add("text:application")
			continue
		}
		f := strings.Fields(ln)
		if app == "" || len(f) < 3 || strings.HasPrefix(f[0], "-") {
			continue
		}
		line := app
		if _, err := strconv.Atoi(f[0]); err == nil {
			line += " VSAN " + f[0]
		} else if !wwnRe.MatchString(f[0]) {
			continue // the column header
		}
		for i, x := range f {
			if ipv4Re.MatchString(x) && i+1 < len(f) {
				line += " by " + f[i+1]
				break
			}
		}
		rows++
		flush(line)
	}
	if app != "" && rows == 0 {
		flush(app)
	}
	h.Values["cfs_locks"] = float64(len(held))
	if len(held) > 0 {
		h.Details["cfs"] = strings.Join(held, ", ")
	}
}
