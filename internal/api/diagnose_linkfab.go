package api

// Link-level fabric causes (docs/diagnosis.md; research: Cisco "Monitoring
// and alerting in SAN fabric with MDS 9000 and NDFC", "Understanding MDS
// congestion counters", the DIRL blog and the NX-API fpm reference):
//
//   - fab-link-reset: a link on the VM's path re-initialised (OLS, NOS, LRR
//     primitives, link failures, loss of sync or signal) 2 or more times in
//     the last hour without credit loss (credit-loss link resets are
//     fab-credit-loss). In-flight frames are lost and I/Os abort, but the port
//     is back within a second, so the 5-minute up/down poll never sees it.
//     sanset_mds_port_link_resets_total, _link_failures_total.
//   - fab-fec-degrading: FEC corrected blocks in the last hour 10x the port's
//     7-day hourly median and over 1,000, or any uncorrected block: the optic
//     or cable weakens; CRC errors and aborts come next (fab-crc, which
//     replaces it once it fires). sanset_mds_port_fec_{corrected,uncorrected}_total.
//   - fab-dirl-active: DIRL (NX-OS 8.5(1)+) holds a port of the VM's path
//     under 100 % of its rate now or in the last hour. With the FIs in NPV
//     mode every host-side port is an FI F port-channel: every server on that
//     FI is slowed, not only the slow one, while TxWait looks clean.
//     sanset_mds_port_dirl_rate_percent (only listed ports are stored).
//
// Every query is filtered to the VM's switch ports and their port-channel
// members (the counters are per physical link).

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// Limits (research file cisco.md, candidates 3, 5, 9).
const (
	resetWarn, resetBad = 1.0, 2.0    // link resets + failures in the last hour
	fecMin, fecTimes    = 1000.0, 10. // corrected blocks an hour: at least this, and this many times the 7-day hourly median
)

// linkNums is one port's link numbers over the last hour (the worst member
// of a port-channel, named in member).
type linkNums struct {
	resets, loss       float64
	fecOK, fecBad      float64
	fecNorm            float64
	hasFEC, hasNorm    bool
	dirl               float64 // lowest DIRL rate % in the hour; 0 when not listed
	dirlNow            bool    // still listed in the last 10 minutes
	member, fecMember  string
	dirlMember         string
	hasResets, hasDIRL bool
}

