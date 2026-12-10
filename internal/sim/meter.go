package sim

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Meter counts what SANset asks of each fake source: calls per minute,
// the most calls in flight at once, sign-ins, and calls per path. It is the
// yardstick for the load rules (docs/source-load.md): sansim -meter ADDR
// serves the counts as JSON at ADDR/load.
type Meter struct {
	mu    sync.Mutex
	start time.Time
	src   map[string]*srcLoad
}

type srcLoad struct {
	Calls    int64            `json:"calls"`
	Logins   int64            `json:"logins"`
	InFlight int              `json:"-"`
	MaxConc  int              `json:"max_concurrent"`
	Status   map[int]int64    `json:"status"`
	Paths    map[string]int64 `json:"paths"`
	BytesIn  int64            `json:"-"` // request bodies SANset sent
	BytesOut int64            `json:"-"` // answer bodies as written on the wire (after any gzip)
	perMin   map[int64]int64  // unix minute -> calls
	perSec   map[int64]int64  // unix second -> calls (peak rate)
	peakSec  int64
}

// NewMeter starts counting now.
func NewMeter() *Meter { return &Meter{start: time.Now(), src: map[string]*srcLoad{}} }

var (
	idLike   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F-]{27,}|\b[0-9]{6,}\b|[0-9a-f]{16}`)
	loginish = regexp.MustCompile(`(?i)token/acquire|/login|/session|aaaLogin|/oauth|/auth`)
)

// Wrap counts every request h serves for source.
func (m *Meter) Wrap(source string, h http.Handler) http.Handler {
	if m == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := idLike.ReplaceAllString(r.URL.Path, "{id}")
		login := loginish.MatchString(r.URL.Path)
		if r.Method == http.MethodPost && (strings.Contains(r.URL.Path, "nuova") || strings.Contains(r.URL.Path, "central-mgr")) {
			// UCS XML: every method is a POST to one path; the method is in the body.
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if i := bytes.IndexByte(body, ' '); i > 1 {
				path += " " + strings.TrimPrefix(string(body[:i]), "<")
			}
			login = bytes.HasPrefix(body, []byte("<aaaLogin"))
		}
		var reqBytes int64
		if r.Method == http.MethodPost && r.URL.Path == "/sdk" {
			// vSphere SOAP: one path; the method is the first element in the Body.
			body, _ := io.ReadAll(r.Body)
			reqBytes = int64(len(body))
			r.Body = io.NopCloser(bytes.NewReader(body))
			if m := soapMethodName(body); m != "" {
				path += " " + m
				login = m == "Login"
			}
		}
		if r.URL.Path == "/ins" && r.Header.Get("Authorization") != "" {
			// NX-API: a call with basic auth (no nxapi_auth cookie) is a full
			// AAA login on the switch; with the cookie it is not.
			login = true
		}
		now := time.Now()
		m.mu.Lock()
		s := m.src[source]
		if s == nil {
			s = &srcLoad{Status: map[int]int64{}, Paths: map[string]int64{}, perMin: map[int64]int64{}, perSec: map[int64]int64{}}
			m.src[source] = s
		}
		s.Calls++
		if login {
			s.Logins++
		}
		s.Paths[r.Method+" "+path]++
		s.perMin[now.Unix()/60]++
		sec := now.Unix()
		s.perSec[sec]++
		s.peakSec = max(s.peakSec, s.perSec[sec])
		if len(s.perSec) > 600 {
			for k := range s.perSec {
				if k < sec-300 {
					delete(s.perSec, k)
				}
			}
		}
		s.InFlight++
		s.MaxConc = max(s.MaxConc, s.InFlight)
		m.mu.Unlock()
		sw := &statusW{ResponseWriter: w, code: 200}
		h.ServeHTTP(sw, r)
		m.mu.Lock()
		s.BytesIn += max(reqBytes, r.ContentLength)
		s.BytesOut += sw.n
		s.InFlight--
		s.Status[sw.code]++
		m.mu.Unlock()
	})
}

type statusW struct {
	http.ResponseWriter
	code int
	n    int64
}

func (s *statusW) WriteHeader(c int) { s.code = c; s.ResponseWriter.WriteHeader(c) }

func (s *statusW) Write(b []byte) (int, error) {
	n, err := s.ResponseWriter.Write(b)
	s.n += int64(n)
	return n, err
}

// LoadReport is one source's counts for the JSON answer.
type LoadReport struct {
	Source        string           `json:"source"`
	Calls         int64            `json:"calls"`
	Logins        int64            `json:"logins"`
	LoginsPerHour float64          `json:"logins_per_hour"`
	PerMinuteAvg  float64          `json:"per_minute_avg"`
	PerMinutePeak int64            `json:"per_minute_peak"`
	PerSecondPeak int64            `json:"per_second_peak"`
	MaxConcurrent int              `json:"max_concurrent"`
	Status        map[int]int64    `json:"status"`
	TopPaths      map[string]int64 `json:"top_paths,omitempty"`
	BytesIn       int64            `json:"bytes_in"`  // request bodies received
	BytesOut      int64            `json:"bytes_out"` // answer bodies sent (wire bytes, after gzip)
}

// Report sums the counts. Minutes are whole minutes since the meter started.
func (m *Meter) Report(paths bool) []LoadReport {
	m.mu.Lock()
	defer m.mu.Unlock()
	mins := max(time.Since(m.start).Minutes(), 1)
	var out []LoadReport
	for name, s := range m.src {
		r := LoadReport{Source: name, Calls: s.Calls, Logins: s.Logins, PerMinuteAvg: float64(s.Calls) / mins,
			PerSecondPeak: s.peakSec, MaxConcurrent: s.MaxConc, Status: map[int]int64{},
			BytesIn: s.BytesIn, BytesOut: s.BytesOut}
		r.LoginsPerHour = float64(s.Logins) * 60 / mins
		for _, n := range s.perMin {
			r.PerMinutePeak = max(r.PerMinutePeak, n)
		}
		for k, v := range s.Status {
			r.Status[k] = v
		}
		if paths {
			r.TopPaths = map[string]int64{}
			for k, v := range s.Paths {
				r.TopPaths[k] = v
			}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

// Reset starts the count again (after warm-up, say).
func (m *Meter) Reset() {
	m.mu.Lock()
	m.start, m.src = time.Now(), map[string]*srcLoad{}
	m.mu.Unlock()
}

// Handler serves GET /load (add ?paths=1 for per-path counts) and POST /load/reset.
func (m *Meter) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/load", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Minutes float64      `json:"minutes"`
			Sources []LoadReport `json:"sources"`
		}{time.Since(m.start).Minutes(), m.Report(r.URL.Query().Get("paths") != "")})
	})
	mux.HandleFunc("/load/reset", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		m.Reset()
	})
	return mux
}

// soapMethodName is the vSphere method of a SOAP request body.
func soapMethodName(b []byte) string {
	i := bytes.Index(b, []byte("Body>"))
	if i < 0 {
		return ""
	}
	b = b[i+5:]
	j := bytes.IndexByte(b, '<')
	if j < 0 {
		return ""
	}
	b = b[j+1:]
	end := bytes.IndexAny(b, " >/")
	if end < 0 {
		return ""
	}
	name := string(b[:end])
	if k := strings.IndexByte(name, ':'); k >= 0 {
		name = name[k+1:]
	}
	return name
}
