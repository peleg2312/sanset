package main

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestShiftLine(t *testing.T) {
	for _, c := range []struct {
		in, want string
		d, limit int64
	}{
		{`{"metric":{"__name__":"x","a":"timestamps"},"values":[1,2],"timestamps":[1000,2000]}`,
			`{"metric":{"__name__":"x","a":"timestamps"},"values":[1,2],"timestamps":[1300,2300]}`, 300, 5000},
		// samples that would land after the limit are left out, values with them
		{`{"metric":{"__name__":"x"},"values":[1,2.5,3],"timestamps":[1000,2000,3000]}`,
			`{"metric":{"__name__":"x"},"values":[1,2.5],"timestamps":[1500,2500]}`, 500, 3000},
		{`{"metric":{"__name__":"x"},"values":[1],"timestamps":[1000]}`, ``, 500, 1000},
		{`{"metric":{"__name__":"y"},"values":[5],"timestamps":[7]}`, `{"metric":{"__name__":"y"},"values":[5],"timestamps":[7]}`, 0, 0},
	} {
		got, err := shiftLine([]byte(c.in), c.d, c.limit)
		if err != nil || string(got) != c.want {
			t.Errorf("shiftLine(%s, %d) = %s, %v", c.in, c.d, got, err)
		}
	}
	for _, bad := range []string{`{"metric":{}}`, `{"metric":{},"values":[1,2],"timestamps":[1]}`} {
		if _, err := shiftLine([]byte(bad), 1, 1<<40); err == nil {
			t.Errorf("%s passed", bad)
		}
	}
}

// TestMetricsSaveLoad saves from a fake VictoriaMetrics and loads into another
// 23 minutes later. The newest Aria VM sample was 5 minutes old at the save,
// so everything moves forward by 25 minutes (whole 5-minute steps, newest VM
// sample 3 minutes old) and the LUN sample that would land after now stays out.
func TestMetricsSaveLoad(t *testing.T) {
	saved := time.Date(2026, 12, 8, 10, 2, 0, 0, time.UTC)
	export := `{"metric":{"__name__":"sanset_vm_write_latency_ms","vm":"a"},"values":[1.5,2],"timestamps":[` +
		itoa(saved.Add(-10*time.Minute).UnixMilli()) + `,` + itoa(saved.Add(-5*time.Minute).UnixMilli()) + `]}` + "\n" +
		`{"metric":{"__name__":"lun_size","lun":"l"},"values":[8],"timestamps":[` + itoa(saved.Add(-time.Minute).UnixMilli()) + `]}` + "\n"
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/export" || r.URL.Query().Get("match[]") == "" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, export)
	}))
	defer src.Close()
	file := filepath.Join(t.TempDir(), "m.json.gz")
	if n, err := metricsSave(src.URL, file, 30*time.Minute, saved); err != nil || n != 2 {
		t.Fatalf("save: %d, %v", n, err)
	}
	var mu sync.Mutex
	var got bytes.Buffer
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/import" {
			mu.Lock()
			io.Copy(&got, r.Body)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer dst.Close()
	n, shift, err := metricsLoad(dst.URL, file, 2, saved.Add(23*time.Minute))
	if err != nil || n != 1 || shift != 25*time.Minute {
		t.Fatalf("load: %d series, shift %v, %v", n, shift, err)
	}
	want := map[string]string{
		"sanset_vm_write_latency_ms": itoa(saved.Add(15*time.Minute).UnixMilli()) + "," + itoa(saved.Add(20*time.Minute).UnixMilli()),
	}
	sc := bufio.NewScanner(&got)
	lines := 0
	for sc.Scan() {
		lines++
		l := sc.Text()
		for name, ts := range want {
			if strings.Contains(l, `"`+name+`"`) && !strings.Contains(l, `"timestamps":[`+ts+`]`) {
				t.Errorf("%s: %s, want timestamps %s", name, l, ts)
			}
		}
	}
	if lines != 1 || strings.Contains(got.String(), "lun_size") {
		t.Errorf("imported %d lines, want only the VM one", lines)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