// linkChecks adds link resets, FEC and DIRL to the host-side and array-side
// switch ports. members: port-channel -> member ports (pcMembersOf).
func (s *Server) linkChecks(ctx context.Context, d *topology.VMDetail, members map[[2]string][]string, hops ...*DiagHop) {
	var sws, pts []string
	for _, h := range hops {
		if h == nil {
			continue
		}
		for _, it := range h.Items {
			sw, pt, _ := strings.Cut(it.Name, " ")
			sws, pts = append(sws, sw), append(pts, pt)
			for _, m := range members[[2]string{sw, pt}] {
				sws, pts = append(sws, sw), append(pts, m)
			}
		}
	}
	if len(sws) == 0 {
		return
	}
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
	key := func(l map[string]string) string { return l["instance"] + " " + l["port"] }
	by := "max by (instance, port) "
	var resets, fails, loss, fecOK, fecBad, fecNorm, dirlMin, dirlNow map[string]float64
	parallel(
		func() {
			resets, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_link_resets_total", sel, "1h")+")", key)
		},
		func() {
			fails, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_link_failures_total", sel, "1h")+")", key)
		},
		func() {
			loss, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_credit_loss_total", sel, "1h")+")", key)
		},
		func() {
			fecOK, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_fec_corrected_total", sel, "1h")+")", key)
		},
		func() {
			fecBad, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_fec_uncorrected_total", sel, "1h")+")", key)
		},
		// The usual hour: the median of the 15-minute steps, hourly over 7 days (x4).
		func() {
			fecNorm, _ = s.instant(ctx, by+"(quantile_over_time(0.5, "+counterStep("sanset_mds_port_fec_corrected_total", sel)+"[7d:1h]))", key)
		},
		func() {
			dirlMin, _ = s.instant(ctx, "min by (instance, port) (min_over_time(sanset_mds_port_dirl_rate_percent"+sel+"[1h]))", key)
		},
		func() {
			dirlNow, _ = s.instant(ctx, "min by (instance, port) (min_over_time(sanset_mds_port_dirl_rate_percent"+sel+"[10m]))", key)
		},
	)
	what := fiOfPort(d.Paths)
	for _, h := range hops {
		if h == nil {
			continue
		}
		for i := range h.Items {
			it := &h.Items[i]
			sw, pt, _ := strings.Cut(it.Name, " ")
			ports := append([]string{pt}, members[[2]string{sw, pt}]...)
			var n linkNums
			for _, p := range ports {
				k := sw + " " + p
				r, okR := resets[k]
				f, okF := fails[k]
				if okR || okF {
					n.hasResets = true
					if v := r + f; v > n.resets || n.member == "" {
						n.resets, n.member, n.loss = v, p, loss[k]
					}
				}
				if v, ok := fecOK[k]; ok {
					b := fecBad[k]
					if !n.hasFEC || v+1e6*b > n.fecOK+1e6*n.fecBad {
						n.fecOK, n.fecBad, n.fecMember = v, b, p
						n.fecNorm, n.hasNorm = fecNorm[k]*4, fecNorm != nil && linkHasKey(fecNorm, k)
					}
					n.hasFEC = true
				}
				if v, ok := dirlMin[k]; ok && (!n.hasDIRL || v < n.dirl) {
					_, still := dirlNow[k]
					n.dirl, n.dirlMember, n.dirlNow, n.hasDIRL = v, p, still, true
				}
			}
			added := false
			if n.hasResets {
				it.Checks = append(it.Checks, linkResetCheck(n, pt, what[it.Name]))
				added = true
			}
			if n.hasFEC {
				it.Checks = append(it.Checks, fecCheck(n, pt, what[it.Name]))
				added = true
			}
			if n.hasDIRL {
				it.Checks = append(it.Checks, dirlCheck(n, pt, what[it.Name], h.Key == "host-port"))
				added = true
			}
			if added {
				it.Status = worst(it.Checks)
			}
		}
	}
}

func linkHasKey(m map[string]float64, k string) bool { _, ok := m[k]; return ok }

// memberText: " (member fc1/5)" when the number is a port-channel member's.
func linkMember(member, port string) string {
	if member == "" || member == port {
		return ""
	}
	return " (member " + member + ")"
}

// linkResetCheck: link re-initialisations in the last hour. With credit
// loss on the same link they are the credit-loss recoveries (fab-credit-loss):
// shown, warn at most. Pure, for tests.
func linkResetCheck(n linkNums, port, what string) Check {
	v := n.resets
	c := limitCheck("Link resets, last hour", "count", &v, nil, resetWarn, resetBad)
	if c.State != "warn" && c.State != "bad" {
		return c
	}
	on := "the link"
	if what != "" {
		on = "the link to " + what
	}
	c.Note = fmt.Sprintf("%s re-initialised (OLS, NOS, LRR, link failure) %s in the hour%s: in-flight frames are lost each time", on, linkTimes(v), linkMember(n.member, port))
	if n.loss > 0 {
		c.State = "warn"
		c.Note += fmt.Sprintf("; %s credit-loss recoveries on it explain them", num(&n.loss))
	}
	return c
}

func linkTimes(v float64) string {
	if v == 1 {
		return "once"
	}
	return fmt.Sprintf("%s times", num(&v))
}

