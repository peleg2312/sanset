package api

// The stale mark on object pages (review F83, docs/freshness.md): a PowerMax
// storage group, pool, director, port, initiator group or masking view, and a
// PowerFlex object, carry the same stale line as their array or system, and
// their verdict is never a green tick on old numbers.

import (
	"net/url"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
)

// ObjStale says that the page's numbers are old: which source, how old.
type ObjStale struct {
	Type, Source string // unisphere unis04
	Object       string // the array or system the numbers are about
	AgeSeconds   *float64
	Note         string // the source's stale line
	Reason       string `json:",omitempty"`
}

// objStaleOf is the stale mark for an object page of kind with its query, nil
// when its numbers are fresh (or come from no source SANset ages).
func (f *freshnessResp) objStaleOf(kind string, q url.Values) *ObjStale {
	if f == nil {
		return nil
	}
	var typ, obj, src string
	switch {
	case strings.HasPrefix(kind, "pmax-"):
		typ, obj = config.TypeUnisphere, q.Get("array")
		if _, streams := f.Streams[obj]; streams {
			return nil // judged by its own stream (setStreams)
		}
		src = f.Arrays[obj]
	case strings.HasPrefix(kind, "pflex-"):
		typ, obj = config.TypePowerFlex, q.Get("system")
		src = f.PowerFlex[obj]
	default:
		return nil
	}
	if obj == "" || src == "" {
		return nil
	}
	for _, a := range f.Sources {
		if a.Type != typ || a.Name != src || !a.Stale {
			continue
		}
		note := a.Note
		if a.AgeSeconds != nil {
			note = staleLine(a, []string{obj})
		}
		return &ObjStale{Type: typ, Source: src, Object: obj, AgeSeconds: a.AgeSeconds, Note: note, Reason: a.Reason}
	}
	return nil
}

// markStale sets p.Stale and takes the green tick off a verdict read from
// old numbers: "?" (unknown) with the age, never "Normal".
func (p *ObjPage) markStale(st *ObjStale) {
	p.Stale = st
	if st == nil || p.Verdict.Tone != "ok" {
		return
	}
	age := "old"
	if st.AgeSeconds != nil {
		age = ageText(*st.AgeSeconds) + " old"
	}
	p.Verdict.Tone = "unknown"
	p.Verdict.Title = "Not known now: its numbers are " + age + " (" + sourceLabel[st.Type] + " " + st.Source + " not answering). " + p.Verdict.Title
}
