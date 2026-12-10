package memory

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

// Signature is an incident's structure, compared without its text.
type Signature struct {
	// Causes are stable cause codes: "rc:director", "rc:fabric:slow-drain",
	// "off:sg", "check:<id>", "stale:unisphere", "alert:<alertname>",
	// "diag:<diagnosis case>".
	Causes []string `json:",omitempty"`
	// Kinds are the element kinds on the incident: director, port, sg,
	// array, switch, fabric, host, pfpool, aggr, ...
	Kinds []string `json:",omitempty"`
	// Objects are the elements it was about and shares (sg:arr/SG,
	// director:arr/FA-1D, array:arr, ...).
	Objects []string `json:",omitempty"`
	// Metrics are metric shapes: "<metric>:<up|down|missing>" plus one
	// "dur:<short|medium|long>" (under 30 min, under 3 h, longer).
	Metrics []string `json:",omitempty"`
	// Platforms: powermax, powerflex, netapp, fabric, vmware, openshift;
	// and array models when the caller knows them ("model:PowerMax 8000").
	Platforms []string `json:",omitempty"`
	// Hour is the local hour the incident started (0-23); -1 unknown.
	Hour int
}

func (s Signature) normalized() Signature {
	norm := func(l []string, max int) []string {
		out := slices.Clone(l)
		out = slices.DeleteFunc(out, func(x string) bool { return strings.TrimSpace(x) == "" })
		slices.Sort(out)
		out = slices.Compact(out)
		if max > 0 && len(out) > max {
			out = out[:max]
		}
		return out
	}
	s.Causes, s.Kinds, s.Objects = norm(s.Causes, 30), norm(s.Kinds, 30), norm(s.Objects, MaxObjects)
	s.Metrics, s.Platforms = norm(s.Metrics, 20), norm(s.Platforms, 10)
	if s.Hour < -1 || s.Hour > 23 {
		s.Hour = -1
	}
	return s
}

// Key is the signature's shape for grouping into runbooks: cause codes
// and the kind of the main element, without objects or time.
func (s Signature) Key() string { return strings.Join(s.Causes, "+") }

// CauseCode turns a signal into its stable cause code.
func CauseCode(sig incidents.Signal) string {
	k := sig.Key
	pre, rest, _ := strings.Cut(k, ":")
	switch pre {
	case "rc":
		kind, val, _ := strings.Cut(rest, ":")
		if kind == "fabric" { // rc:fabric:slow-drain: the cause is the group
			return "rc:fabric:" + val
		}
		return "rc:" + kind
	case "off":
		kind, _, _ := strings.Cut(rest, ":")
		return "off:" + kind
	case "check":
		id, _, _ := strings.Cut(rest, ":")
		return "check:" + id
	case "stale":
		typ, _, _ := strings.Cut(rest, "/")
		return "stale:" + typ
	case "grafana":
		if n := sig.Labels["alertname"]; n != "" {
			return "alert:" + n
		}
		return "alert:grafana"
	}
	return cmp.Or(sig.Source, "signal")
}

// metricOf is the metric a cause code moves, and how.
func metricOf(code string) string {
	switch {
	case code == "rc:director":
		return "fe_busy:up"
	case code == "rc:writepend":
		return "write_pending:up"
	case code == "rc:srdf":
		return "srdf_latency:up"
	case code == "rc:array", code == "rc:group", code == "off:sg":
		return "sg_write_latency:up"
	case code == "rc:pool", code == "off:pfvol":
		return "pf_latency:up"
	case code == "rc:aggr", code == "off:navol":
		return "na_latency:up"
	case code == "rc:fabric:slow-drain":
		return "txwait:up"
	case strings.HasPrefix(code, "rc:fabric:"):
		return "port_util:up"
	case code == "rc:host":
		return "vm_latency:up"
	case strings.HasPrefix(code, "stale:"):
		return "data:missing"
	case strings.HasPrefix(code, "diag:"):
		return metricOfCase(strings.TrimPrefix(code, "diag:"))
	}
	return ""
}

