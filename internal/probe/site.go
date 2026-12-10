package probe

// Site checks: what can only be confirmed on the real estate (versions,
// generations, limits, token expiry). Most are read from the answers the
// source's own probe cycle already got (SiteObserver); a few need one or two
// extra read-only calls (extra.go). docs/site-day.md says what to do for
// each WARN, docs/versions.md lists the supported versions.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SiteObserver collects facts from one instance's answers. Safe for
// concurrent use; fed by Observer.process.
type SiteObserver struct {
	source string

	mu        sync.Mutex
	unisphere map[string]any        // the /version answer
	mdsCmd    map[string]any        // NX-API command -> body (code 200)
	mdsRefuse map[string]string     // NX-API command -> error
	mdsSize   map[string]int        // call key -> largest answer, bytes
	handles   map[string]*handleSet // CSI driver -> handles seen
}

type handleSet struct {
	n, unmatched int
	shapes       map[string]int
}

func newSiteObserver(source string) *SiteObserver {
	return &SiteObserver{source: source, mdsCmd: map[string]any{}, mdsRefuse: map[string]string{},
		mdsSize: map[string]int{}, handles: map[string]*handleSet{}}
}

func (s *SiteObserver) observe(path string, status, size int, tree any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := status >= 200 && status <= 299
	switch s.source {
	case "unisphere":
		if ok && strings.HasSuffix(stripPath(path), "/univmax/restapi/version") {
			s.unisphere, _ = tree.(map[string]any)
		}
	case "mds":
		outs := nxapiOutputs(tree)
		var cmds []string
		for _, o := range outs {
			m, _ := o.(map[string]any)
			cmd := strings.TrimSpace(fmt.Sprint(m["input"]))
			cmds = append(cmds, cmd)
			if fmt.Sprint(m["code"]) == "200" {
				s.mdsCmd[cmd] = m["body"]
				delete(s.mdsRefuse, cmd)
			} else {
				s.mdsRefuse[cmd] = strings.TrimSpace(fmt.Sprint(m["msg"], " ", m["clierror"]))
			}
		}
		if len(cmds) > 0 {
			k := strings.Join(cmds, " ; ")
			s.mdsSize[k] = max(s.mdsSize[k], size)
		}
	case "openshift":
		if ok && strings.Contains(path, "persistentvolumes") {
			m, _ := tree.(map[string]any)
			items, _ := m["items"].([]any)
			for _, it := range items {
				pv, _ := it.(map[string]any)
				spec, _ := pv["spec"].(map[string]any)
				csi, _ := spec["csi"].(map[string]any)
				if csi == nil {
					continue
				}
				d, _ := csi["driver"].(string)
				h, _ := csi["volumeHandle"].(string)
				hs := s.handles[d]
				if hs == nil {
					hs = &handleSet{shapes: map[string]int{}}
					s.handles[d] = hs
				}
				hs.n++
				hs.shapes[HandleShape(h)]++
				if strings.Contains(d, "powermax") && !PowerMaxHandle.MatchString(h) {
					hs.unmatched++
				}
			}
		}
	}
}

func stripPath(p string) string { s, _, _ := strings.Cut(p, "?"); return s }

// PowerMaxHandle mirrors internal/sources/ocp pmaxHandle: the handles the
// collector can turn into a device NAA.
// SRDF Metro and replicated handles carry ":<remote>" parts and do map.
var PowerMaxHandle = regexp.MustCompile(`-(\d{12})(?::(\d{12}))?-([0-9A-Fa-f]{1,5})(?::([0-9A-Fa-f]{1,5})?)?$`)

