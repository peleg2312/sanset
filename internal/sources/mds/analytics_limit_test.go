package mds

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"net/http/httptest"
)

func TestFlowQueriesAreBounded(t *testing.T) {
	for _, q := range []string{flowQuery("initiator"), flowQuery("target"), ITLQuery("initiator", "fc1/1", 10, "0x010000")} {
		if !strings.HasSuffix(q, fmt.Sprintf(" limit %d'", flowLimit)) {
			t.Errorf("query %q has no trailing limit", q)
		}
	}
}

func TestDALAvgNilWithoutIO(t *testing.T) {
	if v := (Flow{}).DALAvgMs(); v != nil {
		t.Errorf("no I/O: DAL %v, want nil", *v)
	}
	if v := (Flow{ReadIOs: 10, ReadDALUs: 5000}).DALAvgMs(); v == nil || *v != 0.5 {
		t.Errorf("DAL %v, want 0.5", v)
	}
}

// A reply with exactly the limit's rows was cut off: say so (partial), keep the rows.
func TestReadFlowsCapped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"values":{`)
	for i := 1; i <= flowLimit; i++ {
		if i > 1 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"%d":{"port":"fc1/1","vsan":"10","initiator_id":"0x%06x","target_id":"0x010100","total_read_io_count":"1","total_write_io_count":"1","total_read_io_time":"1","total_write_io_time":"1","total_read_io_initiation_time":"1","total_write_io_initiation_time":"1"}`, i, i)
	}
	b.WriteString("}}")
	name := "zz_capped_test.txt"
	if err := os.WriteFile("testdata/"+name, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove("testdata/" + name) })
	fs := &fakeSwitch{t: t, override: map[string]string{flowQuery("initiator"): name}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	flows, _, err := NewCollector(c, "").readFlows(context.Background())
	var pe *PartialError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "the limit") {
		t.Fatalf("err %v, want PartialError naming the limit", err)
	}
	if len(flows) < flowLimit {
		t.Errorf("%d flows kept, want at least %d", len(flows), flowLimit)
	}
}
