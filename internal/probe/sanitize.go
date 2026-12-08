package probe

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Sanitizer replaces names, addresses and secrets in source answers so a
// capture can leave a dark site. It keeps every key and the structure, and
// hashes values with a per-run random key (never written anywhere): the
// same value always gets the same replacement inside one run, so links
// between files survive, but nobody can check a guess against a hash.
//
// The rule is "when unsure, sanitize": a string is kept only when its shape
// is plainly not a name (a number, a time, a version, a state word, an FC
// interface) or its key says it is a type, state or unit. Everything under a
// name-like key (name, host, wwn, serial, path, cluster, ...) is hashed, and
// everything under a secret-like key (password, token, cookie, ...) is
// replaced with REDACTED. Addresses inside any text (IPs, WWNs, NAAs, UUIDs,
// e-mails, host names) are replaced wherever they appear, keeping a
// non-identifying prefix (naa.60000970, 50:00:09:7) so the vendor shows.
type Sanitizer struct {
	key []byte

	mu    sync.Mutex
	known map[string]string // lower-case original name -> replacement, for free text
}

// Redacted replaces secrets.
const Redacted = "REDACTED"

// NewSanitizer uses key for the hashes; nil makes a random one.
func NewSanitizer(key []byte) *Sanitizer {
	if key == nil {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			panic(err)
		}
	}
	return &Sanitizer{key: key, known: map[string]string{}}
}

func (s *Sanitizer) mac(v string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(v))
	return m.Sum(nil)
}

func (s *Sanitizer) hexOf(v string, n int) string {
	h := s.mac(v)
	out := hex.EncodeToString(h)
	for len(out) < n {
		h = s.mac(string(h))
		out += hex.EncodeToString(h)
	}
	return out[:n]
}

// ---- trees ----

// Tree returns a sanitized copy of a parsed answer (see ParseBody).
func (s *Sanitizer) Tree(v any) any { return s.tree(nil, v) }

func (s *Sanitizer) tree(path []string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		mapLike, named := isMapLike(path, t), namedMap(path)
		out := make(map[string]any, len(t))
		for k, x := range t {
			nk := s.key2(k, mapLike, named)
			out[nk] = s.tree(append(path[:len(path):len(path)], k), x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = s.tree(path, x)
		}
		return out
	case string:
		return s.value(path, t)
	case json.Number:
		if keyClass(path) == classSecret {
			return Redacted
		}
		if keyClass(path) == classIdentity && longIntRe.MatchString(string(t)) {
			return json.Number(s.digits(string(t)))
		}
		return t
	case bool, nil:
		if keyClass(path) == classSecret && t != nil {
			return Redacted
		}
		return t
	}
	return v
}

// key2 sanitizes an object key: keys of a map keyed by object names are
// names themselves; any other key only loses addresses inside it.
func (s *Sanitizer) key2(k string, mapLike, named bool) string {
	if named || mapLike && !isFieldName(k) {
		return s.identity(k)
	}
	if !isFieldName(k) {
		if r, ok := s.lookup(k); ok {
			return r
		}
	}
	return s.scrubText(k, false)
}

// namedMap: kuparashit's esx, vms and ds maps are keyed by object names.
func namedMap(path []string) bool {
	if n := len(path); n > 0 && n <= 2 {
		switch path[n-1] {
		case "esx", "vms", "ds":
			return true
		}
	}
	return false
}

// isMapLike: an object whose keys are object names rather than field names
// (kuparashit's esx/vms/ds maps, PowerFlex statistics keyed by id).
func isMapLike(path []string, m map[string]any) bool {
	if namedMap(path) {
		return true
	}
	if len(m) < 4 {
		return false
	}
	for _, x := range m {
		if _, ok := x.(map[string]any); !ok {
			return false
		}
	}
	return true
}

