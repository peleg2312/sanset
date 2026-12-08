package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Display-ready fields for the list cells (VM list, LUN list, OpenShift volumes): the
// browser only draws them. Each list row used to derive its colour, its normal and
// its 24 h line in JavaScript, per cell and per render.

// slowFloorMs: a latency at or over this is never shown as fine, whatever its
// normal (a chronically slow LUN or VM is still worth an eye).
const slowFloorMs = 20

// Spark line box: the list cells draw it 96 x 22 and stretch it to the cell.
const lineW, lineH = 96, 22

// dress fills the display fields from the numbers: WState and RState (crit,
// warn, ok), Normal with NormalDays (the 4-week WriteNormal, else the median
// of the 24 h line), and Line, the SVG path of Spark.
func (st *VMStat) dress() {
	if st == nil {
		return
	}
	st.Normal, st.NormalDays = nil, 0
	if st.WriteNormal != nil && *st.WriteNormal > 0 {
		st.Normal, st.NormalDays = st.WriteNormal, 28
	} else if m, ok := medianOf(st.Spark); ok {
		st.Normal, st.NormalDays = &m, 1
	}
	st.WState = cellState(st.Write, st.Normal)
	st.RState = cellState(st.Read, st.ReadNormal)
	// Red follows the slow rule every other screen uses (the VM page, the
	// slow list, the diagnosis): against the 4-week normal, or on the 5 ms
	// mark alone while there is none. Without this, the first days after
	// install the list showed amber "x1.0" (against its 24 h median) for a
	// VM the "VMs slow now" tile counts and its own page calls Slow.
	if isSlow(st.Write, posOrNil(st.WriteNormal)) {
		st.WState = "crit"
	}
	if isSlow(st.Read, posOrNil(st.ReadNormal)) {
		st.RState = "crit"
	}
	st.Line = sparkPath(st.Spark, lineW, lineH)
}

// posOrNil is p when it is above zero, else nil (a zero normal is no normal).
func posOrNil(p *float64) *float64 {
	if p == nil || *p <= 0 {
		return nil
	}
	return p
}

// dressAll dresses every stat; ?slim=1 (the lists) then leaves out the raw 24 h
// points, which only Line needs.
func dressAll(out map[string]*VMStat, r *http.Request) {
	slim := r.URL.Query().Get("slim") == "1"
	for _, st := range out {
		st.dress()
		if slim {
			st.Spark = nil
		}
	}
}

// cellState is the one colour rule for a latency cell: crit = slow by the API's
// rule, warn = drifting from normal, or at or over slowFloorMs even when that is
// its normal; "" when there is no number.
func cellState(now, normal *float64) string {
	if now == nil {
		return ""
	}
	v, n := *now, 0.0
	if normal != nil && *normal > 0 {
		n = *normal
	}
	st := "ok"
	if n > 0 {
		l := lim()
		switch {
		case v >= l.SlowMs && v >= l.SlowRatio*n:
			st = "crit"
		case v >= l.SlowMs/2 && v >= 1.5*n:
			st = "warn"
		}
	}
	if st == "ok" && v >= slowFloorMs {
		st = "warn"
	}
	return st
}

// medianOf is the upper median (the element at len/2 when sorted), as the UI had it.
func medianOf(v []float64) (float64, bool) {
	if len(v) == 0 {
		return 0, false
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2], true
}

// sparkPath is the SVG path of a 24 h line in a w x h box: the scale runs from
// min(points, 0) to max(points, 1), 2 px in from the top and bottom. Fewer than
// two points: "".
func sparkPath(pts []float64, w, h float64) string {
	if len(pts) < 2 {
		return ""
	}
	hi, lo := 1.0, 0.0
	for _, p := range pts {
		hi, lo = max(hi, p), min(lo, p)
	}
	span := hi - lo
	if span == 0 {
		span = 1
	}
	sx := w / float64(len(pts)-1)
	var b strings.Builder
	b.Grow(len(pts) * 12)
	for i, p := range pts {
		if i == 0 {
			b.WriteByte('M')
		} else {
			b.WriteByte('L')
		}
		b.WriteString(strconv.FormatFloat(float64(i)*sx, 'f', 1, 64))
		b.WriteByte(',')
		b.WriteString(strconv.FormatFloat(h-2-(p-lo)/span*(h-4), 'f', 1, 64))
	}
	return b.String()
}
