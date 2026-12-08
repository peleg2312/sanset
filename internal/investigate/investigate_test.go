package investigate

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

func TestParseWindow(t *testing.T) {
	loc := time.FixedZone("IST", 2*3600)
	// Thursday 2026-12-10 10:30 local.
	now := time.Date(2026, 12, 10, 10, 30, 0, 0, loc)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, loc) }
	cases := []struct {
		text     string
		from, to time.Time
		focus    *time.Time
		guessed  bool
	}{
		{"payroll slow since Tuesday, worst at 02:00", at(8, 0, 0), now, ptr(at(10, 2, 0)), false},
		{"db slow", now.Add(-3 * time.Hour), now, nil, true},
		{"slow for the last 6 hours", now.Add(-6 * time.Hour), now, nil, false},
		{"past 2 days", now.Add(-48 * time.Hour), now, nil, false},
		{"last hour", now.Add(-time.Hour), now, nil, false},
		{"yesterday the backups were slow", at(9, 0, 0), at(10, 0, 0), nil, false},
		{"slow last night", at(9, 20, 0), at(10, 8, 0), nil, false},
		{"this morning around 9am", at(10, 6, 0), at(10, 12, 0).Add(-90 * time.Minute), ptr(at(10, 9, 0)), false},
		{"between 01:00 and 03:00", at(10, 1, 0), at(10, 3, 0), nil, false},
		{"from 23:00 to 01:00", at(9, 23, 0), at(10, 1, 0), nil, false},
		{"between 1 and 3am", at(10, 1, 0), at(10, 3, 0), nil, false},
		{"on 2026-12-05 02:15 it was slow", at(5, 0, 0), at(6, 0, 0), ptr(at(5, 2, 15)), false},
		{"since 14:00", at(9, 14, 0), now, nil, false},
		{"at 02:00 the app froze", at(10, 1, 0), at(10, 3, 0), ptr(at(10, 2, 0)), false},
		{"slow at 22:10", at(9, 21, 10), at(9, 23, 10), ptr(at(9, 22, 10)), false},
		{"on monday", at(7, 0, 0), at(8, 0, 0), nil, false},
		{"slow since thursday", at(10, 0, 0), now, nil, false},
		{"last 90 days", now.Add(-MaxBack), now, nil, false},
		{"at 3 hosts", now.Add(-3 * time.Hour), now, nil, true},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			w := ParseWindow(c.text, now, loc)
			if !w.From.Equal(c.from) || !w.To.Equal(c.to) || w.Guessed != c.guessed {
				t.Errorf("window %v .. %v guessed %v, want %v .. %v guessed %v", w.From, w.To, w.Guessed, c.from, c.to, c.guessed)
			}
			if (w.Focus == nil) != (c.focus == nil) || w.Focus != nil && !w.Focus.Equal(*c.focus) {
				t.Errorf("focus %v, want %v", w.Focus, c.focus)
			}
		})
	}
}

func ptr(t time.Time) *time.Time { return &t }

func TestCheck(t *testing.T) {
	ev := []string{
		`{"Verdict":{"Title":"The array's front end is saturated: director FA-4D at 92%"},"WriteNow":11.9331,"Normal":1.5762,"Group":"SG_ORA_PROD","IOPS":51043}`,
		`Contention: SG_ORA_RAC rose x3.2, 10 min before; host esx-r01-08 cluster PROD-ORA`,
		`Window 2026-12-08 01:00 to 03:00 (worst 02:00)`,
	}
	cases := []struct {
		report  string
		numbers []string
		names   []string
	}{
		{"Director FA-4D is 92% busy.", nil, nil},
		{"Writes take 11.9 ms against a normal of 1.6 ms.", nil, nil},
		{"Writes take 12 ms.", nil, nil},
		{"SG_ORA_RAC rose 3.2x and drove 51k IOPS.", nil, nil},
		{"It was worst at 02:00 on esx-r01-08 in PROD-ORA.", nil, nil},
		{"Two of 3 hypotheses were ruled out (see T1, P2).", nil, nil},
		{"Writes take 47 ms on SG_ORA_PROD.", []string{"47 ms"}, nil},
		{"Latency was 5 ms.", []string{"5 ms"}, nil},
		{"Director FA-7C is 92% busy.", nil, []string{"FA-7C"}},
		{"The host esx-r09-99 is at 38%.", []string{"38%"}, []string{"esx-r09-99"}},
		{"It started at 04:30.", nil, []string{"04:30"}},
		{"Check naa.60000970000790041253300000000999 next.", nil, []string{"naa.60000970000790041253300000000999"}},
	}
	for _, c := range cases {
		t.Run(c.report, func(t *testing.T) {
			got := Check(c.report, ev)
			var nums, names []string
			for _, u := range got {
				nums = append(nums, u.Numbers...)
				names = append(names, u.Names...)
			}
			if fmt.Sprint(nums) != fmt.Sprint(c.numbers) && !(len(nums) == 0 && len(c.numbers) == 0) {
				t.Errorf("numbers %q, want %q", nums, c.numbers)
			}
			if fmt.Sprint(names) != fmt.Sprint(c.names) && !(len(names) == 0 && len(c.names) == 0) {
				t.Errorf("names %q, want %q", names, c.names)
			}
		})
	}
	// Sentences are reported one by one.
	got := Check("FA-4D is at 92%. It also hit 99%. Nothing else.", ev)
	if len(got) != 1 || !strings.Contains(got[0].Sentence, "99%") {
		t.Errorf("got %+v", got)
	}
}

type memStore struct {
	data []byte
	ver  int
	fail int // conflicts to answer first
}

