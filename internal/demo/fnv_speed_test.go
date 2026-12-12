package demo

import (
	"hash/fnv"
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
)

// TestFNVByHand: the hand-written FNV-1a gives hash/fnv's numbers (the demo's
// made-up metrics must not change).
func TestFNVByHand(t *testing.T) {
	ref := func(s string) uint32 { f := fnv.New32a(); f.Write([]byte(s)); return f.Sum32() }
	for _, s := range []string{"", "a", "vm-0001w", "SG_ORA_RAC" + "io", "ünïcode"} {
		if h32(s) != ref(s) {
			t.Fatalf("h32(%q)", s)
		}
		for _, n := range []int64{0, 7, -3, 5904123, 1<<40 + 17} {
			if got, want := fnvAddInt(fnvAdd(fnvOffset32, s), n), ref(s+strconv.FormatInt(n, 10)); got != want {
				t.Fatalf("fnvAddInt(%q, %d) = %d, want %d", s, n, got, want)
			}
		}
	}
}

// TestRound4: round4 gives the text round trip's number for every value.
func TestRound4(t *testing.T) {
	slow := func(v float64) float64 { r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 4, 64), 64); return r }
	vals := []float64{0, -0.0, 1, -1, 0.00005, -0.00005, 0.00015, 0.12345, 2.5e-5, 1e7 + 0.00005, 123456.78905, 1e9, -3.99995, math.Inf(1), math.Inf(-1)}
	r := rand.New(rand.NewPCG(1, 2))
	for range 2_000_000 {
		e := r.IntN(14) - 6
		vals = append(vals, (r.Float64()*2-1)*math.Pow(10, float64(e)))
	}
	for range 200_000 { // near half steps
		vals = append(vals, (float64(r.IntN(1e9))+0.5)/1e4, (float64(r.IntN(1e6))+0.5)/1e4+1e-13)
	}
	for _, v := range vals {
		if got, want := round4(v), slow(v); got != want || math.Signbit(got) != math.Signbit(want) {
			t.Fatalf("round4(%v) = %v, want %v", v, got, want)
		}
	}
	if !math.IsNaN(round4(math.NaN())) {
		t.Fatal("NaN")
	}
}

// TestWobbleH: the hashed forms give the same numbers as the keyed ones.
func TestWobbleH(t *testing.T) {
	m := &Metrics{}
	for _, name := range []string{"web-017", "ora-prod-db01", "x"} {
		v := VMInfo{Name: name, IOPS: 1234}
		hw, hi := vmHashes(name)
		for _, at := range []float64{1.7e9, 1.7e9 + 299, 1.7e9 + 301, 1.8e9 + 12345.6} {
			if a, b := wobble(name+"w", at), wobbleH(hw, at); a != b {
				t.Fatalf("wobble %v %v", a, b)
			}
			if a, b := wobble(name+"i", at), wobbleH(hi, at); a != b {
				t.Fatalf("wobble i %v %v", a, b)
			}
			want := v.IOPS * (0.6*wobble(name+"w", at) + 0.4*wobble(name+"i", at)) * m.vmRise(v, at)
			if got := m.vmIOPS(v, at); got != want {
				t.Fatalf("vmIOPS %v %v", got, want)
			}
		}
	}
}

// TestFracN: the QoS planner's pre-hashed name gives frac3's numbers.
func TestFracN(t *testing.T) {
	for _, a := range []string{"", "pf-app-001", "na-sql-12", "ora-prod-db71"} {
		for _, b := range []string{"dh", "mx", "lat"} {
			for d := -1; d < 70; d++ {
				c := strconv.Itoa(d)
				if dayStr(d) != c {
					t.Fatalf("dayStr(%d) = %q", d, dayStr(d))
				}
				if got, want := fracN(fnvStr(fnvOff, a), b, c), frac3(a, b, c); got != want {
					t.Fatalf("fracN(%q,%q,%q) = %v, want %v", a, b, c, got, want)
				}
			}
		}
	}
}

// TestSumSharesSame: the group sum's shared digits give vmIOPSH's numbers.
func TestSumSharesSame(t *testing.T) {
	m := &Metrics{E: &Estate{}}
	var ss []vmShare
	for i, n := range []string{"pf-app-001", "na-sql-12", "ora-prod-db71", "x"} {
		s := vmShare{v: VMInfo{Name: n, IOPS: float64(100 + 37*i)}, w: 1 / float64(i+1)}
		s.hw, s.hi = vmHashes(n)
		ss = append(ss, s)
	}
	for _, at := range []float64{0, 1, 299, 300, 1.7e9, 1.7e9 + 123.4, 1.76e9 + 86399} {
		want := 0.0
		for _, s := range ss {
			want += s.w * m.vmIOPSH(s.v, s.hw, s.hi, at)
		}
		if got := sumShares(m, ss, at); got != want {
			t.Fatalf("t=%v: sumShares %v, want %v", at, got, want)
		}
	}
}
