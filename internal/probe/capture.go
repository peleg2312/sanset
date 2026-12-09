package probe

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/logx"
)

// Capture saves sanitized source answers for review off site
// (`sanset probe -capture DIR`). One Capture per run: one hash key, so a name
// hashes the same in every file.
type Capture struct {
	Dir     string
	Limit   int // bytes per file
	PerCall int // files per call kind per instance
	San     *Sanitizer

	mu    sync.Mutex
	index map[string][]string // instance dir -> index.tsv lines
	files int

	// Answers are parsed and sanitized off the calling goroutine, so the
	// probe's timings stay those of the source. Drain waits for them.
	once    sync.Once
	jobs    chan job
	pending sync.WaitGroup
}

type job struct {
	o *Observer
	r httpx.Response
}

func (c *Capture) start() {
	c.jobs = make(chan job, 256)
	for range 1 { // one worker keeps file numbers in call order
		go func() {
			for j := range c.jobs {
				c.run(j)
			}
		}()
	}
}

// run checks and writes one answer. A panic on an odd answer is logged and
// costs only that answer: the worker keeps going and Drain still returns
// (pending.Done runs), where an unrecovered panic ended the whole probe.
func (c *Capture) run(j job) {
	defer c.pending.Done()
	defer logx.Recover("probe capture")
	j.o.process(j.r)
}

// Drain waits until every answer observed so far is checked and written.
func (c *Capture) Drain() { c.pending.Wait() }