func (m *memStore) Read(context.Context) ([]byte, string, error) {
	return m.data, fmt.Sprint(m.ver), nil
}
func (m *memStore) Write(_ context.Context, d []byte, v string) (string, error) {
	if m.fail > 0 {
		m.fail--
		m.ver++
		return "", incidents.ErrConflict
	}
	if v != fmt.Sprint(m.ver) {
		return "", incidents.ErrConflict
	}
	m.data, m.ver = d, m.ver+1
	return fmt.Sprint(m.ver), nil
}
func (m *memStore) Where() string { return "memory" }

func TestBook(t *testing.T) {
	ctx := context.Background()
	st := &memStore{fail: 2}
	b := &Book{Store: st}
	t0 := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	for i := 0; i < Keep+5; i++ {
		in := &Investigation{ID: fmt.Sprintf("INV-%02d", i), Created: t0.Add(time.Duration(i) * time.Minute), State: Done,
			Evidence: []Evidence{{ID: "P1", Text: strings.Repeat("x", 5000)}}}
		if err := b.Save(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	s2, err := (&Book{Store: st}).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Items) != Keep || s2.Items[0].ID != fmt.Sprintf("INV-%02d", Keep+4) {
		t.Fatalf("kept %d, first %s", len(s2.Items), s2.Items[0].ID)
	}
	if n := len(s2.Items[0].Evidence[0].Text); n > MaxEvidenceTx+4 {
		t.Errorf("evidence text kept %d bytes", n)
	}
	// Replace in place.
	in := *s2.Find("INV-10")
	in.State = Failed
	if err := b.Save(ctx, &in); err != nil {
		t.Fatal(err)
	}
	s3, _ := (&Book{Store: st}).Get(ctx)
	if s3.Find("INV-10").State != Failed || len(s3.Items) != Keep {
		t.Errorf("replace: %+v", s3.Find("INV-10"))
	}
	// Too big: the oldest go until it fits.
	big := &State{}
	for i := 0; i < Keep; i++ {
		ev := make([]Evidence, 40)
		for j := range ev {
			ev[j] = Evidence{ID: fmt.Sprint(j), Text: fmt.Sprintf("%x", time.Duration(i*1000+j).String()+strings.Repeat(fmt.Sprint(i*j), 300))}
		}
		big.Put(&Investigation{ID: fmt.Sprint(i), Created: t0.Add(time.Duration(i) * time.Minute), Evidence: ev})
	}
	out, err := Encode(big)
	if err != nil || len(out) > MaxDocBytes {
		t.Errorf("encoded %d bytes, err %v", len(out), err)
	}
}

// TestParseWindowClock: the site's real zone (Asia/Jerusalem) around
// midnight and on both DST change days, where an hour counted from midnight
// is not the clock time (Friday 2027-03-26 02:00 -> 03:00, Sunday
// 2027-10-31 02:00 -> 01:00).
func TestParseWindowClock(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Jerusalem")
	if err != nil {
		t.Skip("no zone data")
	}
	at := func(y int, mo time.Month, d, h, m int) time.Time { return time.Date(y, mo, d, h, m, 0, 0, loc) }
	cases := []struct {
		text     string
		now      time.Time
		from, to time.Time
	}{
		{"slow since 14:00", at(2027, 3, 26, 16, 0), at(2027, 3, 26, 14, 0), at(2027, 3, 26, 16, 0)},
		{"slow this morning", at(2027, 3, 26, 16, 0), at(2027, 3, 26, 6, 0), at(2027, 3, 26, 12, 0)},
		{"slow last night", at(2027, 3, 27, 10, 0), at(2027, 3, 26, 20, 0), at(2027, 3, 27, 8, 0)},
		{"slow since 09:00", at(2027, 10, 31, 10, 0), at(2027, 10, 31, 9, 0), at(2027, 10, 31, 10, 0)},
		{"this afternoon", at(2027, 10, 31, 19, 0), at(2027, 10, 31, 12, 0), at(2027, 10, 31, 18, 0)},
		{"slow last night", at(2027, 11, 1, 9, 0), at(2027, 10, 31, 20, 0), at(2027, 11, 1, 8, 0)},
		// Said at 23:30: tonight is this evening, last night the one before.
		{"slow tonight", at(2026, 12, 10, 23, 30), at(2026, 12, 10, 20, 0), at(2026, 12, 10, 23, 30)},
		{"slow tonight", at(2026, 12, 11, 0, 30), at(2026, 12, 10, 20, 0), at(2026, 12, 11, 0, 30)},
		{"slow last night", at(2026, 12, 10, 23, 30), at(2026, 12, 9, 20, 0), at(2026, 12, 10, 8, 0)},
		// Just after midnight: yesterday is the day that just ended.
		{"yesterday", at(2026, 12, 11, 0, 5), at(2026, 12, 10, 0, 0), at(2026, 12, 11, 0, 0)},
		{"since 23:30", at(2026, 12, 11, 0, 5), at(2026, 12, 10, 23, 30), at(2026, 12, 11, 0, 5)},
		{"between 01:00 and 03:00", at(2026, 12, 11, 2, 0), at(2026, 12, 11, 1, 0), at(2026, 12, 11, 2, 0)},
		{"between 23:00 and 01:00", at(2027, 1, 1, 0, 5), at(2026, 12, 31, 23, 0), at(2027, 1, 1, 0, 5)},
	}
	for _, c := range cases {
		w := ParseWindow(c.text, c.now, loc)
		if !w.From.Equal(c.from) || !w.To.Equal(c.to) {
			t.Errorf("%q at %s: %s .. %s, want %s .. %s", c.text, c.now.Format("Mon 01-02 15:04 MST"),
				w.From.In(loc).Format("01-02 15:04 MST"), w.To.In(loc).Format("01-02 15:04 MST"),
				c.from.Format("01-02 15:04 MST"), c.to.Format("01-02 15:04 MST"))
		}
	}
}