var (
	camelRe  = regexp.MustCompile(`^[a-z]+([A-Z][a-z0-9]*)+$`)
	snakeRe  = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)+$`)
	pascalRe = regexp.MustCompile(`^([A-Z][a-z]+)+$`)
	wordRe   = regexp.MustCompile(`^[a-z]{1,16}$`)
)

func isFieldName(k string) bool {
	return camelRe.MatchString(k) || snakeRe.MatchString(k) || pascalRe.MatchString(k) || wordRe.MatchString(k)
}

// ---- key classes ----

type class int

const (
	classDefault class = iota
	classSecret
	classIdentity
	classSafe
	classText
)

var secretParts = []string{"password", "passwd", "secret", "token", "cookie", "credential", "apikey", "api_key",
	"privatekey", "private_key", "authorization", "bearer", "sessionid", "session_id", "csrf", "signature", "passphrase"}

var identityWords = set("name", "names", "hostname", "host", "hosts", "server", "servers", "fqdn", "vm", "vms", "vcenter",
	"vc", "vcid", "vcurl", "user", "username", "owner", "email", "mail", "login", "ip", "ips", "addr", "address", "mac",
	"wwn", "wwpn", "wwnn", "pwwn", "nwwn", "pwwns", "wwpns", "wwns", "iqn", "nqn", "naa", "naas", "eui", "serial", "sn",
	"guid", "uuid", "id", "ids", "identifier", "label", "description", "desc", "comment", "comments", "path", "dn", "rn",
	"url", "uri", "href", "link", "links", "domain", "cluster", "datacenter", "dc", "datastore", "svm", "vserver",
	"volume", "vol", "lun", "luns", "aggr", "aggregate", "node", "namespace", "pvc", "pv", "claim", "pod", "app",
	"contact", "location", "site", "symmetrix", "system", "array", "sid", "sg", "group", "initiator", "target",
	"handle", "alias", "member", "members", "zone", "zoneset", "instance", "job", "tenant", "project", "subsystem",
	"resource", "sdc", "sds", "pool", "srp", "chassis", "fi", "profile", "session", "account", "principal", "lif",
	"portset", "igroup", "qtree", "policy", "workload", "consumer", "folder", "vapp", "datastores", "network", "switch",
	"fabric", "fcalias", "device", "devices", "remote", "storagegroup", "storage_group", "service", "uid")

var safeWords = set("state", "status", "type", "kind", "mode", "protocol", "unit", "units", "health", "version", "ver",
	"speed", "role", "format", "level", "severity", "category", "class", "rollup", "interval", "phase", "model",
	"vendor", "os", "ostype", "driver", "provisioner", "encoding", "method", "emulation", "key", "statkey", "metric",
	"metrics", "input", "cmd", "command", "code", "enabled", "operstate", "access", "capacity", "percent")

// strongSafe words win over name words unless the key ends in one
// (resourceKindKey, volumeType, volumeRdfTypes).
var strongSafe = set("kind", "type", "types", "state", "states", "status", "unit", "units", "version", "protocol", "mode", "modes")

var textWords = set("msg", "message", "messages", "error", "errors", "clierror", "reason", "detail", "details", "hint", "warning")

func set(ws ...string) map[string]bool {
	m := make(map[string]bool, len(ws))
	for _, w := range ws {
		m[w] = true
	}
	return m
}

// keyWords splits a key into lower-case words: "storagePoolId" -> storage
// pool id, "VMEntityVCID" -> vm entity vcid, "rx_invalid_crc" -> rx invalid crc.
func keyWords(k string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(k)
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := rs[i-1]
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

func keyClass(path []string) class {
	if len(path) == 0 {
		return classDefault
	}
	k := path[len(path)-1]
	parent := ""
	if len(path) > 1 {
		parent = strings.ToLower(path[len(path)-2])
	}
	lk := strings.ToLower(k)
	for _, p := range secretParts {
		if strings.Contains(lk, p) {
			return classSecret
		}
	}
	ws := keyWords(k)
	for _, w := range ws {
		if w == "pwd" || w == "auth" || w == "otp" {
			return classSecret
		}
	}
	switch {
	case k == "__name__", lk == "classid", parent == "statkey" && lk == "key", parent == "identifiertype" && lk == "name":
		return classSafe
	}
	if len(ws) > 0 && !identityWords[ws[len(ws)-1]] {
		for _, w := range ws {
			if strongSafe[w] {
				return classSafe
			}
		}
	}
	for _, w := range ws {
		if identityWords[w] {
			return classIdentity
		}
	}
	for _, w := range ws {
		if textWords[w] {
			return classText
		}
	}
	for _, w := range ws {
		if safeWords[w] {
			return classSafe
		}
	}
	return classDefault
}

// ---- values ----

var (
	longIntRe   = regexp.MustCompile(`^\d{6,}$`)
	numberRe    = regexp.MustCompile(`^[-+]?(\d+(\.\d*)?|\.\d+)([eE][-+]?\d+)?$`)
	numUnitRe   = regexp.MustCompile(`(?i)^[-+]?\d+(\.\d+)?\s?(%|[kmgtpe]i?b?|b|[kmg]?bps|[kmg]b/s|ms|us|µs|ns|s|sec|secs|min|mins|h|hrs|d|days|c|dbm|mw|uw|ma|v|x|k|m|g|t)$`)
	durationRe  = regexp.MustCompile(`^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h|d))+$`)
	dateRe      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?\s?(Z|[+-]\d{2}:?\d{2}|UTC)?)?$`)
	timeRe      = regexp.MustCompile(`^\d{1,2}:\d{2}(:\d{2}(\.\d+)?)?$`)
	cliDateRe   = regexp.MustCompile(`^(Mon|Tue|Wed|Thu|Fri|Sat|Sun) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) +\d{1,2} \d{2}:\d{2}:\d{2}( [A-Z]{2,5})? \d{4}$`)
	versionRe   = regexp.MustCompile(`^[vVT]?\d+(\.\d+){1,3}([-_.(][0-9A-Za-z.()_-]*)?$`)
	ifaceRe     = regexp.MustCompile(`(?i)^(fc|vfc|port-channel|san-port-channel|mgmt|eth|ethernet|sup-fc|fcip|iscsi|vsan)\d+(/\d+)*$`)
	fcidRe      = regexp.MustCompile(`^0x[0-9a-fA-F]{1,6}$`)
	dirPortRe   = regexp.MustCompile(`^[A-Z]{2}-\d{1,2}[A-Z](:\d{1,3})?$`)
	enumRe      = regexp.MustCompile(`^[A-Z][A-Z_]{0,31}$`)
	opaqueRe    = regexp.MustCompile(`^[A-Za-z0-9+/_=.-]{40,}$`)
	shortNumRe  = regexp.MustCompile(`^\d{1,5}$`)
	hexOnlyRe   = regexp.MustCompile(`^(0x)?[0-9a-fA-F]+$`)
	upperRe     = regexp.MustCompile(`[A-Z]`)
	lowerRe     = regexp.MustCompile(`[a-z]`)
	digitRe     = regexp.MustCompile(`[0-9]`)
	letterRe    = regexp.MustCompile(`[A-Za-z]`)
	rnPrefixRe  = regexp.MustCompile(`^(ls|fc|org|sys|chassis|blade|rack-unit|adaptor|host-fc|host-eth|switch|slot|port|compute|fabric|server|pn|vsan|ether|fcoe|iom|fex)-(.+)$`)
	vocabulary  = set("true", "false", "yes", "no", "on", "off", "null", "none", "nil", "n/a", "na", "unknown", "up", "down", "ok", "not found", "-", "--", "")
	stateWords  = set("online", "offline", "normal", "ready", "notready", "enabled", "disabled", "active", "inactive", "connected", "disconnected", "healthy", "degraded", "failed", "failure", "error", "warning", "critical", "info", "trunking", "isolated", "bound", "released", "available", "pending", "running", "succeeded", "unbound", "thin", "thick", "block", "file", "nvme", "iscsi", "fcp", "fc", "nfs", "read", "write", "avg", "average", "max", "min", "sum", "minutes", "hours", "days", "seconds", "success", "synchronized", "consistent", "suspended", "partitioned", "split", "failedover", "async", "sync", "metro", "adaptive", "rw", "ro", "wd", "nr", "ww", "rdf1", "rdf2", "vmware", "linux", "windows", "esxi", "primary", "secondary", "auto", "manual", "full", "half", "present", "absent", "missing", "unassigned", "assigned", "associated", "unassociated", "operable", "inoperable", "fabric", "npv", "f", "e", "np", "tf", "te", "nonparticipating", "free", "locked", "derived", "default")
	safeDomains = []string{"kubernetes.io", "k8s.io", "openshift.io", "dellemc.com", "dell.com", "netapp.io", "netapp.com", "vmware.com", "cisco.com", "redhat.com", "example.com", "example.org", "example.invalid", "w3.org", "xmlsoap.org", "json-schema.org", "csi.storage.k8s.io", "trident.netapp.io", "github.com", "golang.org"}
	fileExts    = set("json", "xml", "yaml", "yml", "txt", "md", "go", "log", "conf", "cfg", "html", "htm", "js", "css", "sh", "py", "exe", "dll", "so", "gz", "tgz", "tar", "zip", "csv", "bin", "iso", "img", "ova", "ovf", "vmdk", "vmx", "nvram", "jar", "pem", "crt", "key", "png", "svg", "ico", "core", "tmp", "bak", "db", "sqlite")
)

