package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every sum over Harvest's LUN or volume counters keeps one series per LUN
// first (naPerLUN, naPerVol): the same LUN arrives twice from two scrapers
// or after a Harvest exporter restart on another port. Checked on
// VictoriaMetrics v1.158: 100 IOPS on one LUN from instance :12990 and
// :12991 plus 50 on another gave 250 by volume; with naPerLUN, 150.
func TestHarvestSumsDedupPerLUN(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	sumRE := regexp.MustCompile(`\bsum(\s+by\s*\([^)]*\))?\s*\(`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") || !sumRE.MatchString(line) {
				continue
			}
			for _, m := range []string{"lun_total_ops", "lun_read_ops", "lun_write_ops", "volume_total_ops", "volume_read_ops", "volume_write_ops"} {
				if strings.Contains(line, m) {
					n++
					if !strings.Contains(line, "naPerLUN(") && !strings.Contains(line, "naPerVol(") {
						t.Errorf("%s:%d sums %s without naPerLUN/naPerVol: %s", f, i+1, m, strings.TrimSpace(line))
					}
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no Harvest sum found: the scan is broken")
	}
}

// Ask's NetApp volume chart passes the query checker with the LUN labels.
func TestHarvestDedupPassesChecker(t *testing.T) {
	for _, q := range []string{
		"sum by (cluster, svm, volume) (" + naPerLUN(`lun_total_ops{cluster="c1",volume="v1"}`) + ")",
		"sum by (cluster, volume) (" + naPerVol(`quantile_over_time(0.95, volume_total_ops{cluster=~"c1",volume=~"v1"}[1h])`) + ")",
	} {
		if _, err := checkQuery(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}