// NewCapture prepares dir, which must be new or empty (one run, one key).
// dir == "" gives a Capture that only learns names (for a sanitized report)
// and writes nothing.
func NewCapture(dir string, limit, perCall int) (*Capture, error) {
	c := &Capture{Dir: dir, Limit: limit, PerCall: perCall, San: NewSanitizer(nil), index: map[string][]string{}}
	if dir == "" {
		return c, nil
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
		return nil, fmt.Errorf("capture dir %s is not empty: use a new one per run", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return c, os.MkdirAll(dir, 0o700)
}

// Observer is the httpx.Observer of one source instance: it feeds the field
// checker and, the first PerCall times per call kind, writes a file.
type Observer struct {
	c        *Capture
	source   string
	dir      string // relative: <source>/<sanitized instance>
	check    *Checker
	mu       sync.Mutex
	n        int
	perKind  map[string]int
	captured int
	// Site collects versions and limits from the answers (site.go).
	Site *SiteObserver
}

// For makes the observer of one source instance. check may be nil.
func (c *Capture) For(source, instance string, check *Checker) *Observer {
	return &Observer{c: c, source: source, dir: filepath.Join(source, c.San.Name(instance)), check: check, perKind: map[string]int{}, Site: newSiteObserver(source)}
}

// Observe implements httpx.Observer: it queues the answer and returns.
func (o *Observer) Observe(r httpx.Response) {
	o.c.once.Do(o.c.start)
	o.c.pending.Add(1)
	o.c.jobs <- job{o, r}
}

func (o *Observer) process(r httpx.Response) {
	tree, kind, complete := ParseBody(r.Body)
	ok := r.Status >= 200 && r.Status <= 299
	key := CallKey(r.Path)
	switch {
	case o.source == "mds" && nxapiOutputs(tree) != nil:
		var cmds []string
		for _, out := range nxapiOutputs(tree) {
			m, _ := out.(map[string]any)
			cmd, _ := m["input"].(string)
			cmds = append(cmds, cmdWords(cmd))
			if ok && fmt.Sprint(m["code"]) == "200" {
				o.check.Observe("mds:"+strings.TrimSpace(cmd), m["body"])
			}
		}
		key = "mds:" + strings.Join(cmds, "+")
	case o.source == "ucs" && kind == KindXML:
		key = "ucs:" + ucsKey(tree)
		if ok {
			o.check.Observe(key, tree)
		}
	default:
		if ok {
			o.check.Observe(key, tree)
		}
	}
	o.Site.observe(r.Path, r.Status, len(r.Body), tree)
	if o.source == "harvest" {
		key += ":" + metricOf(r.Path)
	}
	if o.c.Dir == "" {
		return // no capture: the field check is all
	}
	secret := loginRe.MatchString(key)
	var clean any
	if secret {
		clean = redactAll(tree)
	} else {
		clean = o.c.San.Tree(tree) // also teaches the sanitizer the names, for the report
	}
	o.mu.Lock()
	if o.perKind[key] >= o.c.PerCall {
		o.mu.Unlock()
		return
	}
	o.perKind[key]++
	o.n++
	n := o.n
	o.mu.Unlock()

	ext := ".json"
	var body []byte
	cut := r.Truncated || !complete
	if kind == KindText {
		ext = ".txt"
		txt, _ := clean.(string)
		if secret {
			txt = Redacted
		} else if s, isStr := tree.(string); isStr {
			txt = o.c.San.Text(s)
		}
		if len(txt) > o.c.Limit {
			txt, cut = txt[:o.c.Limit]+"\n... cut\n", true
		}
		body = []byte(txt)
	} else {
		var trimmed bool
		body, trimmed = Fit(clean, o.c.Limit)
		cut = cut || trimmed
	}
	name := fmt.Sprintf("%02d-%s%s", n, slug(key), ext)
	path := filepath.Join(o.c.Dir, o.dir, name)
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = os.WriteFile(path, body, 0o600)
	}
	status := "ok"
	if err != nil {
		status = "write failed: " + err.Error()
	}
	line := fmt.Sprintf("%s\t%s\t%d\t%s\t%s\t%d\t%v\t%s", name, r.Method, r.Status, kind, key, len(r.Body), cut, status)
	o.c.mu.Lock()
	o.c.index[o.dir] = append(o.c.index[o.dir], line)
	o.c.files++
	o.c.mu.Unlock()
}

var promNameRe = regexp.MustCompile(`[a-z][a-z0-9_]{2,}`)

// metricOf names the Harvest metric a VictoriaMetrics call asks about.
func metricOf(path string) string {
	_, q, _ := strings.Cut(path, "?")
	v, _ := url.ParseQuery(q)
	s := v.Get("match[]")
	if s == "" {
		s = strings.TrimPrefix(v.Get("query"), "count(last_over_time(")
	}
	return promNameRe.FindString(s)
}

var loginRe = regexp.MustCompile(`(?i)login|logout|auth|token|aaa`)

func nxapiOutputs(tree any) []any {
	m, _ := tree.(map[string]any)
	api, _ := m["ins_api"].(map[string]any)
	outs, _ := api["outputs"].(map[string]any)
	switch o := outs["output"].(type) {
	case []any:
		return o
	case map[string]any:
		return []any{o}
	}
	return nil
}

func ucsKey(tree any) string {
	m, _ := tree.(map[string]any)
	for root, v := range m {
		attrs, _ := v.(map[string]any)
		if cls, _ := attrs["classId"].(string); cls != "" {
			return root + ":" + cls
		}
		return root
	}
	return "answer"
}

var cmdWordRe = regexp.MustCompile(`^[a-z][a-z-]*$`)

// cmdWords keeps the plain words of a show command ("show analytics query
// 'select ... where port=fc1/1'" -> "show analytics query").
func cmdWords(cmd string) string {
	var ws []string
	for _, w := range strings.Fields(cmd) {
		if !cmdWordRe.MatchString(w) {
			break
		}
		ws = append(ws, w)
	}
	return strings.Join(ws, " ")
}

var callWords = set("StorageGroup", "FEPort", "FEDirector", "SRP", "RDFA", "RDFS", "BEPort", "BEDirector", "Array", "System",
	"StoragePool", "Volume", "Sdc", "Sds", "Node", "Device", "VTree", "ProtectionDomain", "querySelectedStatistics", "rdf_group",
	"storagegroup", "srp", "snapshot", "storage-groups", "masking-views", "hosts", "port-groups", "host-groups", "maskingview", "portgroup", "host", "hostgroup", "export", "select",
	"esx", "vm", "vms", "ds", "datastores") // kuparashit API downloads

// CallKey names a call without its variable parts: path words SANset knows
// are kept, anything else (array ids, group names, UUIDs) becomes "*".
// "/univmax/rest/v1/systems/000197900123/volumes?select=id" -> "univmax/rest/v1/systems/*/volumes".
func CallKey(path string) string {
	p, _, _ := strings.Cut(path, "?")
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if !urlWords[strings.ToLower(s)] && !callWords[s] {
			segs[i] = "*"
		}
	}
	return strings.Join(segs, "/")
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(key string) string {
	if rest, ok := strings.CutPrefix(key, "mds:"); ok {
		s := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(strings.ReplaceAll(rest, "+", " plus ")), "-"), "-")
		return trunc(strings.ReplaceAll(s, "show-", ""), 60)
	}
	var ws []string
	for _, w := range strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == ':' }) {
		if w != "*" && w != "api" && w != "v1" && w != "suite-api" && w != "univmax" && w != "rest" && w != "restapi" {
			ws = append(ws, w)
		}
	}
	if len(ws) > 3 {
		ws = ws[len(ws)-3:]
	}
	s := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(strings.Join(ws, "-")), "-"), "-")
	if s == "" {
		s = "call"
	}
	return trunc(s, 60)
}

func trunc(s string, n int) string {
	if len(s) > n {
		return strings.TrimRight(s[:n], "-")
	}
	return s
}

func redactAll(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = redactAll(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = redactAll(x)
		}
		return out
	case nil, bool:
		return t
	}
	return Redacted
}

