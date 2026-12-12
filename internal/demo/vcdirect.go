package demo

import (
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

// A vCenter read directly (a `vcenter` source, docs/vcenter.md) instead of
// through Aria: how SANset looks for VMs that come from vCenter. The demo
// configures one vcenter source, DirectSource, for DirectVC; while it is
// configured, Aria no longer reports that vCenter's VMs and hosts, their
// series carry the vcenter source as instance, they stay when Aria goes
// down, and the VM page's "Live, 20 s" panel answers for them. Every other
// vCenter stays on Aria: the two side by side, as a site that combines them.
// DirectVC holds app-host-cpu (the CPU ready case), so the CPU chart's worst
// 5 minutes show on a vCenter-fed VM.
const (
	DirectVC     = "vcsa-prod-03"
	DirectSource = "vcsa-prod-03"
)

// directOf is the vcenter source that reads vCenter vc, "" when none (Aria
// or no source has it).
func (m *Metrics) directOf(vc string) string {
	if vc != DirectVC {
		return ""
	}
	for _, s := range m.Sources {
		if s.Type == "vcenter" && s.Name == DirectSource {
			return s.Name
		}
	}
	return ""
}

// sourceOf is the source whose numbers a vCenter's VMs and hosts carry: its
// vcenter source when one reads it, else its Aria.
func (m *Metrics) sourceOf(vc string) string {
	if d := m.directOf(vc); d != "" {
		return d
	}
	return m.AriaOf(vc)
}

// vmOf finds a VM by vCenter and name.
func (m *Metrics) vmOf(vc, name string) (VMInfo, bool) {
	for _, v := range m.E.VMs {
		if v.VC == vc && v.Name == name {
			return v, true
		}
	}
	return VMInfo{}, false
}

// serveLiveVM is the collector's /ondemand/vcenter/vm: with check=1 only
// whether a vcenter source has the VM; else its last 5 minutes at 20 s, from
// the same made-up curves as its stored numbers (so the panel and the chart
// agree), with the 20-second wiggle a 5-minute average hides.
func (o *OnDemand) serveLiveVM(w http.ResponseWriter, r *http.Request, now float64) {
	q := r.URL.Query()
	vc, name := q.Get("vc"), q.Get("vm")
	src := o.M.directOf(vc)
	v, ok := o.M.vmOf(vc, name)
	if q.Get("check") != "" {
		answer(w, map[string]any{"Covered": ok && src != "", "Source": src})
		return
	}
	if !ok || src == "" {
		http.Error(w, vcenter.ErrNoVM.Error(), http.StatusNotFound)
		return
	}
	at := func(metric string, t float64) *float64 {
		sel := fmt.Sprintf(`%s{vm="%s"}`, metric, v.Name)
		for _, g := range o.M.series(metric, sel) {
			if g.labels["vc"] == vc {
				x := g.f(t)
				return &x
			}
		}
		return nil
	}
	// One 20-second sample: the average curve with a wiggle that averages
	// out over 5 minutes, latency now and then spiking (the worst 20 s).
	jig := func(p *float64, key string, t, spike float64) *float64 {
		if p == nil {
			return nil
		}
		f := 0.8 + 0.2*math.Sin(t/240+frac(key)*6) + 0.4*frac(fmt.Sprint(key, "n", int64(t/20)))
		if frac(fmt.Sprint(key, int64(t/20))) > 0.93 {
			f *= spike
		}
		x := math.Round(*p*f*100) / 100
		return &x
	}
	out := vcenter.LiveVM{VC: vc, VM: v.Name, MOID: fmt.Sprintf("vm-%d", 1000+h32(v.Name)%90000), Host: v.Host, Source: src}
	end := math.Floor(now/20) * 20
	disks := []vcenter.LiveDisk{{Disk: "scsi0:0", Datastore: "DS_" + v.Cluster}}
	for i := 0; i < min(v.RDMs, 3); i++ {
		disks = append(disks, vcenter.LiveDisk{Disk: fmt.Sprintf("scsi1:%d", i), RDM: fmt.Sprintf("rdm-%s-%02d", v.Name, i+1)})
	}
	win := 300.0
	if q.Get("window") == "1h" {
		win = 3600
	}
	for t := end - win + 20; t <= end; t += 20 {
		ts := time.Unix(int64(t), 0).UTC()
		for i := range disks {
			k := v.Name + disks[i].Disk
			share := 1.0 / float64(len(disks))
			scale := func(p *float64) *float64 {
				if p == nil {
					return nil
				}
				x := *p * share
				return &x
			}
			disks[i].Points = append(disks[i].Points, vcenter.LiveDiskPoint{T: ts,
				ReadMs: jig(at("sanset_vm_read_latency_ms", t), k+"r", t, 3), WriteMs: jig(at("sanset_vm_write_latency_ms", t), k+"w", t, 3),
				ReadIOPS: jig(scale(at("sanset_vm_read_iops", t)), k+"ri", t, 1.6), WriteIOPS: jig(scale(at("sanset_vm_write_iops", t)), k+"wi", t, 1.6),
				ReadKBps: jig(scale(at("sanset_vm_read_kbps", t)), k+"rk", t, 1.6), WriteKBps: jig(scale(at("sanset_vm_write_kbps", t)), k+"wk", t, 1.6)})
		}
		mem := 4096 * (1 + math.Floor(4*frac(v.Name+"mem")))
		act := mem * (0.2 + 0.5*frac(v.Name+"act")) * wobble(v.Name+"act", t)
		zero := 0.0
		out.Points = append(out.Points, vcenter.LivePoint{T: ts,
			CPUReadyPct: jig(at("sanset_vm_cpu_ready_pct", t), v.Name+"cr", t, 2.2), CPUPct: cap100(jig(at("sanset_vm_cpu_usage_pct", t), v.Name+"cu", t, 1.3)),
			MemActiveMB: &act, MemConMB: &mem, BalloonMB: &zero, SwappedMB: &zero})
	}
	out.Disks = disks
	answer(w, out)
}

func cap100(p *float64) *float64 {
	if p != nil && *p > 100 {
		x := 100.0
		return &x
	}
	return p
}