// fecCheck: FEC blocks corrected in the last hour against the port's usual
// hour; any uncorrected block is bad. Pure, for tests.
func fecCheck(n linkNums, port, what string) Check {
	v := n.fecOK
	c := Check{Label: "FEC corrected blocks, last hour", Unit: "count", Now: &v, Warn: fecMin, Bad: fecMin, State: "ok"}
	if n.hasNorm {
		norm := n.fecNorm
		c.Normal = &norm
	}
	times := v / math.Max(n.fecNorm, 1)
	on := "the link"
	if what != "" {
		on = "the link to " + what
	}
	switch {
	case n.fecBad >= 1:
		c.State = "bad"
		c.Note = fmt.Sprintf("%s: %s blocks FEC could not correct, %s corrected%s: the optic or cable is failing; CRC errors come next", on, num(&n.fecBad), num(&v), linkMember(n.fecMember, port))
	case v >= fecMin && n.hasNorm && times >= fecTimes:
		c.State = "bad"
		c.Note = fmt.Sprintf("%s: %.0fx the usual hour (%s)%s: the optic or cable is degrading; CRC errors come next", on, times, num(&n.fecNorm), linkMember(n.fecMember, port))
	case v >= fecMin && n.hasNorm && times >= 3:
		c.State = "warn"
		c.Note = fmt.Sprintf("%s: %.0fx the usual hour%s", on, times, linkMember(n.fecMember, port))
	}
	return c
}

// dirlCheck: the lowest rate DIRL allowed on the port in the last hour.
// Pure, for tests.
func dirlCheck(n linkNums, port, what string, hostSide bool) Check {
	v := n.dirl
	c := Check{Label: "DIRL rate limit (lowest, last hour)", Unit: "%", Now: &v, Warn: 100, Bad: 100, State: "ok"}
	if v >= 100 {
		return c
	}
	c.State = "bad"
	when := "now"
	if !n.dirlNow {
		when = "earlier in the hour (lifted since)"
	}
	who := "every device on the port"
	if hostSide && what != "" {
		who = "every host on " + what
	} else if hostSide {
		who = "every host behind the port"
	}
	c.Note = fmt.Sprintf("DIRL holds the port at %s of its rate %s%s: %s is slowed, not only the one the switch judged congested", pctText0(v), when, linkMember(n.dirlMember, port), who)
	return c
}

// pctText0 prints a 0-100 percentage.
func pctText0(v float64) string { return fmt.Sprintf("%.0f %%", v) }

