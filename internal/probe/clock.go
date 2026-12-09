package probe

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// MaxSkew is the clock difference past which a source is flagged: samples
// carry the source's timestamp, so a skewed clock shifts its points.
const MaxSkew = 30 * time.Second

// Clock records, per source instance, how far each source's HTTP Date header
// is from the local clock. Its Transport is what the probe hands to each
// source client; it adds no call.
type Clock struct {
	mu   sync.Mutex
	skew map[string]time.Duration // largest |skew| seen, with its sign
	now  func() time.Time
	// calls: key -> "GET" or "POST <path>" -> calls (the R1 read-only line).
	calls map[string]map[string]int
}

// NewClock makes a Clock.
func NewClock() *Clock {
	return &Clock{skew: map[string]time.Duration{}, now: time.Now, calls: map[string]map[string]int{}}
}

// Transport wraps the transport httpx builds for src (its CA,
// tls_server_name, tls_legacy and timeouts, no proxy) to read each answer's
// Date header and count calls. It is an httpx.TransportWrapper: the source
// client builds its own transport, as in the collector, and this only wraps
// it, so the probe connects exactly as the collector does.
func (k *Clock) Transport(src config.Source) (http.RoundTripper, error) {
	base, err := httpx.NewTransport(httpx.Options{CAFile: src.CAFile, TLSServerName: src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify, LegacyTLS: src.TLSLegacy})
	if err != nil {
		return nil, err
	}
	return clockWrap{k: k, key: src.Type + "/" + src.Name, base: base}, nil
}

// clockWrap is the probe's httpx.TransportWrapper.
type clockWrap struct {
	k    *Clock
	key  string
	base http.RoundTripper // for a client that uses it directly
}

func (w clockWrap) WrapTransport(base http.RoundTripper) http.RoundTripper {
	return w.k.Wrap(w.key, base)
}

// RoundTrip serves a client that uses the transport directly (not httpx):
// the source's TLS settings with httpx's defaults.
func (w clockWrap) RoundTrip(r *http.Request) (*http.Response, error) {
	return w.k.Wrap(w.key, w.base).RoundTrip(r)
}

// Wrap returns rt recording Date headers under key.
func (k *Clock) Wrap(key string, rt http.RoundTripper) http.RoundTripper {
	return clockRT{k, key, rt}
}

type clockRT struct {
	k   *Clock
	key string
	rt  http.RoundTripper
}

func (c clockRT) RoundTrip(r *http.Request) (*http.Response, error) {
	// The probe never writes: only GET, HEAD and POST (queries, logins:
	// httpx allowlists each POST path) leave this machine.
	what := r.Method
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		what += " " + r.URL.Path
	default:
		return nil, fmt.Errorf("probe: %s %s refused: the probe is read-only", r.Method, r.URL.Path)
	}
	c.k.mu.Lock()
	if c.k.calls != nil {
		if c.k.calls[c.key] == nil {
			c.k.calls[c.key] = map[string]int{}
		}
		c.k.calls[c.key][what]++
	}
	c.k.mu.Unlock()
	resp, err := c.rt.RoundTrip(r)
	if err == nil {
		c.k.Observe(c.key, resp.Header.Get("Date"))
	}
	return resp, err
}

// Observe records one Date header value.
func (k *Clock) Observe(key, date string) {
	t, err := http.ParseTime(date)
	if err != nil {
		return
	}
	// Date has whole seconds: compare with the local clock truncated the same way.
	d := t.Sub(k.now().Truncate(time.Second))
	k.mu.Lock()
	if old, ok := k.skew[key]; !ok || d.Abs() > old.Abs() {
		k.skew[key] = d
	}
	k.mu.Unlock()
}

// Checks gives the read-only and clock checks of one source instance.
func (k *Clock) Checks(source, instance string) []Check {
	k.mu.Lock()
	d, ok := k.skew[source+"/"+instance]
	calls := k.calls[source+"/"+instance]
	k.mu.Unlock()
	var out []Check
	if len(calls) > 0 {
		out = append(out, ReadOnlyCheck(calls))
	}
	if !ok {
		return append(out, Check{"clock (HTTP Date)", Info, "no Date header in the answers"})
	}
	return append(out, SkewCheck("clock (HTTP Date)", d))
}

// ReadOnlyCheck states what the probe sent to one source: GETs, and POSTs
// by path (queries and logins). Anything else was refused before sending.
func ReadOnlyCheck(calls map[string]int) Check {
	gets, total := calls["GET"]+calls["HEAD"], 0
	var posts []string
	for _, k := range sortedKeys(calls) {
		total += calls[k]
		if p, ok := strings.CutPrefix(k, "POST "); ok {
			posts = append(posts, fmt.Sprintf("%s x%d", p, calls[k]))
		}
	}
	d := fmt.Sprintf("%d calls: %d GET", total, gets)
	if len(posts) > 0 {
		d += ", POST (queries and login only) " + strings.Join(posts, ", ")
	}
	return Check{"read-only", OK, d + "; no PUT, PATCH or DELETE"}
}

// SkewCheck judges a difference source minus local.
func SkewCheck(name string, d time.Duration) Check {
	s := fmt.Sprintf("source is %s %s the local clock", d.Abs().Round(time.Second), map[bool]string{true: "ahead of", false: "behind"}[d > 0])
	if d == 0 {
		s = "same second as the local clock"
	}
	if d.Abs() > MaxSkew {
		return Check{name, Warn, s + ": fix NTP on the source or on this machine"}
	}
	return Check{name, OK, s}
}

// LagChecks reads a source's "lag" note (now minus newest sample): a newest
// sample in the future means the source's clock runs ahead.
func LagChecks(r *Report) []Check {
	l, ok := r.Notes["lag"]
	if !ok {
		return nil
	}
	d, err := time.ParseDuration(l)
	if err != nil {
		return nil
	}
	if d < -MaxSkew {
		return []Check{{"newest sample", Warn, fmt.Sprintf("%s in the future: the source's clock runs ahead", (-d).Round(time.Second))}}
	}
	return []Check{{"newest sample", OK, "lag " + l}}
}

// LocalClock reports this machine's NTP state (timedatectl, when present).
// Nothing is sent anywhere; it only runs the local command.
func LocalClock(ctx context.Context) *Report {
	r := &Report{Source: "local", Instance: "this machine", Started: time.Now(), Deadline: 10 * time.Second}
	defer func() { r.Duration = time.Since(r.Started) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "timedatectl", "show", "-p", "NTP", "-p", "NTPSynchronized", "-p", "Timezone").Output()
	if err != nil {
		r.Check(Info, "ntp", "timedatectl not available ("+err.Error()+"): check NTP by hand (chronyc tracking)")
		return r
	}
	for _, c := range TimedatectlChecks(string(out)) {
		r.Check(c.Level, c.Name, c.Detail)
	}
	return r
}

// TimedatectlChecks reads `timedatectl show` key=value output.
func TimedatectlChecks(s string) []Check {
	kv := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			kv[k] = v
		}
	}
	out := []Check{}
	switch kv["NTPSynchronized"] {
	case "yes":
		out = append(out, Check{"ntp", OK, "synchronized"})
	case "":
		out = append(out, Check{"ntp", Info, "timedatectl gave no NTPSynchronized"})
	default:
		out = append(out, Check{"ntp", Warn, "not synchronized (NTP=" + kv["NTP"] + "): every skew check above is against a wrong clock"})
	}
	if tz := kv["Timezone"]; tz != "" {
		out = append(out, Check{"timezone", Info, tz})
	}
	return out
}
