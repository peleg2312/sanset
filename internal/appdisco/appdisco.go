// Package appdisco is a PROTOTYPE (not wired into the API or UI) of fully
// automatic application discovery: it groups VMs into apps from what the
// sources already say, without agents in VMs and without a list typed by hand.
// See docs/apps-discovery.md for the findings and what must be proven on site.
//
// Signals, strongest first:
//  1. vSphere tags in an "application" category (Aria property, if collected).
//  2. Shared storage: VMs sharing an RDM device (cluster nodes: Oracle RAC,
//     SQL FCI) or a storage group that holds only their RDMs.
//  3. Names: the first meaningful token of the VM name, confirmed by storage
//     (the members sit on one storage group that mostly holds them).
//
// One-VM groups are never apps: they fold into "other".
package appdisco

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// VM is one virtual machine as the topology knows it.
type VM struct {
	Key     string            // vc/name (names repeat across vCenters)
	Name    string            // VM name
	Cluster string            // compute cluster
	Tags    map[string]string // vSphere tag category -> tag name (lower-case category)
	Disks   []string          // devices (NAA) behind the VM's datastores, home first
	RDMs    []string          // RDM devices (NAA)
}

// Options tune discovery. Zero values take the defaults.
type Options struct {
	TagCategories []string // tag categories that name an app (default: application, app, service, system)
	MinVMs        int      // smallest app (default 2: never a one-VM app)
	MaxShare      float64  // a storage group shared by more than this share of the estate is infrastructure, not an app (default 0.02)
}

// App is one discovered application.
type App struct {
	Name       string
	Source     string  // tag, shared-rdm, rdm-group, name
	Confidence float64 // 0..1
	VMs        []string
	Evidence   string
}

// Level is how the UI would show the confidence.
func (a App) Level() string {
	switch {
	case a.Confidence >= 0.8:
		return "high"
	case a.Confidence >= 0.6:
		return "medium"
	}
	return "low"
}

// Result is every app and which app each VM is in.
type Result struct {
	Apps  []App
	AppOf map[string]int // VM key -> index in Apps; absent = other
}

// Coverage counts VMs per confidence level and in "other".
func (r Result) Coverage(total int) (high, medium, low, other int) {
	for _, a := range r.Apps {
		switch a.Level() {
		case "high":
			high += len(a.VMs)
		case "medium":
			medium += len(a.VMs)
		default:
			low += len(a.VMs)
		}
	}
	return high, medium, low, total - high - medium - low
}

var defaultCats = []string{"application", "app", "service", "system", "application name"}