// AddFile captures a file the probe read (a kuparashit export) like an answer.
func (o *Observer) AddFile(name string, body []byte) {
	o.process(httpx.Response{Method: "FILE", Path: "/export", Status: 200, Body: body})
}

// Files is how many files were written.
func (c *Capture) Files() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.files
}

// Close writes the index of each instance and README.txt.
func (c *Capture) Close(report []byte) error {
	c.Drain()
	if c.Dir == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for dir, lines := range c.index {
		b := "file\tmethod\tstatus\tkind\tcall\tbytes_read\tcut\tresult\n" + strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(c.Dir, dir, "index.tsv"), []byte(b), 0o600); err != nil {
			return err
		}
	}
	if report != nil {
		if err := os.WriteFile(filepath.Join(c.Dir, "probe.md"), report, 0o600); err != nil {
			return err
		}
	}
	readme := fmt.Sprintf(readmeText, c.Limit>>10, c.PerCall)
	return os.WriteFile(filepath.Join(c.Dir, "README.txt"), []byte(readme), 0o600)
}

const readmeText = `SANset probe capture
====================

What this is
  Raw answers from the site's sources, as "sanset probe -capture" read them,
  made safe to carry out. Read-only calls only, the same ones the probe makes.
  probe.md is the probe report (timings, notes, field check, Harvest metrics),
  sanitized the same way.

Layout
  probe.md                          the report
  <source>/<instance>/NN-<call>.json  one answer per file (first %d KB, pretty JSON)
  <source>/<instance>/index.tsv     every file: method, HTTP status, call, bytes read, cut or not
  At most %d files per kind of call per instance; the field check saw every answer.
  XML answers (UCS, big NX-API) are converted to JSON: attributes and child
  elements become keys. Plain text answers are .txt.

What was changed
  - Keys and structure are kept. Values are changed, not removed.
  - Passwords, tokens, cookies, session ids, login answers: REDACTED.
  - Names (VMs, hosts, clusters, storage groups, volumes, paths, users,
    descriptions, labels...): n-<10 hex>. Host names: n-<hash>.dom-<hash>.
  - IPs: ip-<hash>. E-mails: email-<hash>. UUIDs: another UUID.
  - WWPNs and NAAs keep the vendor prefix (naa.60000970..., 50:00:09:7...),
    the rest is hashed. Serials and array ids: same number of digits.
  - Instance folders are hashed names too.
  - Kept as is: numbers, times, versions, units, FC interface names (fc1/4),
    FC ids, director ports (FA-1D:4), state words and ALL-CAPS enums.
  - Each hash uses a random key made for this run and never written. The same
    value always gets the same hash inside this capture, so links between files
    survive; nobody can check a guess against a hash.
  - Arrays are cut to fit the size limit; the last item says how many were
    dropped. A file cut mid-text says so at the end.

Before it leaves the site
  Look through it. Search for your domain, site names and a few known host
  and VM names, e.g.:  grep -rniE '<domain>|<site>|<a host>' .
  When in doubt, delete the file: the field check in probe.md does not need it.
`

// SanitizeReports returns copies of reports safe to carry out: instance names
// hashed, notes, steps and errors run through Text.
func SanitizeReports(s *Sanitizer, reports []*Report) []*Report {
	out := make([]*Report, len(reports))
	for i, r := range reports {
		c := *r
		if r.Source != "harvest" { // its instance is the fixed word "victoriametrics"
			c.Instance = s.Name(r.Instance)
		}
		if !safeShape(c.Version) {
			c.Version = s.Text(c.Version)
		}
		c.Err = s.Text(r.Err)
		c.Steps = make([]Step, len(r.Steps))
		for j, st := range r.Steps {
			st.Name, st.Err = s.Text(st.Name), s.Text(st.Err)
			c.Steps[j] = st
		}
		if r.Notes != nil {
			c.Notes = map[string]string{}
			for k, v := range r.Notes {
				c.Notes[s.Text(k)] = s.Text(v)
			}
		}
		c.Fields = make([]FieldResult, len(r.Fields))
		for j, f := range r.Fields {
			f.Detail = s.Text(f.Detail)
			c.Fields[j] = f
		}
		c.Checks = make([]Check, len(r.Checks))
		for j, ch := range r.Checks {
			if !FixedCheckName(ch.Name) { // fixed words read as names ("search.maxQueryDuration")
				ch.Name = s.Text(ch.Name)
			}
			ch.Detail = s.Text(ch.Detail)
			c.Checks[j] = ch
		}
		c.Harvest = make([]MetricCoverage, len(r.Harvest))
		for j, m := range r.Harvest {
			m.Err = s.Text(m.Err)
			c.Harvest[j] = m
		}
		if r.Status != "" {
			Summarize(&c) // the why from the sanitized parts
		}
		out[i] = &c
	}
	return out
}