// safeShape: plainly not a name, so kept anywhere but under a name-like key.
func safeShape(v string) bool {
	t := strings.TrimSpace(v)
	lt := strings.ToLower(t)
	if vocabulary[lt] {
		return true
	}
	if numberRe.MatchString(t) {
		// A long digit string with a leading zero is a serial (PowerMax 000197900123).
		return !(len(t) >= 6 && t[0] == '0' && longIntRe.MatchString(t))
	}
	if net.ParseIP(t) != nil {
		return false
	}
	return numUnitRe.MatchString(t) || durationRe.MatchString(t) || dateRe.MatchString(t) || timeRe.MatchString(t) ||
		cliDateRe.MatchString(t) || versionRe.MatchString(t) || ifaceRe.MatchString(t) || fcidRe.MatchString(t) ||
		dirPortRe.MatchString(t)
}

func (s *Sanitizer) value(path []string, v string) any {
	if v == "" {
		return v
	}
	c := keyClass(path)
	if c == classSecret {
		return Redacted
	}
	if isOpaque(v) {
		return Redacted
	}
	if t := strings.TrimSpace(v); len(t) > 1 && (t[0] == '{' || t[0] == '[') {
		if tree, kind, ok := ParseBody([]byte(t)); ok && kind == KindJSON {
			b, _ := json.Marshal(s.tree(path, tree))
			return string(b)
		}
	}
	var out string
	switch c {
	case classIdentity:
		out = s.identity(v)
	case classSafe:
		out = s.scrubText(v, false)
	case classText:
		out = s.scrubText(v, true)
	default:
		switch {
		case safeShape(v), enumRe.MatchString(v), stateWords[strings.ToLower(v)]:
			out = v
		case strings.ContainsAny(v, " \t\n"):
			out = s.scrubText(v, true)
		default:
			out = s.identity(v)
		}
	}
	if len(out) > 4096 {
		out = out[:4096] + " ...[cut]"
	}
	return out
}