// Discover groups vms into apps. sgOf maps a device (NAA) to its storage
// groups (array/name); devices with none (NetApp, PowerFlex) may be absent.
func Discover(vms []VM, sgOf map[string][]string, o Options) Result {
	if len(o.TagCategories) == 0 {
		o.TagCategories = defaultCats
	}
	if o.MinVMs < 2 {
		o.MinVMs = 2
	}
	if o.MaxShare == 0 {
		o.MaxShare = 0.02
	}
	res := Result{AppOf: map[string]int{}}
	add := func(a App) {
		sort.Strings(a.VMs)
		res.Apps = append(res.Apps, a)
		for _, k := range a.VMs {
			res.AppOf[k] = len(res.Apps) - 1
		}
	}
	byKey := make(map[string]*VM, len(vms))
	for i := range vms {
		byKey[vms[i].Key] = &vms[i]
	}
	free := func(k string) bool { _, ok := res.AppOf[k]; return !ok }

	// 1. Tags.
	cats := map[string]bool{}
	for _, c := range o.TagCategories {
		cats[strings.ToLower(c)] = true
	}
	tagged := map[string][]string{}
	for _, v := range vms {
		for c, t := range v.Tags {
			if cats[strings.ToLower(c)] && strings.TrimSpace(t) != "" {
				tagged[strings.TrimSpace(t)] = append(tagged[strings.TrimSpace(t)], v.Key)
				break
			}
		}
	}
	for _, t := range sortedKeys(tagged) {
		if len(tagged[t]) >= o.MinVMs {
			add(App{Name: t, Source: "tag", Confidence: 1, VMs: tagged[t], Evidence: "vSphere tag"})
		}
	}

	// 2. Shared storage. Who uses each device, and which devices back datastores.
	users := map[string][]string{} // device -> VM keys (RDM users)
	dsDev := map[string]bool{}
	for _, v := range vms {
		for _, d := range v.RDMs {
			users[d] = append(users[d], v.Key)
		}
		for _, d := range v.Disks {
			dsDev[d] = true
		}
	}
	uf := newUF()
	for _, d := range sortedKeys(users) {
		u := users[d]
		if len(u) < 2 || len(u) > maxVMs(len(vms), o.MaxShare) {
			continue
		}
		for _, k := range u[1:] {
			uf.union(u[0], k)
		}
	}
	// A storage group that holds only RDMs (no datastore) and is used by few VMs.
	sgUsers := map[string]map[string]bool{}
	sgHasDS := map[string]bool{}
	for d, sgs := range sgOf {
		for _, sg := range sgs {
			if dsDev[d] {
				sgHasDS[sg] = true
			}
			for _, k := range users[d] {
				if sgUsers[sg] == nil {
					sgUsers[sg] = map[string]bool{}
				}
				sgUsers[sg][k] = true
			}
		}
	}
	sgJoined := map[string]bool{}
	for _, sg := range sortedKeys(sgUsers) {
		u := sortedKeys(sgUsers[sg])
		if sgHasDS[sg] || len(u) < 2 || len(u) > maxVMs(len(vms), o.MaxShare) {
			continue
		}
		for _, k := range u[1:] {
			if uf.find(k) != uf.find(u[0]) {
				sgJoined[k] = true
			}
			uf.union(u[0], k)
		}
	}
	type comp struct {
		vms           []string
		src, ev, name string
		conf          float64
	}
	byRoot := map[string][]string{}
	for _, v := range vms {
		if len(v.RDMs) > 0 && free(v.Key) && uf.has(v.Key) {
			r := uf.find(v.Key)
			byRoot[r] = append(byRoot[r], v.Key)
		}
	}
	var comps []comp
	for _, r := range sortedKeys(byRoot) {
		c := byRoot[r]
		if len(c) < o.MinVMs {
			continue
		}
		x := comp{vms: c, src: "shared-rdm", conf: 0.9, ev: "share RDM disks", name: nameOf(c, byKey, sgOf)}
		for _, k := range c {
			if sgJoined[k] {
				x.src, x.conf, x.ev = "rdm-group", 0.8, "RDMs in one storage group"
				break
			}
		}
		comps = append(comps, x)
	}

	// 3. Names. A storage group of VMs (above) joins the name its members
	// mostly carry; the name is trusted when its VMs dominate the storage
	// groups or compute clusters they sit on (a random name shared by chance
	// is a tiny share of a busy storage group).
	compOf := map[string]int{}
	for i, c := range comps {
		for _, k := range c.vms {
			compOf[k] = i
		}
	}
	used := map[int]bool{}
	homeSG := func(v *VM) string {
		if len(v.Disks) > 0 {
			if s := sgOf[v.Disks[0]]; len(s) > 0 {
				return s[0]
			}
		}
		return "" // NetApp, PowerFlex, NFS: no storage group
	}
	sgVMs, clVMs := map[string]int{}, map[string]int{}
	for i := range vms {
		sgVMs[homeSG(&vms[i])]++
		clVMs[vms[i].Cluster]++
	}
	// dominated: share of members whose place (SG or cluster) holds mostly this name.
	dominated := func(m []string, place func(*VM) string, total map[string]int) float64 {
		cnt := map[string]int{}
		for _, k := range m {
			cnt[place(byKey[k])]++
		}
		n := 0
		for p, c := range cnt {
			if p != "" && float64(c) >= 0.5*float64(total[p]) {
				n += c
			}
		}
		return float64(n) / float64(len(m))
	}
	cluster := func(v *VM) string { return v.Cluster }
	// pass groups the VMs still free by tok; with strict, only groups trusted
	// at high confidence are kept (the rest wait for the next, coarser pass).
	pass := func(tok func(string) string, strict bool) {
		tokOf := map[string]string{}
		for i, c := range comps {
			if used[i] {
				continue
			}
			cnt := map[string]int{}
			for _, k := range c.vms {
				cnt[tok(byKey[k].Name)]++
			}
			for t, n := range cnt {
				if t != "" && n*2 > len(c.vms) {
					for _, k := range c.vms {
						tokOf[k] = t
					}
				}
			}
		}
		byTok := map[string][]string{}
		for _, v := range vms {
			if !free(v.Key) {
				continue
			}
			t, ok := tokOf[v.Key]
			if !ok {
				if _, inComp := compOf[v.Key]; inComp {
					continue // a storage group with no common name stays on its own
				}
				t = tok(v.Name)
			}
			if t != "" {
				byTok[t] = append(byTok[t], v.Key)
			}
		}
		for _, t := range sortedKeys(byTok) {
			m := byTok[t]
			if len(m) < o.MinVMs {
				continue
			}
			sgD, clD := dominated(m, homeSG, sgVMs), dominated(m, cluster, clVMs)
			d, where := sgD, "storage groups"
			if clD > d {
				d, where = clD, "compute clusters"
			}
			conf, ev := 0.5, "name only"
			switch {
			case d >= 0.8:
				conf, ev = 0.85, "name; "+where+" hold mostly them"
			case d >= 0.5:
				conf, ev = 0.65, "name; half on "+where+" that hold mostly them"
			}
			if strict && conf < 0.8 {
				continue
			}
			inComps := map[int]bool{}
			for _, k := range m {
				if i, ok := compOf[k]; ok {
					inComps[i] = true
				}
			}
			if conf < 0.6 && len(inComps) > 0 { // a weak name does not swallow solid storage groups
				var rest []string
				for _, k := range m {
					if _, ok := compOf[k]; !ok {
						rest = append(rest, k)
					}
				}
				if m = rest; len(m) < o.MinVMs {
					continue
				}
			} else {
				for i := range inComps {
					used[i] = true
				}
				if len(inComps) > 0 {
					ev += fmt.Sprintf("; %d shared-disk groups", len(inComps))
					conf = max(conf, 0.8)
				}
			}
			add(App{Name: t, Source: "name", Confidence: conf, VMs: m, Evidence: ev})
		}
	}
	skip := prefixes(vms)
	pass(func(n string) string { return appToken2(n, skip) }, true)
	pass(func(n string) string { return appToken(n, skip) }, false)
	for i, c := range comps {
		if !used[i] {
			add(App{Name: c.name, Source: c.src, Confidence: c.conf, VMs: c.vms, Evidence: c.ev})
		}
	}
	return res
}

