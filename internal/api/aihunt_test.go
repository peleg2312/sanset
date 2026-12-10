package api

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/peleg2312/sanset/internal/config"
)

// A tool answer built while SANset cannot read source ages must say so
// (it used to stay silent, which read as "all fresh").
func TestStaleNoteUnknownFreshness(t *testing.T) {
	s := &Server{Metrics: &VMClient{}}
	s.freshCache.get("all", func() (*freshnessResp, error) { return &freshnessResp{Error: "metrics store not answering"}, nil })
	if n := s.staleNote(context.Background(), []string{config.TypeAria}); !strings.Contains(n, "could not read how old") {
		t.Fatalf("note: %q", n)
	}
	s.freshCache.reset()
	s.freshCache.get("all", func() (*freshnessResp, error) { return &freshnessResp{}, nil })
	if n := s.staleNote(context.Background(), []string{config.TypeAria}); n != "" {
		t.Fatalf("fresh: %q", n)
	}
	if n := (&Server{}).staleNote(context.Background(), []string{config.TypeAria}); n != "" {
		t.Fatalf("no metrics store: %q", n)
	}
}

// Cutting a Hebrew answer at 48 KB must not split a letter.
func TestCutBytesUTF8(t *testing.T) {
	b := []byte(strings.Repeat("שלום", 100))
	for n := 1; n < 40; n++ {
		if c := cutBytes(b, n); !utf8.Valid(c) || len(c) > n {
			t.Fatalf("n=%d: valid=%v len=%d", n, utf8.Valid(c), len(c))
		}
	}
	if string(cutBytes([]byte("abc"), 10)) != "abc" {
		t.Fatal("short input changed")
	}
}

// AI off (api.ai.off) means no model for any feature, including the ones
// that do not ask aiOn (patterns, investigations, runbooks, rollouts, explain).
func TestAssistantNilWhenOff(t *testing.T) {
	s := &Server{AI: NewAssistant(&fakeModel{})}
	if s.assistant() == nil || s.aiModel() == nil {
		t.Fatal("assistant missing")
	}
	s.aiConf = &config.AI{Off: true}
	if s.assistant() != nil || s.aiModel() != nil || s.aiOn(FeatAsk) {
		t.Fatal("model still offered with AI off")
	}
}

// A step naming more LUNs than are checked says so, and is never "safe".
func TestLunStepOverLimit(t *testing.T) {
	s, _ := aiDemo(t)
	tt, _ := s.Snaps.Get()
	naas := make([]string, maxPlanLUNs+5)
	for i := range naas {
		naas[i] = "60000970000197900000000000000000"[:20] + strings.Repeat("0", 12-len(strconv.Itoa(i))) + strconv.Itoa(i)
	}
	v, f, ls, err := s.lunStep(context.Background(), tt, naas)
	if err != nil || v == "safe" || len(ls) != maxPlanLUNs || !strings.Contains(strings.Join(f, " "), "only the first 2,000 were checked") {
		t.Fatalf("%q %q %d %v", v, f, len(ls), err)
	}
}