// HandleShape reduces a volume handle to its form, without names: digit runs
// become 9, letter runs a, hex-looking runs h, separators stay.
// "csi-k8s-pmax-1a2b3c4d5e-000120000001-00A1F" -> "a-a9a-a-h-9-h".
func HandleShape(h string) string {
	var b strings.Builder
	parts := regexp.MustCompile(`[0-9A-Za-z]+|[^0-9A-Za-z]+`).FindAllString(h, -1)
	for _, p := range parts {
		switch {
		case !isAlnum(p[0]):
			b.WriteString(p)
		case allIn(p, "0123456789"):
			b.WriteString("9")
		case allIn(strings.ToLower(p), "0123456789abcdef") && strings.ContainsAny(p, "0123456789"):
			b.WriteString("h")
		default:
			b.WriteString(letterDigits(p))
		}
	}
	return b.String()
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func allIn(s, set string) bool {
	for _, r := range s {
		if !strings.ContainsRune(set, r) {
			return false
		}
	}
	return true
}

// letterDigits: "k8s" -> "a9a".
func letterDigits(p string) string {
	var b strings.Builder
	last := byte(0)
	for i := 0; i < len(p); i++ {
		c := byte('a')
		if p[i] >= '0' && p[i] <= '9' {
			c = '9'
		}
		if c != last {
			b.WriteByte(c)
			last = c
		}
	}
	return b.String()
}

// Checks turns what was seen into site checks.
func (s *SiteObserver) Checks() []Check {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.source {
	case "unisphere":
		if s.unisphere != nil {
			return UnisphereVersionChecks(s.unisphere)
		}
	case "mds":
		return MDSChecks(s.mdsCmd, s.mdsRefuse, s.mdsSize)
	case "openshift":
		return HandleChecks(s.handles)
	}
	return nil
}

var verNumRe = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

// ver reads the first a.b[.c] in s; ok is false without one.
func ver(s string) (a, b, c int, ok bool) {
	m := verNumRe.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, 0, false
	}
	a, _ = strconv.Atoi(m[1])
	b, _ = strconv.Atoi(m[2])
	c, _ = strconv.Atoi(m[3])
	return a, b, c, true
}

func verLess(a1, b1, c1, a2, b2, c2 int) bool {
	if a1 != a2 {
		return a1 < a2
	}
	if b1 != b2 {
		return b1 < b2
	}
	return c1 < c2
}

// UnisphereVersionChecks reads /univmax/restapi/version
// ({"version":"T10.1.0.468","api_version":"101","supported_api_versions":[...]}).
func UnisphereVersionChecks(v map[string]any) []Check {
	vs := fmt.Sprint(v["version"])
	detail := fmt.Sprintf("%s, api_version %v", vs, v["api_version"])
	if sup, ok := v["supported_api_versions"].([]any); ok {
		var l []string
		for _, x := range sup {
			l = append(l, fmt.Sprint(x))
		}
		detail += ", supported " + strings.Join(l, " ")
	}
	a, b, _, ok := ver(vs)
	switch {
	case !ok:
		return []Check{{"unisphere version", Warn, detail + ": cannot read the version"}}
	case a < 10 || a == 10 && b < 1:
		return []Check{{"unisphere version", Warn, detail + ": below 10.1, no enhanced API: SANset reads it through the classic API (slower, fewer fields)"}}
	}
	return []Check{{"unisphere version", OK, detail}}
}

// UnisphereArrayChecks reads /sloprovisioning/symmetrix/{id} answers
// (model, ucode, local): local vs remote arrays (remote ones have no
// performance data on this server).
func UnisphereArrayChecks(arrays map[string]map[string]any) []Check {
	var local, remote, rows []string
	for _, id := range sortedKeys(arrays) {
		a := arrays[id]
		rows = append(rows, fmt.Sprintf("%s %v %v", id, a["model"], a["ucode"]))
		// No "local" field (or a failed call): unknown, not remote. The
		// collector keeps such arrays too.
		if l, ok := a["local"].(bool); !ok || l {
			local = append(local, id)
		} else {
			remote = append(remote, id)
		}
	}
	out := []Check{{"arrays (model, ucode)", Info, strings.Join(rows, "; ")}}
	if len(remote) > 0 {
		out = append(out, Check{"remote arrays", Warn, strings.Join(remote, " ") +
			": not local to this Unisphere, SANset skips them here; make sure another Unisphere in the config has them as local"})
	} else {
		out = append(out, Check{"remote arrays", OK, fmt.Sprintf("none, %d local", len(local))})
	}
	return out
}