func isOpaque(v string) bool {
	if !opaqueRe.MatchString(v) || hexOnlyRe.MatchString(strings.ReplaceAll(v, "-", "")) {
		return false
	}
	return upperRe.MatchString(v) && lowerRe.MatchString(v) && digitRe.MatchString(v) && !strings.Contains(v, "/") ||
		strings.HasPrefix(v, "eyJ") // JWT
}

// Name sanitizes a name (an instance name, a file name) the way a value
// under a name-like key is.
func (s *Sanitizer) Name(v string) string { return s.identity(v) }

// identity hashes a name. Separators (/ | , ; : spaces) and a few structural
// parts are kept so a path or a UCS dn still reads as one; each part is
// hashed on its own, so /vol/x/lun1 and volume x share the hash of x.
func (s *Sanitizer) identity(v string) string {
	t := strings.TrimSpace(v)
	if t == "" || vocabulary[strings.ToLower(t)] || shortNumRe.MatchString(t) || len(t) <= 2 && !strings.ContainsAny(t, "/|,;: ") ||
		dateRe.MatchString(t) || cliDateRe.MatchString(t) || timeRe.MatchString(t) || ifaceRe.MatchString(t) || fcidRe.MatchString(t) || dirPortRe.MatchString(t) {
		return v
	}
	if r, ok := s.pattern(t); ok {
		return r
	}
	for _, p := range []string{"trident_pvc_", "pvc-", "csi-"} {
		if strings.HasPrefix(strings.ToLower(t), p) && len(t) > len(p) {
			return t[:len(p)] + s.identity(t[len(p):])
		}
	}
	if strings.ContainsAny(t, "/|,;: \t\\") {
		var b strings.Builder
		start := 0
		for i, r := range t {
			if strings.ContainsRune("/|,;: \t\\", r) {
				b.WriteString(s.part(t[start:i]))
				b.WriteRune(r)
				start = i + len(string(r))
			}
		}
		b.WriteString(s.part(t[start:]))
		return b.String()
	}
	return s.part(t)
}

