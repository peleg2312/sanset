package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// A warmed full-scale run takes about 6 minutes to fill VictoriaMetrics (the
// first Aria cycle waits for the next 5-minute boundary, the complete
// topology for collector.topology_gap). metrics-save keeps what a warm run
// stored; metrics-load puts it back into an empty VictoriaMetrics with every
// timestamp moved forward by whole 5-minute steps, so the newest sample is
// again at most 5 minutes old and source intervals stay on their boundaries.
// scripts/fullscale.sh uses both (docs/testing.md).

// snapHeader is the first line of a saved file.
type snapHeader struct {
	SavedMs int64  `json:"sansim_saved_ms"`
	Since   string `json:"since,omitempty"`
}

func runMetricsSave(args []string) {
	fs := flag.NewFlagSet("metrics-save", flag.ExitOnError)
	vm := fs.String("vm", "http://127.0.0.1:8428", "VictoriaMetrics URL")
	out := fs.String("out", "metrics.json.gz", "file to write (JSON lines, gzip)")
	since := fs.Duration("since", 30*time.Minute, "how far back to save")
	fs.Parse(args)
	t0 := time.Now()
	n, err := metricsSave(*vm, *out, *since, t0)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("metrics-save: %d series to %s in %v", n, *out, time.Since(t0).Round(time.Millisecond))
}

func metricsSave(vm, out string, since time.Duration, now time.Time) (int64, error) {
	q := url.Values{"match[]": {`{__name__=~".+"}`}, "start": {strconv.FormatInt(now.Add(-since).Unix(), 10)}, "end": {strconv.FormatInt(now.Unix(), 10)}}
	c := &http.Client{Timeout: 10 * time.Minute, Transport: &http.Transport{Proxy: nil}}
	resp, err := c.Get(vm + "/api/v1/export?" + q.Encode())
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("export: %s: %s", resp.Status, b)
	}
	tmp := out + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp)
	zw, _ := gzip.NewWriterLevel(f, gzip.BestSpeed)
	bw := bufio.NewWriterSize(zw, 1<<20)
	// The body goes through as it is; only the header line is ours.
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var n int64
	hdr, _ := json.Marshal(snapHeader{SavedMs: now.UnixMilli(), Since: since.String()})
	bw.Write(hdr)
	bw.WriteByte('\n')
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		bw.Write(line)
		bw.WriteByte('\n')
		n++
	}
	if err := sc.Err(); err != nil {
		f.Close()
		return 0, fmt.Errorf("export: %w", err)
	}
	if n == 0 {
		f.Close()
		return 0, fmt.Errorf("export: VictoriaMetrics at %s holds nothing from the last %v", vm, since)
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	return n, os.Rename(tmp, out)
}

func runMetricsLoad(args []string) {
	fs := flag.NewFlagSet("metrics-load", flag.ExitOnError)
	vm := fs.String("vm", "http://127.0.0.1:8428", "VictoriaMetrics URL")
	in := fs.String("in", "metrics.json.gz", "file metrics-save wrote")
	par := fs.Int("parallel", 4, "concurrent imports")
	fs.Parse(args)
	t0 := time.Now()
	n, shift, err := metricsLoad(*vm, *in, *par, t0)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("metrics-load: %d series from %s, moved %v forward, in %v", n, *in, shift, time.Since(t0).Round(time.Millisecond))
}

// shiftStep keeps every sample on the same place in its 5-minute interval.
const shiftStep = 5 * time.Minute

func metricsLoad(vm, in string, par int, now time.Time) (int64, time.Duration, error) {
	f, err := os.Open(in)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", in, err)
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	if !sc.Scan() {
		return 0, 0, fmt.Errorf("%s: empty", in)
	}
	var h snapHeader
	if err := json.Unmarshal(sc.Bytes(), &h); err != nil || h.SavedMs == 0 {
		return 0, 0, fmt.Errorf("%s: no sansim header (written by metrics-save?)", in)
	}
	age := now.Sub(time.UnixMilli(h.SavedMs))
	shift := max(0, age/shiftStep*shiftStep)
	c := &http.Client{Timeout: 10 * time.Minute, Transport: &http.Transport{Proxy: nil}}
	ch := make(chan []byte, par)
	var wg sync.WaitGroup
	var failed atomic.Value
	for w := 0; w < par; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range ch {
				if failed.Load() != nil {
					continue
				}
				r, err := c.Post(vm+"/api/v1/import", "application/json", bytes.NewReader(b))
				if err == nil {
					io.Copy(io.Discard, r.Body)
					r.Body.Close()
					if r.StatusCode/100 != 2 {
						err = fmt.Errorf("import: %s", r.Status)
					}
				}
				if err != nil {
					failed.Store(err)
				}
			}
		}()
	}
	var n int64
	var batch []byte
	for sc.Scan() {
		line, err := shiftLine(sc.Bytes(), shift.Milliseconds())
		if err != nil {
			close(ch)
			wg.Wait()
			return n, shift, err
		}
		batch = append(batch, line...)
		batch = append(batch, '\n')
		n++
		if len(batch) > 4<<20 {
			ch <- batch
			batch = nil
		}
	}
	if len(batch) > 0 {
		ch <- batch
	}
	close(ch)
	wg.Wait()
	if err := sc.Err(); err != nil {
		return n, shift, err
	}
	if err, _ := failed.Load().(error); err != nil {
		return n, shift, err
	}
	// Make the samples searchable at once (VictoriaMetrics flushes about every second).
	if r, err := c.Get(vm + "/internal/force_flush"); err == nil {
		r.Body.Close()
	}
	return n, shift, nil
}

var tsKey = []byte(`"timestamps":[`)

// shiftLine adds d milliseconds to each timestamp of one export line without
// decoding the rest: labels and values pass through byte for byte.
func shiftLine(line []byte, d int64) ([]byte, error) {
	if d == 0 {
		return line, nil
	}
	i := bytes.LastIndex(line, tsKey)
	if i < 0 {
		return nil, fmt.Errorf("export line without timestamps: %.80s", line)
	}
	start := i + len(tsKey)
	end := bytes.IndexByte(line[start:], ']')
	if end < 0 {
		return nil, fmt.Errorf("export line cut: %.80s", line)
	}
	end += start
	out := make([]byte, 0, len(line)+8)
	out = append(out, line[:start]...)
	for j, f := range bytes.Split(line[start:end], []byte{','}) {
		ts, err := strconv.ParseInt(string(bytes.TrimSpace(f)), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("timestamp %q: %w", f, err)
		}
		if j > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendInt(out, ts+d, 10)
	}
	return append(out, line[end:]...), nil
}