// CausesOfCase maps a VM diagnosis case (docs/diagnosis.md) to cause codes,
// so a diagnosis can be compared with incidents.
func CausesOfCase(c string) []string {
	if c == "" {
		return nil
	}
	out := []string{"diag:" + c}
	switch {
	case c == "pmax-fe-director", c == "pmax-fe-port":
		out = append(out, "rc:director")
	case strings.HasPrefix(c, "pmax-group"), c == "pmax-io-limit", c == "pmax-pool", c == "pmax-few-devices":
		out = append(out, "rc:group")
	case strings.HasPrefix(c, "pf-"):
		out = append(out, "rc:pool")
	case c == "na-aggr", c == "na-node":
		out = append(out, "rc:aggr")
	case strings.HasPrefix(c, "fab-"):
		out = append(out, "rc:fabric:busy")
	case strings.HasPrefix(c, "host-"):
		out = append(out, "rc:host")
	}
	return out
}

func metricOfCase(c string) string {
	switch {
	case strings.HasPrefix(c, "pmax-fe"):
		return "fe_busy:up"
	case strings.HasPrefix(c, "pmax-"):
		return "sg_write_latency:up"
	case strings.HasPrefix(c, "pf-"):
		return "pf_latency:up"
	case strings.HasPrefix(c, "na-"):
		return "na_latency:up"
	case strings.HasPrefix(c, "fab-"):
		return "port_util:up"
	case strings.HasPrefix(c, "host-"):
		return "vm_latency:up"
	}
	return ""
}

// platformOf is the platform an element kind belongs to.
func platformOf(kind string) string {
	switch kind {
	case "sg", "director", "array", "srdf":
		return "powermax"
	case "pfvol", "pfpool", "pfsystem":
		return "powerflex"
	case "navol", "aggr", "ontap":
		return "netapp"
	case "port", "switch", "fabric", "fi":
		return "fabric"
	case "host", "cluster", "vm", "ds", "vcenter":
		return "vmware"
	case "pv", "ocp":
		return "openshift"
	}
	return ""
}

// DurClass is "dur:short" (under 30 minutes), "dur:medium" (under 3 h) or "dur:long".
func DurClass(minutes int) string {
	switch {
	case minutes < 30:
		return "dur:short"
	case minutes < 180:
		return "dur:medium"
	}
	return "dur:long"
}

// FromIncident builds the record SANset stores when an incident closes.
// Objects are the incident element, its members' subjects and the shared
// elements up to array level (a VM or LUN alone is not kept).
func FromIncident(in *incidents.Incident, loc *time.Location) Record {
	if loc == nil {
		loc = time.Local
	}
	end := time.Now()
	if in.End != nil {
		end = *in.End
	}
	sig := Signature{Hour: in.Start.In(loc).Hour()}
	objs := map[string]bool{}
	addObj := func(el string) {
		if el == "" || strings.HasPrefix(el, "alert:") || strings.HasPrefix(el, "source:") {
			return
		}
		if l := incidents.Level(el); l < 2 || l > 4 {
			return
		}
		objs[el] = true
	}
	addObj(in.Element)
	for _, el := range in.Shared {
		addObj(el)
	}
	kinds := map[string]bool{}
	for _, m := range in.Members {
		code := CauseCode(m)
		sig.Causes = append(sig.Causes, code)
		if mt := metricOf(code); mt != "" {
			sig.Metrics = append(sig.Metrics, mt)
		}
		subj := m.Subjects
		if len(subj) == 0 {
			subj = []string{m.Element}
		}
		for _, el := range subj {
			addObj(el)
			kinds[incidents.Kind(el)] = true
		}
	}
	for el := range objs {
		kinds[incidents.Kind(el)] = true
	}
	kinds[incidents.Kind(in.Element)] = true
	for k := range kinds {
		if k == "alert" || k == "source" || k == "" {
			continue
		}
		sig.Kinds = append(sig.Kinds, k)
		if p := platformOf(k); p != "" {
			sig.Platforms = append(sig.Platforms, p)
		}
	}
	for el := range objs {
		sig.Objects = append(sig.Objects, el)
	}
	minutes := int(end.Sub(in.Start).Minutes())
	sig.Metrics = append(sig.Metrics, DurClass(minutes))
	return Record{ID: in.ID, Kind: "incident", Title: in.Name(), Element: in.Element, Severity: in.Severity,
		Start: in.Start, End: end, Minutes: minutes, Sig: sig.normalized(),
		Affected: Affected{VMs: in.Blast.VMs, Hosts: in.Blast.Hosts, PVs: in.Blast.PVs}}
}