var structural = set("vol", "root", "org-root", "sys", "compute", "switch-fc", "switch-a", "switch-b", "switch-A", "switch-B", "a", "b", "suite-api", "api", "sdk", "vsphere")

func (s *Sanitizer) part(p string) string {
	if p == "" || structural[strings.ToLower(p)] || vocabulary[strings.ToLower(p)] || shortNumRe.MatchString(p) ||
		ifaceRe.MatchString(p) || fcidRe.MatchString(p) || dirPortRe.MatchString(p) {
		return p
	}
	if r, ok := s.pattern(p); ok {
		return r
	}
	if m := rnPrefixRe.FindStringSubmatch(p); m != nil {
		return m[1] + "-" + s.part(m[2])
	}
	l := strings.ToLower(p)
	var out string
	if longIntRe.MatchString(p) {
		out = s.digits(p)
	} else {
		out = "n-" + s.hexOf("n|"+l, 10)
	}
	// Plain lower-case words ("path", "data") are not remembered for free
	// text: they read as English there and would garble messages.
	if len(l) >= 4 && !wordRe.MatchString(p) {
		s.mu.Lock()
		s.known[l] = out
		s.mu.Unlock()
	}
	return out
}

// digits replaces a digit string with as many hashed digits (serials, array ids).
func (s *Sanitizer) digits(v string) string {
	h := s.hexOf("d|"+v, len(v)*2)
	b := make([]byte, len(v))
	for i := range b {
		b[i] = '0' + (h[2*i]*16+h[2*i+1])%10
	}
	out := string(b)
	s.mu.Lock()
	s.known[v] = out
	s.mu.Unlock()
	return out
}

func (s *Sanitizer) lookup(v string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.known[strings.ToLower(v)]
	return r, ok
}

// Known returns how many distinct names were hashed so far.
func (s *Sanitizer) Known() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.known)
}

// ---- address patterns ----