// mdsAnalyticsCapable are chassis or modules that run SAN Analytics (32G and 64G).
var (
	mdsAnalyticsRe = regexp.MustCompile(`(?i)9132T|9148T|9396T|9124V|9148V|9396V|9220i|DS-X9648-1536K9|DS-X9748-3072K9|32 ?Gbps|64 ?Gbps`)
	mds64Re        = regexp.MustCompile(`(?i)9124V|9148V|9396V|DS-X9748-3072K9|64 ?Gbps`)
	mds16Re        = regexp.MustCompile(`(?i)9148S|9250i|9396S|DS-X9448-768K9`)
)

// nxapiMaxJSON: past about 1 MB NX-API answers XML instead of JSON.
const nxapiWarnBytes = 800 << 10

// MDSChecks reads show version, show module and the analytics query from
// the answers of the probe cycle.
func MDSChecks(cmd map[string]any, refused map[string]string, size map[string]int) []Check {
	var out []Check
	chassis, version := "", ""
	if v, ok := cmd["show version"].(map[string]any); ok {
		chassis = fmt.Sprint(firstOf(v, "chassis_id"))
		version = fmt.Sprint(firstOf(v, "nxos_ver_str", "sys_ver_str", "kickstart_ver_str"))
	}
	if version != "" {
		lvl := OK
		detail := version + ", " + chassis
		if a, b, _, ok := ver(version); !ok || verLess(a, b, 0, 8, 4, 0) || verLess(9, 4, 99, a, b, 0) {
			lvl, detail = Warn, detail+": outside the tested 8.4 to 9.4"
		}
		out = append(out, Check{"nx-os version", lvl, detail})
	}
	var models []string
	collect(cmd["show module"], func(m map[string]any) {
		if x := firstOf(m, "model"); x != "" {
			models = append(models, x+" ("+firstOf(m, "modtype")+")")
		}
	})
	sort.Strings(models)
	models = compactCount(models)
	if len(models) > 0 {
		out = append(out, Check{"modules", Info, strings.Join(models, "; ")})
	}
	hw := chassis + " " + strings.Join(models, " ")
	capable := mdsAnalyticsRe.MatchString(hw)
	var analytics string
	var answered bool
	for c := range cmd {
		if strings.HasPrefix(c, "show analytics") {
			answered = true
		}
	}
	for c, e := range refused {
		if strings.HasPrefix(c, "show analytics") && !answered {
			analytics = e
		}
	}
	switch {
	case answered && analyticsNoPort(cmd):
		// Site 2026-12-10: the query answered with no row on a switch with
		// analytics configured; the collector then uses the running config.
		out = append(out, Check{"SAN Analytics", Warn, "show analytics answers, but fc-scsi.logical_port names no port " +
			"(analytics not on any port, or no SCSI traffic seen yet): the collector takes the ports from the running config " +
			"(\"analytics type fc-scsi\" lines, daily copy); check with: show running-config | include analytics"})
	case answered:
		out = append(out, Check{"SAN Analytics", OK, "show analytics answers"})
	case analytics != "" && capable:
		out = append(out, Check{"SAN Analytics", Warn, "hardware is capable but the switch refused the query (feature analytics off?): " + analytics})
	case analytics != "":
		out = append(out, Check{"SAN Analytics", Info, "refused; this hardware has no 32G/64G analytics module (no flow data from this switch)"})
	case mds16Re.MatchString(hw) && !capable:
		out = append(out, Check{"SAN Analytics", Info, "16G hardware: no SAN Analytics"})
	}
	if mds64Re.MatchString(hw) {
		lvl, d := OK, "64G hardware: RxWait counters available"
		if a, b, c, ok := ver(version); ok && verLess(a, b, c, 9, 3, 2) {
			lvl, d = Warn, "64G hardware on "+version+": RxWait needs NX-OS 9.3(2) or later"
		}
		out = append(out, Check{"64G ports", lvl, d})
	}
	var big []string
	for _, k := range sortedKeys(size) {
		if size[k] > nxapiWarnBytes {
			big = append(big, fmt.Sprintf("%s: %s", k, humanBytes(int64(size[k]))))
		}
	}
	if len(big) > 0 {
		// The switch answered: above 1 MB NX-API answers XML, which the
		// client reads too, and above 10 MB the collector asks per command
		// and in chunk mode (M5). Nothing to do; noted for the record.
		out = append(out, Check{"NX-API answer size", Info, "answered in one reply (above 1 MB NX-API answers XML, which SANset reads): " + strings.Join(big, "; ")})
	} else if len(size) > 0 {
		m := 0
		for _, v := range size {
			m = max(m, v)
		}
		out = append(out, Check{"NX-API answer size", OK, "largest " + humanBytes(int64(m))})
	}
	return out
}