// Weights of each feature group in the similarity.
var Weights = struct{ Cause, Kind, Object, Metric, Platform, Hour float64 }{
	Cause: 3, Kind: 1, Object: 2, Metric: 1.5, Platform: 0.5, Hour: 0.5,
}

type feature struct {
	group byte // c k o m p h
	val   string
}

func (s Signature) features() map[feature]float64 {
	f := map[feature]float64{}
	for _, v := range s.Causes {
		f[feature{'c', v}] = Weights.Cause
	}
	for _, v := range s.Kinds {
		f[feature{'k', v}] = Weights.Kind
	}
	for _, v := range s.Objects {
		f[feature{'o', v}] = Weights.Object
	}
	for _, v := range s.Metrics {
		f[feature{'m', v}] = Weights.Metric
	}
	for _, v := range s.Platforms {
		f[feature{'p', v}] = Weights.Platform
	}
	if s.Hour >= 0 {
		// Time of day in 4-hour blocks: night, early, morning, midday, afternoon, evening.
		f[feature{'h', fmt.Sprint(s.Hour / 4)}] = Weights.Hour
	}
	return f
}

// Similarity is the weighted Jaccard of two signatures: the weight of the
// features both have over the weight of the features either has (0..1).
// With subset true, a is a wide query (a VM's whole path): its objects and
// kinds count only where b has them, so a long path is not penalized.
func Similarity(a, b Signature, subset bool) float64 {
	fa, fb := a.features(), b.features()
	var inter, union float64
	for k, wa := range fa {
		wb, ok := fb[k]
		if !ok {
			if subset && (k.group == 'o' || k.group == 'k' || k.group == 'p') {
				continue
			}
			union += wa
			continue
		}
		inter += min(wa, wb)
		union += max(wa, wb)
	}
	for k, wb := range fb {
		if _, ok := fa[k]; !ok {
			union += wb
		}
	}
	if union == 0 {
		return 0
	}
	return inter / union
}

// Match is a past record and how close it is.
type Match struct {
	Record *Record
	Score  float64 // 0..1
	// Shared names what the two have in common: "same director:arr/FA-1D",
	// "cause rc:director", for the page.
	Shared []string
	// SameObject: they share an object of the query (not only a kind).
	SameObject bool
}

// MinScore is the lowest similarity shown (below it records are unrelated).
const MinScore = 0.35

