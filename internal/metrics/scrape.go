package metrics

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Harvest exporters set on the Settings screen are scraped by the active
// collector when vmagent's scrape list cannot change live: GET /metrics
// only, once a minute, two at a time, and pushed with the labels vmagent
// would give them (honor_labels: Harvest's own labels win; job="harvest"
// and instance=host:port are added when missing).

// ScrapeTimeout bounds one exporter GET.
const ScrapeTimeout = 20 * time.Second

const maxScrapeBytes = 512 << 20

// ScrapeExporter reads one Harvest exporter. Lines SANset cannot read are
// skipped, not fatal: the samples come back with a *BadLines error (use
// errors.As; the samples are good). An answer with no readable line at all
// (an HTML page with 200, a proxy login) is a plain error.
func ScrapeExporter(ctx context.Context, hc *http.Client, target string, now time.Time) ([]Sample, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, ScrapeTimeout)
	defer cancel()
	u := target
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(u, "/")+"/metrics", nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "text/plain;version=0.0.4")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("%s: HTTP %d", target, resp.StatusCode)
	}
	cr := &countReader{r: io.LimitReader(resp.Body, maxScrapeBytes)}
	s, err := ParseExposition(cr, now, []Label{{"instance", target}, {"job", "harvest"}})
	var bl *BadLines
	if errors.As(err, &bl) && len(s) == 0 {
		return nil, cr.n, fmt.Errorf("%s: not Prometheus text (%d lines unreadable, first: %q)", target, bl.N, bl.First)
	}
	return s, cr.n, err
}

// BadLines says how many exposition lines were skipped. The samples
// returned with it are good.
type BadLines struct {
	N     int
	First string // the first bad line, cut to 120 bytes
}

func (b *BadLines) Error() string {
	return fmt.Sprintf("%d exposition lines SANset cannot read: left out (first: %q)", b.N, b.First)
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// ParseExposition reads Prometheus text format (and OpenMetrics: # EOF,
// timestamps in seconds, exemplars). Samples without their own timestamp
// get ts. add labels are set when the line lacks them. One line it cannot
// read (a raw newline inside a label value, a value like "N/A") is skipped
// and counted, never fatal: the error is then a *BadLines and the samples
// are the good lines.
func ParseExposition(r io.Reader, ts time.Time, add []Label) ([]Sample, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var out []Sample
	var bad *BadLines
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		s, err := parseLine(line, ts)
		if err != nil {
			if bad == nil {
				if len(line) > 120 {
					line = line[:120]
				}
				bad = &BadLines{First: line}
			}
			bad.N++
			continue
		}
		for _, a := range add {
			if !hasLabel(s.Labels, a.Name) {
				s.Labels = append(s.Labels, a)
			}
		}
		out = append(out, NewSample(s.Name, s.Value, s.Time, s.Labels...))
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	if bad != nil {
		return out, bad
	}
	return out, nil
}

func hasLabel(ls []Label, name string) bool {
	for _, l := range ls {
		if l.Name == name {
			return true
		}
	}
	return false
}

var errLine = errors.New("not a sample line")

func parseLine(line string, ts time.Time) (Sample, error) {
	s := Sample{Time: ts}
	i := 0
	for i < len(line) && isIdent(line[i]) {
		i++
	}
	if i == 0 {
		return s, errLine
	}
	s.Name = line[:i]
	if i < len(line) && line[i] == '{' {
		i++
		for {
			for i < len(line) && (line[i] == ' ' || line[i] == ',') {
				i++
			}
			if i < len(line) && line[i] == '}' {
				i++
				break
			}
			j := i
			for j < len(line) && isIdent(line[j]) {
				j++
			}
			if j == i || j+1 >= len(line) || line[j] != '=' || line[j+1] != '"' {
				return s, errLine
			}
			name := line[i:j]
			var v strings.Builder
			k := j + 2
			for ; k < len(line) && line[k] != '"'; k++ {
				if line[k] == '\\' && k+1 < len(line) {
					k++
					switch line[k] {
					case 'n':
						v.WriteByte('\n')
					default:
						v.WriteByte(line[k])
					}
					continue
				}
				v.WriteByte(line[k])
			}
			if k >= len(line) {
				return s, errLine
			}
			s.Labels = append(s.Labels, Label{name, v.String()})
			i = k + 1
		}
	}
	f := strings.Fields(line[i:])
	for k, x := range f { // OpenMetrics exemplar: value [ts] # {labels} value [ts]
		if x == "#" {
			f = f[:k]
			break
		}
	}
	if len(f) == 0 || len(f) > 2 {
		return s, errLine
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return s, errLine
	}
	s.Value = v
	if len(f) == 2 {
		t, ok := expoTime(f[1])
		if !ok {
			return s, errLine
		}
		s.Time = t
	}
	return s, nil
}

// expoTime reads a sample timestamp: milliseconds in Prometheus text,
// seconds (maybe with a fraction) in OpenMetrics. A value under 1e11 is
// taken as seconds (1e11 ms is 1973; 1e11 s is far future).
func expoTime(f string) (time.Time, bool) {
	if ms, err := strconv.ParseInt(f, 10, 64); err == nil {
		if ms < 1e11 && ms > -1e11 {
			return time.Unix(ms, 0), true
		}
		return time.UnixMilli(ms), true
	}
	v, err := strconv.ParseFloat(f, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(math.Round(v * 1000))), true
}