// collect calls f on every ROW_* object under body.
func collect(body any, f func(map[string]any)) {
	switch b := body.(type) {
	case map[string]any:
		for k, v := range b {
			if strings.HasPrefix(k, "ROW_") {
				switch r := v.(type) {
				case map[string]any:
					f(r)
				case []any:
					for _, x := range r {
						if m, ok := x.(map[string]any); ok {
							f(m)
						}
					}
				}
			} else {
				collect(v, f)
			}
		}
	case []any:
		for _, x := range b {
			collect(x, f)
		}
	}
}

func firstOf(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil && fmt.Sprint(v) != "" {
			return strings.TrimSpace(fmt.Sprint(v))
		}
	}
	return ""
}

// compactCount turns sorted [a a b] into [a x2, b].
func compactCount(s []string) []string {
	var out []string
	for i := 0; i < len(s); {
		j := i
		for j < len(s) && s[j] == s[i] {
			j++
		}
		if j-i > 1 {
			out = append(out, fmt.Sprintf("%s x%d", s[i], j-i))
		} else {
			out = append(out, s[i])
		}
		i = j
	}
	return out
}

// HandleChecks reports CSI drivers and handle forms seen, and PowerMax
// handles the collector cannot map (e.g. SRDF/Metro handles with a remote part).
func HandleChecks(h map[string]*handleSet) []Check {
	if len(h) == 0 {
		return nil
	}
	var out []Check
	for _, d := range sortedKeys(h) {
		hs := h[d]
		shapes := sortedKeys(hs.shapes)
		sort.SliceStable(shapes, func(i, j int) bool { return hs.shapes[shapes[i]] > hs.shapes[shapes[j]] })
		var top []string
		for _, s := range shapes[:min(3, len(shapes))] {
			top = append(top, fmt.Sprintf("%s (%d)", s, hs.shapes[s]))
		}
		out = append(out, Check{"csi " + d, Info, fmt.Sprintf("%d PVs, handle forms: %s", hs.n, strings.Join(top, ", "))})
		if hs.unmatched > 0 {
			out = append(out, Check{"csi " + d + " unmapped handles", Warn,
				fmt.Sprintf("%d of %d PowerMax handles do not end in -<12-digit array>-<5 hex device> (a new driver format, or a PowerMax NFS volume): those PVs get no device", hs.unmatched, hs.n)})
		}
	}
	return out
}

// TokenChecks decodes a JWT's exp (no signature check, nothing sent) and
// warns when it ends within 30 days. A non-JWT token gives nothing.
func TokenChecks(tok string, now time.Time) []Check {
	parts := strings.Split(strings.TrimSpace(tok), ".")
	if len(parts) != 3 {
		return []Check{{"token expiry", Info, "not a JWT: cannot read its expiry"}}
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return []Check{{"token expiry", Info, "JWT payload unreadable"}}
	}
	var claims struct {
		Exp *int64 `json:"exp"`
	}
	if json.Unmarshal(b, &claims) != nil {
		return []Check{{"token expiry", Info, "JWT payload unreadable"}}
	}
	if claims.Exp == nil {
		return []Check{{"token expiry", OK, "no exp: a long-lived service account token"}}
	}
	exp := time.Unix(*claims.Exp, 0)
	left := exp.Sub(now)
	d := fmt.Sprintf("expires %s (in %d days)", exp.UTC().Format("2006-01-02"), int(left.Hours()/24))
	if left < 30*24*time.Hour {
		return []Check{{"token expiry", Warn, d + ": make a new token before then (docs/versions.md)"}}
	}
	return []Check{{"token expiry", OK, d}}
}