var (
	wwnSepRe  = regexp.MustCompile(`^(?i)[0-9a-f]{2}([:-])[0-9a-f]{2}(?:[:-][0-9a-f]{2}){6}$`)
	wwnHexRe  = regexp.MustCompile(`^(?i)(0x)?[125c][0-9a-f]{15}$`)
	macRe     = regexp.MustCompile(`^(?i)[0-9a-f]{2}([:-])[0-9a-f]{2}(?:[:-][0-9a-f]{2}){4}$`)
	naaRe     = regexp.MustCompile(`^(?i)(naa\.|eui\.|t10\.)?([0-9a-f]{16}|[0-9a-f]{32})$`)
	uuidRe    = regexp.MustCompile(`^(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	emailRe   = regexp.MustCompile(`^[^\s@]+@[^\s@]+$`)
	fqdnRe    = regexp.MustCompile(`^(?i)[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?)+\.?$`)
	hostPort  = regexp.MustCompile(`^(.+):(\d{2,5})$`)
	urlRe     = regexp.MustCompile(`^(?i)([a-z][a-z0-9+.-]*://)([^/?#\s]*)(.*)$`)
	iqnRe     = regexp.MustCompile(`^(?i)(iqn\.\d{4}-\d{2}\.)(.+)$`)
	nqnRe     = regexp.MustCompile(`^(?i)(nqn\.\d{4}-\d{2}\.)(.+)$`)
	longHexRe = regexp.MustCompile(`^(?i)[0-9a-f]{20,}$`)
)

// pattern replaces a whole value that is an address: WWN, NAA, UUID, IP,
// MAC, e-mail, URL, IQN/NQN or host name.
func (s *Sanitizer) pattern(v string) (string, bool) {
	switch {
	case uuidRe.MatchString(v):
		return s.uuid(v), true
	case wwnSepRe.MatchString(v), wwnHexRe.MatchString(v):
		return s.hexKeep(v, wwnKeep(v)), true
	case macRe.MatchString(v):
		return s.hexKeep(v, 6), true
	case naaRe.MatchString(v):
		keep := 8
		if p := strings.IndexByte(v, '.'); p >= 0 {
			keep = 4
			if strings.HasPrefix(strings.ToLower(v), "naa.") {
				keep = 8
			}
		}
		return s.hexKeep(v, keep), true
	case longHexRe.MatchString(v):
		return s.hexKeep(v, 0), true
	case net.ParseIP(strings.Trim(v, "[]")) != nil:
		return "ip-" + s.hexOf("ip|"+strings.ToLower(v), 10), true
	case iqnRe.MatchString(v):
		m := iqnRe.FindStringSubmatch(v)
		return m[1] + s.hexOf("iqn|"+strings.ToLower(m[2]), 12), true
	case nqnRe.MatchString(v):
		m := nqnRe.FindStringSubmatch(v)
		return m[1] + s.hexOf("nqn|"+strings.ToLower(m[2]), 12), true
	case urlRe.MatchString(v):
		m := urlRe.FindStringSubmatch(v)
		return m[1] + s.host(m[2]) + s.urlRest(m[3]), true
	case emailRe.MatchString(v):
		return "email-" + s.hexOf("e|"+strings.ToLower(v), 10), true
	case hostPort.MatchString(v):
		m := hostPort.FindStringSubmatch(v)
		if h, ok := s.hostLike(m[1]); ok {
			return h + ":" + m[2], true
		}
	case fqdnRe.MatchString(v):
		return s.fqdn(v)
	}
	return "", false
}

// wwnKeep: how many hex digits of a WWN name the vendor, not the port.
// NAA 5 (5 + 6-digit OUI): 7. NAA 1 and 2 (10:00:00:00:c9:..., 20:00:00:25:b5:...): 10.
func wwnKeep(v string) int {
	h := strings.TrimPrefix(strings.ToLower(v), "0x")
	if h[0] == '5' || h[0] == 'c' {
		return 7
	}
	return 10
}

// hexKeep keeps the first keep hex digits (after any naa./eui./0x prefix),
// replaces the rest with hashed hex digits, and keeps separators and case.
func (s *Sanitizer) hexKeep(v string, keep int) string {
	lv := strings.ToLower(v)
	prefix := ""
	for _, p := range []string{"naa.", "eui.", "t10.", "0x"} {
		if strings.HasPrefix(lv, p) {
			prefix, v = v[:len(p)], v[len(p):]
			break
		}
	}
	norm := strings.Map(func(r rune) rune {
		if strings.ContainsRune("0123456789abcdef", unicode.ToLower(r)) {
			return unicode.ToLower(r)
		}
		return -1
	}, v)
	h := s.hexOf("x|"+norm, len(norm))
	upper := upperRe.MatchString(v) && !lowerRe.MatchString(v)
	var b strings.Builder
	b.WriteString(prefix)
	i := 0
	for _, r := range v {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			b.WriteRune(r)
			continue
		}
		if i < keep {
			b.WriteRune(r)
		} else {
			c := rune(h[i])
			if upper {
				c = unicode.ToUpper(c)
			}
			b.WriteRune(c)
		}
		i++
	}
	return b.String()
}

func (s *Sanitizer) uuid(v string) string {
	h := s.hexOf("u|"+strings.ToLower(v), 32)
	out := h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
	if strings.ToUpper(v) == v {
		out = strings.ToUpper(out)
	}
	return out
}

func (s *Sanitizer) hostLike(h string) (string, bool) {
	if r, ok := s.pattern(h); ok {
		return r, true
	}
	if letterRe.MatchString(h) && !strings.ContainsAny(h, " /") {
		return s.part(h), true
	}
	return "", false
}

func (s *Sanitizer) host(h string) string {
	if h == "" {
		return h
	}
	user := ""
	if i := strings.LastIndexByte(h, '@'); i >= 0 {
		user, h = "user-"+s.hexOf("e|"+strings.ToLower(h[:i]), 6)+"@", h[i+1:]
	}
	port := ""
	if m := hostPort.FindStringSubmatch(h); m != nil {
		h, port = m[1], ":"+m[2]
	}
	if r, ok := s.pattern(h); ok {
		return user + r + port
	}
	return user + s.part(h) + port
}

func (s *Sanitizer) urlRest(r string) string {
	if r == "" {
		return r
	}
	path, query, _ := strings.Cut(r, "?")
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		if seg == "" || urlWords[strings.ToLower(seg)] || shortNumRe.MatchString(seg) {
			continue
		}
		if rep, ok := s.pattern(seg); ok {
			segs[i] = rep
		} else {
			segs[i] = s.part(seg)
		}
	}
	out := strings.Join(segs, "/")
	if query != "" {
		var qs []string
		for _, kv := range strings.Split(query, "&") {
			k, v, _ := strings.Cut(kv, "=")
			if v != "" && !safeShape(v) {
				v = s.identity(v)
			}
			qs = append(qs, k+"="+v)
		}
		out += "?" + strings.Join(qs, "&")
	}
	return out
}