// fabLinkVerdict rules in the link causes. Called after the switch port
// rules (credit loss, slow drain, CRC) and before the fabric path ones
// (diagnose_fabpath.go), which these explain.
func fabLinkVerdict(d *Diagnosis, slow bool, find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string)) {
	if !slow {
		return
	}
	type hit struct {
		side string
		it   *DiagItem
		c    *Check
	}
	pick := func(label string) *hit {
		var hs []hit
		for _, side := range []string{"host-port", "array-port"} {
			if it, c := find(side, label, "bad"); it != nil {
				hs = append(hs, hit{side, it, c})
			}
		}
		if len(hs) == 0 {
			return nil
		}
		sort.SliceStable(hs, func(i, j int) bool { return deref(hs[i].c.Now) > deref(hs[j].c.Now) })
		return &hs[0]
	}
	// DIRL: the lowest rate first.
	var dh *hit
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "DIRL rate limit", "bad"); it != nil && (dh == nil || deref(c.Now) < deref(dh.c.Now)) {
			dh = &hit{side, it, c}
		}
	}
	if dh != nil {
		sw, pt, _ := strings.Cut(dh.it.Name, " ")
		who := strings.TrimPrefix(dh.it.Sub, "to the ")
		if fi := fiIn(dh.c.Note); fi != "" {
			who = fi
		}
		title := fmt.Sprintf("%s is rate-limiting %s (%s) to %s (DIRL): every host on it is slowed, including this one", sw, pt, who, pctText0(deref(dh.c.Now)))
		if dh.side == "array-port" {
			title = fmt.Sprintf("%s is rate-limiting %s (%s) to %s (DIRL)", sw, pt, who, pctText0(deref(dh.c.Now)))
		}
		set(dh.side, "fab-dirl-active", title,
			fmt.Sprintf("The switch's Dynamic Ingress Rate Limiting judged a device on this port congested and cut the port's rate: %s. TxWait can look clean because DIRL removed the symptom; the I/O of everything behind the port waits instead.", dh.c.Note),
			"Find the congested device behind that port (Congestion page, flows on that port: the host reading more than its link drains) and fix it.",
			"If DIRL on shared FI uplinks hurts more than it helps, exclude them on the switch (fpm dirl exclude) and rely on FPIN to the hosts.")
	}
	if h := pick("FEC corrected blocks"); h != nil {
		if crc := findCheck(h.it, "CRC errors"); crc == nil || crc.State != "bad" {
			what := linkTo(h.c.Note, h.it.Sub)
			ratio := "FEC corrects " + num(h.c.Now) + " blocks an hour"
			if h.c.Normal != nil && *h.c.Normal > 0 && deref(h.c.Now) >= fecTimes**h.c.Normal {
				ratio = fmt.Sprintf("FEC corrects %.0fx more blocks than usual", deref(h.c.Now) / *h.c.Normal)
			}
			if strings.Contains(h.c.Note, "could not correct") {
				ratio += ", and some it cannot"
			}
			set(h.side, "fab-fec-degrading", fmt.Sprintf("Link %s (%s) is degrading: %s; CRC errors come next", h.it.Name, what, ratio),
				fmt.Sprintf("On 32G and 64G links FEC corrects bit errors before they become CRC errors. %s. The link still carries the I/O, retries and aborts start when FEC can no longer correct.", upFirst(h.c.Note)),
				fmt.Sprintf("Clean or replace the optic and the patch cable on %s (toward %s, both ends) in a change window, before it fails.", linkWhere(h.it.Name, h.c.Note), what),
				fmt.Sprintf("Read the optics' Rx power on the Optics page (%s); watch its FEC and CRC counters on the port's page over the next hours.", h.it.Name))
		}
	}
	if h := pick("Link resets"); h != nil {
		set(h.side, "fab-link-reset", fmt.Sprintf("%s (%s) re-initialised %s in the last hour", h.it.Name, linkTo(h.c.Note, h.it.Sub), linkTimes(deref(h.c.Now))),
			fmt.Sprintf("The link resets itself (%s). Each reset loses the frames in flight, so I/Os abort and are retried after a timeout, while the port is back up before the 5-minute poll could see it down.", h.c.Note),
			fmt.Sprintf("Check and replace the optic and cable at both ends of %s (toward %s): Optics page for Rx power, then watch the link resets on the port's page stay flat.", linkWhere(h.it.Name, h.c.Note), linkTo(h.c.Note, h.it.Sub)),
			"Read the attached device's logs (FI or array port) for link-down events at the same times; if the resets continue with new optics, move the link to another port.")
	}
}

// fiIn: the FI named in a DIRL note ("every host on FI-A ucs-03 ...").
func fiIn(note string) string {
	_, x, ok := strings.Cut(note, "every host on ")
	if !ok {
		return ""
	}
	x, _, _ = strings.Cut(x, " is slowed")
	return x
}

// linkTo: what the link leads to, from a check note ("the link to FI-A
// ucs-03 ..."), else the item's subtitle.
func linkTo(note, sub string) string {
	if _, x, ok := strings.Cut(note, "the link to "); ok {
		for _, end := range []string{" re-initialised", ": "} {
			if i := strings.Index(x, end); i > 0 {
				return x[:i]
			}
		}
	}
	return strings.TrimPrefix(sub, "to the ")
}

// linkWhere: the port, with the member the counter is on ("mds-a-01
// port-channel104, member fc1/9") when the note names one.
func linkWhere(item, note string) string {
	if _, m, ok := strings.Cut(note, "(member "); ok {
		m, _, _ = strings.Cut(m, ")")
		return item + ", member " + m
	}
	return item
}