// prefixes finds words that start names of many different apps: site,
// company or team codes (tlv-sap-01, tlv-crm-01, tlv-ora-01...). A word is a
// prefix when the words after it make at least 4 groups of 2+ VMs.
func prefixes(vms []VM) map[string]bool {
	next := map[string]map[string]int{}
	for _, v := range vms {
		w := appWords(v.Name, nil)
		if len(w) < 2 {
			continue
		}
		if next[w[0]] == nil {
			next[w[0]] = map[string]int{}
		}
		next[w[0]][w[1]]++
	}
	out := map[string]bool{}
	for w, m := range next {
		n := 0
		for _, c := range m {
			if c >= 2 {
				n++
			}
		}
		if n >= 4 {
			out[w] = true
		}
	}
	return out
}

func maxVMs(total int, share float64) int { return max(8, int(float64(total)*share)) }

// Words that say where or what kind, not which app.
var noise = map[string]bool{
	// environments
	"prd": true, "prod": true, "production": true, "dev": true, "devel": true, "tst": true, "test": true,
	"qa": true, "uat": true, "stg": true, "stage": true, "staging": true, "dr": true, "pre": true, "preprod": true,
	"poc": true, "lab": true, "sandbox": true, "int": true, "p": true, "d": true, "t": true, "q": true,
	// kinds and tiers (too generic to name an app alone)
	"vm": true, "srv": true, "svr": true, "server": true, "app": true, "apps": true, "web": true, "db": true,
	"host": true, "win": true, "lnx": true, "linux": true, "rhel": true, "w": true, "l": true, "node": true,
	"new": true, "old": true, "tmp": true, "temp": true, "clone": true, "copy": true, "template": true, "tpl": true,
}

// AppToken is the first word of a VM name that could name an app: lower case,
// split on - _ . and spaces, digits stripped, environment and generic words
// dropped. "" when nothing is left (vm00042, app-0420).
func AppToken(name string) string { return appToken(name, nil) }

func appToken(name string, skip map[string]bool) string {
	if t := appWords(name, skip); len(t) > 0 {
		return t[0]
	}
	return ""
}

// AppToken2 is the first two such words ("ora-rac" from ora-rac-07), "" when
// the name has fewer.
func AppToken2(name string) string { return appToken2(name, nil) }

func appToken2(name string, skip map[string]bool) string {
	if t := appWords(name, skip); len(t) > 1 {
		return t[0] + "-" + t[1]
	}
	return ""
}

func appWords(name string, skip map[string]bool) []string {
	name = strings.ToLower(name)
	if i := strings.IndexByte(name, '.'); i > 0 { // FQDN
		name = name[:i]
	}
	var out []string
	for _, f := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == ' ' }) {
		f = strings.TrimFunc(f, unicode.IsDigit)
		if len([]rune(f)) < 2 || noise[f] || skip[f] || strings.IndexFunc(f, unicode.IsDigit) >= 0 && len(f) > 6 {
			continue
		}
		if out = append(out, f); len(out) == 2 {
			break
		}
	}
	return out
}

// nameOf names a storage-found group: the members' common token, else their
// RDM storage group without SG_/_RDM, else the first VM name.
func nameOf(keys []string, byKey map[string]*VM, sgOf map[string][]string) string {
	cnt := map[string]int{}
	for _, k := range keys {
		cnt[AppToken(byKey[k].Name)]++
	}
	for t, n := range cnt {
		if t != "" && n*2 > len(keys) {
			return t
		}
	}
	for _, d := range byKey[keys[0]].RDMs {
		if s := sgOf[d]; len(s) > 0 {
			n := s[0][strings.IndexByte(s[0], '/')+1:]
			n = strings.TrimSuffix(strings.TrimPrefix(n, "SG_"), "_RDM")
			return strings.ToLower(n)
		}
	}
	return byKey[keys[0]].Name + " cluster"
}

type uf struct{ p map[string]string }

func newUF() *uf                { return &uf{p: map[string]string{}} }
func (u *uf) has(k string) bool { _, ok := u.p[k]; return ok }
func (u *uf) find(k string) string {
	if _, ok := u.p[k]; !ok {
		u.p[k] = k
	}
	for u.p[k] != k {
		u.p[k] = u.p[u.p[k]]
		k = u.p[k]
	}
	return k
}
func (u *uf) union(a, b string) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		if ra > rb {
			ra, rb = rb, ra
		}
		u.p[rb] = ra
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