// Similar ranks the records closest to q, skipping skip (the incident
// itself), best first, at most limit.
func Similar(recs []*Record, q Signature, skip string, subset bool, limit int) []Match {
	var out []Match
	for _, r := range recs {
		if r.ID == skip {
			continue
		}
		sc := Similarity(q, r.Sig, subset)
		if sc < MinScore {
			continue
		}
		m := Match{Record: r, Score: round2(sc)}
		for _, c := range r.Sig.Causes {
			if slices.Contains(q.Causes, c) {
				m.Shared = append(m.Shared, "cause "+c)
			}
		}
		for _, o := range r.Sig.Objects {
			if slices.Contains(q.Objects, o) {
				m.Shared = append(m.Shared, "same "+o)
				m.SameObject = true
			}
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Record.Start.After(out[j].Record.Start)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

// SeenBefore is the one-line summary over the matches.
type SeenBefore struct {
	Times int    // matches
	On    string // the most specific object most of them share with the query, "" when none
	OnN   int    // matches on On
	Fix   string // the most common confirmed fix (as one engineer wrote it)
	FixN  int
	Last  *Record // the newest match
	// LastFixed is the newest confirmed match with a fix.
	LastFixed *Record `json:",omitempty"`
	Text      string  // "Seen before: 3 times on director:arr/FA-1D, fixed by ... (2026-11-02, INC-...)"
}

// kindWords name an element kind the way an engineer says it ("this FI", not "this fi").
var kindWords = map[string]string{
	"sg": "storage group", "fi": "FI", "pfpool": "pool", "pfvol": "volume", "navol": "volume", "aggr": "aggregate",
	"pfsystem": "PowerFlex system", "ontap": "cluster", "ocp": "cluster", "wwpn": "WWPN", "ds": "datastore", "pv": "volume",
	"srdf": "SRDF group", "lun": "LUN", "vm": "VM",
}

func kindWord(elem string) string {
	k := incidents.Kind(elem)
	if w, ok := kindWords[k]; ok {
		return w
	}
	return k
}

// Summarize writes "Seen before" from matches (nil when none).
func Summarize(ms []Match, q Signature) *SeenBefore {
	if len(ms) == 0 {
		return nil
	}
	sb := &SeenBefore{Times: len(ms)}
	on := map[string]int{}
	fixes := map[string]int{}
	fixText := map[string]string{}
	for _, m := range ms {
		r := m.Record
		if sb.Last == nil || r.Start.After(sb.Last.Start) {
			sb.Last = r
		}
		for _, o := range r.Sig.Objects {
			if slices.Contains(q.Objects, o) {
				on[o]++
			}
		}
		if r.Fix != "" && r.Confirmed != ConfirmNo {
			k := normFix(r.Fix)
			fixes[k]++
			if _, ok := fixText[k]; !ok {
				fixText[k] = r.Fix
			}
			if sb.LastFixed == nil || r.Start.After(sb.LastFixed.Start) {
				sb.LastFixed = r
			}
		}
	}
	// The most specific shared object (lowest level), then the most frequent.
	for o, n := range on {
		if sb.On == "" || incidents.Level(o) < incidents.Level(sb.On) ||
			incidents.Level(o) == incidents.Level(sb.On) && (n > sb.OnN || n == sb.OnN && o < sb.On) {
			sb.On, sb.OnN = o, n
		}
	}
	for k, n := range fixes {
		if n > sb.FixN || n == sb.FixN && k < normFix(sb.Fix) {
			sb.Fix, sb.FixN = fixText[k], n
		}
	}
	var b strings.Builder
	times := "once"
	if sb.Times > 1 {
		times = fmt.Sprintf("%d times", sb.Times)
	}
	fmt.Fprintf(&b, "Seen before: %s", times)
	if sb.On != "" {
		if sb.OnN == sb.Times {
			fmt.Fprintf(&b, " on this %s", kindWord(sb.On))
		} else {
			fmt.Fprintf(&b, " (%d on this %s)", sb.OnN, kindWord(sb.On))
		}
	}
	ref := sb.Last
	if sb.Fix != "" {
		fmt.Fprintf(&b, ", fixed by %s", strings.TrimRight(firstLine(sb.Fix), "."))
		ref = sb.LastFixed
	}
	fmt.Fprintf(&b, " (%s, %s)", ref.Start.Format("2006-01-02"), ref.ID)
	sb.Text = b.String()
	return sb
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len([]rune(s)) > 120 {
		s = string([]rune(s)[:120]) + "…"
	}
	return s
}

// normFix makes free-text fixes comparable: lower case, words only.
func normFix(s string) string {
	return strings.Join(fixWords(s), " ")
}

func fixWords(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	})
	out := f[:0]
	for _, w := range f {
		if !stop[w] {
			out = append(out, w)
		}
	}
	return out
}

var stop = map[string]bool{"the": true, "a": true, "an": true, "to": true, "on": true, "of": true, "and": true, "by": true, "for": true, "in": true, "it": true, "we": true, "was": true, "with": true}

// fixSimilar: two fixes say the same (word Jaccard at least 0.5).
func fixSimilar(a, b string) bool {
	wa, wb := map[string]bool{}, map[string]bool{}
	for _, w := range fixWords(a) {
		wa[w] = true
	}
	for _, w := range fixWords(b) {
		wb[w] = true
	}
	if len(wa) == 0 || len(wb) == 0 {
		return false
	}
	inter := 0
	for w := range wa {
		if wb[w] {
			inter++
		}
	}
	return float64(inter)/float64(len(wa)+len(wb)-inter) >= 0.5
}
