package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// One VM's number is max over its series, never a sum: two Aria sources may
// report the same vCenter (an Aria migration, both nodes of one cluster
// configured as sources), and a sum showed that VM's IOPS twice.
func TestVMNumbersNotSummedPerVM(t *testing.T) {
	bad := regexp.MustCompile(`sum by \(vc, vm\)|sum\((avg|quantile|max|last)_over_time\([^"]*sanset_vm_|"sum\("\s*\+\s*avg\("sanset_vm_`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if bad.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
				t.Errorf("%s:%d sums a VM's series: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