// ReportChecks reads checks from a finished report: versions and what the
// source's own steps and notes say.
func ReportChecks(r *Report) []Check {
	v := r.Version
	switch r.Source {
	case "powerflex":
		var out []Check
		a, b, _, ok := ver(v)
		if m := regexp.MustCompile(`R(\d+)_(\d+)`).FindStringSubmatch(v); m != nil { // "R4_5.2100.0"
			a, _ = strconv.Atoi(m[1])
			b, _ = strconv.Atoi(m[2])
			ok = true
		}
		switch {
		case v == "":
		case !ok:
			out = append(out, Check{"powerflex version", Warn, v + ": cannot read the version"})
		case a >= 6:
			out = append(out, Check{"powerflex version", Warn, v + ": newer than 5.x, not tested"})
		case a == 5:
			out = append(out, Check{"powerflex version", OK, fmt.Sprintf("%s (generation 2, %d.%d: /dtapi metrics; see the 5.x checks below)", v, a, b)})
		case verLess(a, b, 0, 3, 5, 0):
			out = append(out, Check{"powerflex version", Warn, v + ": below 3.5, not tested"})
		default:
			out = append(out, Check{"powerflex version", OK, fmt.Sprintf("%s (generation 1, %d.%d)", v, a, b)})
		}
		gen2 := strings.HasPrefix(r.Notes["generation"], "Gen2")
		stat := "bulk querySelectedStatistics"
		if gen2 {
			stat = "5.x /dtapi metrics query"
		}
		for _, s := range r.Steps {
			if s.Name == "statistics" {
				if s.Err != "" {
					out = append(out, Check{stat, Warn, "failed: " + s.Err})
				} else {
					out = append(out, Check{stat, OK, fmt.Sprintf("%d objects in %d calls", s.Objects, s.Calls)})
				}
			}
		}
		// 5.x: the units and names SANset assumes (internal/sources/powerflex/gen2.go).
		for _, k := range []string{"5.x capacity unit", "5.x volume metrics", "5.x pool activity", "5.x node disk latency", "5.x latency sample", "5.x NVMe hosts"} {
			if v, ok := r.Notes[k]; ok {
				st := OK
				if strings.HasPrefix(v, "CHECK") || strings.HasPrefix(v, "missing") {
					st = Warn
				}
				out = append(out, Check{k, st, v})
			}
		}
		return out
	case "openshift":
		if v == "" {
			return nil
		}
		_, b, _, ok := ver(v) // v1.29.5+...
		if !ok || b < 25 || b > 30 {
			return []Check{{"kubernetes version", Warn, v + ": outside the tested 1.25 to 1.30 (OpenShift 4.12 to 4.17)"}}
		}
		return []Check{{"kubernetes version", OK, v}}
	case "ucs":
		var out []Check
		if v != "" {
			a, b, _, ok := ver(v)
			lvl := OK
			if !ok || a != 2 || b > 1 {
				lvl = Warn
			}
			d := v
			if lvl == Warn {
				d += ": tested on UCS Central 2.0 and 2.1"
			}
			out = append(out, Check{"ucs version", lvl, d})
		}
		var empty []string
		for k, n := range r.Notes {
			if strings.HasPrefix(k, "domain ") && strings.HasPrefix(n, "0 vHBAs") {
				empty = append(empty, strings.TrimPrefix(k, "domain "))
			}
		}
		sort.Strings(empty)
		if len(empty) > 0 {
			out = append(out, Check{"domains with no servers", Warn, strings.Join(empty, " ") +
				": seen in Central with no vHBA; if Intersight-managed (IMM), their servers are invisible here"})
		}
		if n := r.Notes["domains"]; n != "" {
			out = append(out, Check{"domains", Info, n})
		}
		return out
	}
	return nil
}

// analyticsNoPort: the logical_port query answered and named no port.
func analyticsNoPort(cmd map[string]any) bool {
	for c, b := range cmd {
		if strings.HasPrefix(c, "show analytics") && strings.Contains(c, "fc-scsi.logical_port") {
			return !strings.Contains(fmt.Sprint(b), `"port"`)
		}
	}
	return false
}