func (s *Sanitizer) fqdn(v string) (string, bool) {
	lv := strings.ToLower(strings.TrimSuffix(v, "."))
	labels := strings.Split(lv, ".")
	last := labels[len(labels)-1]
	if !letterRe.MatchString(last) || versionRe.MatchString(v) {
		return "", false
	}
	if len(labels) == 2 && fileExts[last] {
		return "", false
	}
	for _, d := range safeDomains {
		if lv == d || strings.HasSuffix(lv, "."+d) {
			return "", false
		}
	}
	first := s.part(strings.Split(strings.TrimSuffix(v, "."), ".")[0])
	return first + ".dom-" + s.hexOf("dom|"+strings.Join(labels[1:], "."), 8), true
}

var urlWords = set("suite-api", "api", "v1", "v2", "rest", "restapi", "univmax", "sdk", "resources", "stats", "query",
	"login", "auth", "token", "acquire", "release", "version", "ins", "nuova", "systems", "volumes", "ports",
	"storage-groups", "performance-categories", "sloprovisioning", "symmetrix", "replication", "types", "instances",
	"relations", "adapters", "properties", "latest", "persistentvolumes", "pods", "series", "labels", "query_range",
	"dtapi", "metrics") // PowerFlex 5.x: /dtapi/rest/v1/metrics/query

