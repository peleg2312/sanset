package metrics

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestParseExpositionTolerant: one line SANset cannot read is skipped and
// counted; the rest of the exporter's answer is kept (sansim -fault
// ontap-bad-line). OpenMetrics shapes are read.
func TestParseExpositionTolerant(t *testing.T) {
	now := time.UnixMilli(5000)
	for _, c := range []struct {
		name string
		in   string
		keys []string // Key() and ms of each sample
		bad  int
	}{
		{"raw newline in a label value", "lun_labels{cluster=\"c1\",comment=\"line one\nline two\"} 1\nvolume_size{cluster=\"c1\"} 2\n",
			[]string{`volume_size{cluster="c1"} 5000`}, 2},
		{"N/A value", "lun_size{lun=\"a\"} N/A\nlun_size{lun=\"b\"} 3\n", []string{`lun_size{lun="b"} 5000`}, 1},
		{"OpenMetrics: seconds, fraction, exemplar, EOF", "# TYPE x gauge\nx{a=\"1\"} 1 1700000000\ny 2 1700000000.5\nz_total 3 # {trace_id=\"q\"} 1 1700000000\n# EOF\n",
			[]string{`x{a="1"} 1700000000000`, `y 1700000000500`, `z_total 5000`}, 0},
		{"HELP and TYPE only", "# HELP lun_size x\n# TYPE lun_size gauge\n", nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := ParseExposition(strings.NewReader(c.in), now, nil)
			var bl *BadLines
			if c.bad == 0 && err != nil || c.bad > 0 && (!errors.As(err, &bl) || bl.N != c.bad) {
				t.Fatalf("err %v, want %d bad lines", err, c.bad)
			}
			if len(s) != len(c.keys) {
				t.Fatalf("%d samples, want %d", len(s), len(c.keys))
			}
			for i, x := range s {
				if got := x.Key() + " " + strconv.FormatInt(x.Time.UnixMilli(), 10); got != c.keys[i] {
					t.Errorf("%d: %s, want %s", i, got, c.keys[i])
				}
			}
		})
	}
}

// TestScrapeExporterPartial: an exporter with one bad line still gives its
// samples (with *BadLines); an HTML page with 200 is an error.
func TestScrapeExporterPartial(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	body = "lun_labels{cluster=\"c1\",lun=\"a\"} 1\nlun_labels{cluster=\"c1\",lun=\"b} 1\n"
	s, _, err := ScrapeExporter(context.Background(), srv.Client(), host, time.Unix(60, 0))
	var bl *BadLines
	if len(s) != 1 || !errors.As(err, &bl) || bl.N != 1 {
		t.Fatalf("partial: %d samples, err %v", len(s), err)
	}
	body = "<html><body>Please sign in</body></html>\n"
	s, _, err = ScrapeExporter(context.Background(), srv.Client(), host, time.Unix(60, 0))
	if len(s) != 0 || err == nil || !strings.Contains(err.Error(), "not Prometheus text") {
		t.Fatalf("html: %d samples, err %v", len(s), err)
	}
}
