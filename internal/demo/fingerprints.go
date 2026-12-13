package demo

import (
	"net/http"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/weakmap"
)

// Workload fingerprints for the demo (docs/fingerprints.md): the fake
// collector serves /fingerprints.json and /fingerprints/object from the real
// engine, run over 5 weeks of made-up hourly history (fingerprint.Workload)
// for every storage group, PowerFlex volume and NetApp LUN of the estate and
// a sample of the VMs. Planted on purpose:
//   - the ransomware "signal" storage group: a burst of big, unreducible writes since about 02:00;
//   - a storage group's nightly backup moved 3 hours later, two days ago;
//   - a PowerFlex volume with a new application on it (large reads), since yesterday;
//   - a NetApp LUN gone quiet this morning;
//   - a VM with a new application since yesterday.

// demoFPVMs and demoFPLUNs cap the VMs and NetApp LUNs fingerprinted in the
// demo (the browser runs it on one thread); every storage group and
// PowerFlex volume is in.
const (
	demoFPVMs  = 600
	demoFPLUNs = 800
)

type fpDemo struct {
	mu   sync.Mutex
	eng  *fingerprint.Engine
	hour time.Time
	// Planted names the planted objects (tests).
	planted map[fingerprint.Key]string
}

var fpDemos weakmap.Map[Metrics, *fpDemo] // not kept past its Metrics

// FingerprintEngine is the demo's engine, run for the current hour.
func (m *Metrics) FingerprintEngine() *fingerprint.Engine {
	d := fpDemos.LoadOrStore(m, &fpDemo{})
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Unix(int64(m.now()), 0)
	if d.eng != nil && now.Truncate(time.Hour).Equal(d.hour) {
		return d.eng
	}
	d.eng, d.planted = m.fingerprints(now)
	d.hour = now.Truncate(time.Hour)
	return d.eng
}

// FingerprintPlanted lists the planted objects and their case.
func (m *Metrics) FingerprintPlanted() map[fingerprint.Key]string {
	m.FingerprintEngine()
	d, _ := fpDemos.Load(m)
	return d.planted
}

type fpObj struct {
	k                 fingerprint.Key
	group             string
	w                 fingerprint.Workload
	split, rnd, unred bool
}

func (m *Metrics) fingerprints(now time.Time) (*fingerprint.Engine, map[fingerprint.Key]string) {
	e := m.E
	loc := time.Local
	var objs []fpObj
	planted := map[fingerprint.Key]string{}
	lt := now.In(loc)
	at2 := time.Date(lt.Year(), lt.Month(), lt.Day(), 2, 0, 0, 0, loc)
	if !at2.Before(now.Add(-time.Hour)) {
		at2 = at2.AddDate(0, 0, -1)
	}
	plant := func(o *fpObj, kind string, at time.Time) {
		o.w.Plant, o.w.PlantAt = kind, at
		planted[o.k] = kind
	}
	// The backup that moves: a backup target past the middle of the list.
	backupAt := -1
	for i := range e.Groups {
		if i%11 == 3 && e.ransomRole(e.Groups[i]) != "signal" && (backupAt < 0 || i <= len(e.Groups)/2) {
			backupAt = i
		}
	}
	for i, g := range e.Groups {
		k := fingerprint.Key{Kind: "sg", System: g.Array, ID: g.Name}
		arch := -1
		if i%11 == 3 {
			arch = fingerprint.ArchBackup // some backup targets in every array
		}
		o := fpObj{k: k, group: g.Array, w: fingerprint.NewWorkload(k.String(), arch, g.IOPS), split: true, rnd: true, unred: true}
		switch {
		case e.ransomRole(g) == "signal":
			plant(&o, fingerprint.PlantRansomware, at2)
		case i == backupAt:
			plant(&o, fingerprint.PlantBackupMoved, now.Add(-50*time.Hour))
		}
		objs = append(objs, o)
	}
	for i, v := range e.PFVols {
		k := fingerprint.Key{Kind: "pflex", System: v.System, ID: v.Name}
		o := fpObj{k: k, group: v.System + "/" + v.Pool, w: fingerprint.NewWorkload(k.String(), -1, 0), split: true}
		if i == len(e.PFVols)/3 {
			o.w = fingerprint.NewWorkload(k.String(), fingerprint.ArchOLTP, 900)
			plant(&o, fingerprint.PlantNewApp, now.Add(-28*time.Hour))
		}
		objs = append(objs, o)
	}
	nLUN := 0
	for _, v := range e.NAVols {
		nLUN += len(v.LUNs)
	}
	lstep := max(1, nLUN/demoFPLUNs)
	quietDone := false
	li := 0
	for _, v := range e.NAVols {
		for _, l := range v.LUNs {
			li++
			if li%lstep != 0 {
				continue
			}
			k := fingerprint.Key{Kind: "ontap", System: v.Cluster, ID: v.SVM + "/" + v.Volume + "/" + l.Name}
			lvl := 150 + 900*frac(l.Name)
			if v.Idle {
				lvl = 0.5
			}
			o := fpObj{k: k, group: v.Cluster, w: fingerprint.NewWorkload(k.String(), -1, lvl), split: true}
			if !quietDone && !v.Idle && li > nLUN/4 {
				quietDone = true
				o.w = fingerprint.NewWorkload(k.String(), fingerprint.ArchOLTP, 1200)
				plant(&o, fingerprint.PlantQuiet, now.Add(-9*time.Hour))
			}
			objs = append(objs, o)
		}
	}
	step := max(1, len(e.VMs)/demoFPVMs)
	vmDone := false
	for i := 0; i < len(e.VMs); i += step {
		v := e.VMs[i]
		k := fingerprint.Key{Kind: "vm", System: v.VC, ID: v.Name}
		o := fpObj{k: k, group: v.VC, w: fingerprint.NewWorkload(k.String(), -1, v.IOPS), split: true}
		if !vmDone && i > len(e.VMs)/2 && v.IOPS >= 50 {
			vmDone = true
			o.w = fingerprint.NewWorkload(k.String(), fingerprint.ArchVDI, v.IOPS)
			plant(&o, fingerprint.PlantNewApp, now.Add(-20*time.Hour))
		}
		objs = append(objs, o)
	}
	st := fingerprint.NewStore()
	end := fingerprint.HourOf(now)
	for _, o := range objs {
		o.w.Fill(st, o.k, o.group, end-fingerprint.Hours, end, loc, o.split, o.rnd, o.unred)
	}
	p := fingerprint.DefaultParams()
	p.Loc = loc
	eng := fingerprint.NewEngine(p)
	eng.Run(st, now)
	return eng, planted
}

// serveFingerprints answers the collector's fingerprint paths.
func (o *OnDemand) serveFingerprints(w http.ResponseWriter, r *http.Request) {
	o.M.FingerprintEngine().ServeHTTP(w, r)
}