// ---- free text ----

// Text sanitizes free text (log notes, error messages, CLI output): every
// address and every known name is replaced, and so is any word that mixes
// letters and digits (esx01, vm-1234) unless its shape is plainly safe.
// Plain words are kept so messages stay readable.
func (s *Sanitizer) Text(v string) string { return s.scrubText(v, true) }

const textDelims = " \t\r\n()[]{},;\"'=<>|`"

func (s *Sanitizer) scrubText(v string, strict bool) string {
	var b strings.Builder
	start := -1
	for i, r := range v {
		if strings.ContainsRune(textDelims, r) {
			if start >= 0 {
				b.WriteString(s.token(v[start:i], strict))
				start = -1
			}
			b.WriteRune(r)
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		b.WriteString(s.token(v[start:], strict))
	}
	return b.String()
}

func (s *Sanitizer) token(t string, strict bool) string {
	// Peel punctuation that ends a sentence or a label ("esx01:", "host.").
	core := strings.TrimRight(t, ".:!?")
	tail := t[len(core):]
	if core == "" {
		return t
	}
	if strict {
		if r, ok := s.lookup(core); ok {
			return r + tail
		}
	}
	if r, ok := s.pattern(core); ok {
		return r + tail
	}
	if safeShape(core) {
		return t
	}
	if strings.Contains(core, "/") && !strings.Contains(core, "://") {
		parts := strings.Split(core, "/")
		for i, p := range parts {
			if p != "" {
				parts[i] = s.token(p, strict)
			}
		}
		return strings.Join(parts, "/") + tail
	}
	if strict && letterRe.MatchString(core) && digitRe.MatchString(core) && len(core) > 3 {
		return s.part(core) + tail
	}
	if strict && longIntRe.MatchString(core) && core[0] == '0' {
		return s.digits(core) + tail
	}
	return t
}

// ---- writing ----

// Fit marshals a sanitized tree as indented JSON of at most limit bytes:
// arrays are cut (the last element says how many were dropped) until it
// fits; if even one item per array is too big, the text is cut.
func Fit(tree any, limit int) (out []byte, cut bool) {
	b := marshal(tree)
	if len(b) <= limit {
		return b, false
	}
	for n := maxArray(tree) / 2; n >= 1; n /= 2 {
		if b = marshal(trimArrays(tree, n)); len(b) <= limit {
			return b, true
		}
	}
	b = append(b[:limit:limit], []byte(fmt.Sprintf("\n... cut at %d KB (not valid JSON past this point)\n", limit>>10))...)
	return b, true
}

func marshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return buf.Bytes()
}

func maxArray(v any) int {
	n := 0
	switch t := v.(type) {
	case map[string]any:
		for _, x := range t {
			n = max(n, maxArray(x))
		}
	case []any:
		n = len(t)
		for _, x := range t {
			n = max(n, maxArray(x))
		}
	}
	return n
}

// trimArrays keeps the first n items of every array.
func trimArrays(v any, n int) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = trimArrays(x, n)
		}
		return out
	case []any:
		k := min(len(t), n)
		out := make([]any, 0, k+1)
		for _, x := range t[:k] {
			out = append(out, trimArrays(x, n))
		}
		if len(t) > k {
			out = append(out, fmt.Sprintf("... %d more items not kept", len(t)-k))
		}
		return out
	}
	return v
}

// sortedKeys of a string set.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
