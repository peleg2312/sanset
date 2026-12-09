package sim

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func TestVMLimitFaultModes(t *testing.T) {
	var names []string
	for i := 0; i < 600; i++ {
		names = append(names, regexp.QuoteMeta(fmt.Sprintf("prd-app-%04d.dc1.corp.example.com", i)))
	}
	long := "max by (vc, vm) (x{vm=~" + strconv.Quote(strings.Join(names, "|")) + "})"
	ctx := context.Background()
	at := time.Unix(60, 0)

	// vm-query-len: a raw long query is refused as VictoriaMetrics does...
	ps, _ := vmProxy(t, FaultVMQueryLen)
	nocut := &metrics.VMClient{URL: ps.URL, MaxQueryLen: -1}
	if _, err := nocut.QueryRange(ctx, long, at, at, time.Minute); err == nil || !strings.Contains(err.Error(), "too long query") {
		t.Fatalf("raw long query: err %v", err)
	}
	// ...and SANset's client cuts it into parts that go through.
	if _, err := (&metrics.VMClient{URL: ps.URL}).QueryRange(ctx, long, at, at, time.Minute); err != nil {
		t.Fatalf("cut query: %v", err)
	}
	// A short query is untouched.
	if s, err := nocut.QueryRange(ctx, "x", at, at, time.Minute); err != nil || len(s) != 1 {
		t.Fatalf("short query: %v %v", s, err)
	}

	// vm-html-200: a readable reason, not "invalid character '<'".
	ps, _ = vmProxy(t, FaultVMHTML200)
	_, err := (&metrics.VMClient{URL: ps.URL}).QueryRange(ctx, "x", at, at, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "web page") {
		t.Fatalf("html: err %v", err)
	}
}
