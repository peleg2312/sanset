// Package metrics moves samples from collectors to vmagent: Prometheus text
// with explicit SOURCE timestamps, a last-value store for re-emitting, and
// the collector's own pull metrics.
package metrics

import (
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Label is one name="value" pair.
type Label struct{ Name, Value string }

// Sample is one value of one series at its source time.
type Sample struct {
	Name   string
	Labels []Label
	Value  float64
	Time   time.Time // source timestamp (no-gap rule 2), never collection time

	series string // when set, the series text (name{labels}); Labels is then empty (LastValues.Reemit)
}

// NewSample sorts labels so Key is stable.
func NewSample(name string, value float64, ts time.Time, labels ...Label) Sample {
	sort.Slice(labels, func(i, j int) bool { return labels[i].Name < labels[j].Name })
	return Sample{Name: name, Labels: labels, Value: value, Time: ts}
}

// L builds a label.
func L(name, value string) Label { return Label{name, value} }

// Key identifies the series (name and labels), not the sample.
func (s Sample) Key() string {
	if s.series != "" {
		return s.series
	}
	var b strings.Builder
	s.writeSeries(&b)
	return b.String()
}

func (s Sample) writeSeries(b *strings.Builder) {
	if s.series != "" {
		b.WriteString(s.series)
		return
	}
	b.WriteString(s.Name)
	if len(s.Labels) == 0 {
		return
	}
	b.WriteByte('{')
	for i, l := range s.Labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l.Name)
		b.WriteString(`="`)
		b.WriteString(escape(l.Value))
		b.WriteByte('"')
	}
	b.WriteByte('}')
}

// AppendText writes the sample as one Prometheus exposition line with a millisecond timestamp.
func (s Sample) AppendText(b *strings.Builder) {
	s.writeSeries(b)
	b.WriteByte(' ')
	b.WriteString(strconv.FormatFloat(s.Value, 'g', -1, 64))
	b.WriteByte(' ')
	b.WriteString(strconv.FormatInt(s.Time.UnixMilli(), 10))
	b.WriteByte('\n')
}

var escaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escape(v string) string { return escaper.Replace(v) }

// VCKey is the key a vCenter name is matched by across sources: lower case,
// without the domain ("vc01.corp.local" and "VC01" are one vCenter), but an
// IP address whole ("10.1.1.5" and "10.2.2.6" are two, not both "10").
func VCKey(vc string) string {
	vc = strings.ToLower(strings.TrimSpace(vc))
	if net.ParseIP(vc) != nil {
		return vc
	}
	vc, _, _ = strings.Cut(vc, ".")
	return vc
}
