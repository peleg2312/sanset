package demo

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Rollouts for the Rollouts page (docs/rollouts.md): every object carries
// a version, and two rollouts are under way.
//
//   - NX-OS 9.3(9) -> 9.4(2) on 6 of the 8 switches on 9.3(9), two a day (6, 4
//     and 2 days ago): healthy, no fault rate is up. The other four
//     (mds-*-05/06) are still on 8.4(2c): the Advisories page's end-of-support
//     row and the slow-drain page's "no DIRL" switches.
//   - ESXi 8.0U3b -> 8.0U3c on the hosts of cluster WEB-PROD, a third at a
//     time (4 days, 2 days and 26 hours ago): bad. After its upgrade a host's
//     HBA links flap about three times as often as on the other hosts.
const (
	nxosOld, nxosNew = "9.3(9)", "9.4(2)"
	nxosLegacy       = "8.4(2c)" // mds-*-05 and -06: not in the rollout
	esxOld, esxNew   = "8.0U3b", "8.0U3c"
	hbaDriver        = "lpfc 14.2.0.10"
	arrayCode        = "10.1.0.2"
	rolloutCluster   = "WEB-PROD"
	// Path flap chance per host port and hour: normal, and on the bad build.
	flapBase, flapBad = 0.002, 0.012
)

// nxosWaves: the switches upgraded in each wave, and when.
var nxosWaves = []struct {
	Ago      time.Duration
	Switches []string
}{
	// Half of the switches: three of maof's six and three of fn's four.
	// Not mds-a-01 or mds-b-01: the first UCS domain's FI lands there, and with
	// it the hosts of most diagnosis cases (port errors, credit loss), which
	// have nothing to do with the upgrade.
	{6 * 24 * time.Hour, []string{"mds-a-02", "mds-b-04"}},
	{4 * 24 * time.Hour, []string{"mds-a-04", "mds-b-02"}},
	{2 * 24 * time.Hour, []string{"mds-a-03", "mds-b-03"}},
}

// esxWaves: the bad build reached a third of the cluster's hosts each time.
var esxWaves = []time.Duration{4 * 24 * time.Hour, 2 * 24 * time.Hour, 26 * time.Hour}

// rolloutHosts are the hosts of the bad ESXi rollout, in upgrade order
// (vc/name), with the wave each is in.
func (e *Estate) rolloutHosts() (refs [][2]string, wave []int) {
	for _, x := range e.Exports {
		for _, n := range sortedNames(x.ESX) {
			if x.ESX[n].Cluster == rolloutCluster {
				refs = append(refs, [2]string{x.VC, n})
			}
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i][1] < refs[j][1] })
	for i := range refs {
		wave = append(wave, i*len(esxWaves)/max(len(refs), 1))
	}
	return refs, wave
}

// versions sets every object's version as it is now and marks the host
// ports that flap more on the bad build.
func (e *Estate) versions(portOf map[string]int) {
	upgraded := map[string]bool{}
	for _, w := range nxosWaves {
		for _, s := range w.Switches {
			upgraded[s] = true
		}
	}
	for _, f := range e.Inputs.Fabric {
		f.Version = NXOSVersion(f.Switch)
	}
	for _, x := range e.Exports {
		for n, h := range x.ESX {
			h.Build, h.HBADriver = esxOld, hbaDriver
			for _, w := range h.PWWNs {
				if i, ok := portOf[w]; ok {
					e.Ports[i].HostPort = true
				}
			}
			x.ESX[n] = h
		}
	}
	refs, wave := e.rolloutHosts()
	for i, r := range refs {
		for _, x := range e.Exports {
			if x.VC != r[0] {
				continue
			}
			h := x.ESX[r[1]]
			h.Build = esxNew
			x.ESX[r[1]] = h
			if e.hostBad == nil {
				e.hostBad = map[string]float64{}
			}
			e.hostBad[r[0]+"/"+r[1]] = esxWaves[wave[i]].Seconds()
			for _, w := range h.PWWNs {
				if p, ok := portOf[w]; ok && !strings.HasPrefix(e.Ports[p].Port, "port-channel") {
					e.Ports[p].BadSince = esxWaves[wave[i]].Seconds()
				}
			}
		}
	}
	// The array's ucode as Unisphere's array details give it: the same
	// value sanset_powermax_array_info carries (ArrayVersion), so the
	// Advisories, Interop and Rollouts pages name one version per array.
	idx := map[string]int{}
	for i, a := range e.Arrays {
		idx[a] = i
	}
	for _, inv := range e.Inputs.PowerMax {
		for a := range inv.Arrays {
			if i, ok := idx[inv.Arrays[a].Array]; ok {
				_, inv.Arrays[a].Ucode = ArrayVersion(i)
			} else if inv.Arrays[a].Ucode == "" {
				inv.Arrays[a].Ucode = arrayCode
			}
		}
	}
}

// NXOSVersion is a demo switch's NX-OS release now: what show version says,
// both in the topology (Switch inventory, Rollouts) and in
// sanset_source_info (Advisories, Interop, Sources). One value per switch.
func NXOSVersion(sw string) string {
	if strings.HasSuffix(sw, "-05") || strings.HasSuffix(sw, "-06") {
		return nxosLegacy
	}
	for _, w := range nxosWaves {
		if slices.Contains(w.Switches, sw) {
			return nxosNew
		}
	}
	return nxosOld
}

// undoVersions puts back the versions of the waves that happened after ago.
func (e *Estate) undoVersions(ago time.Duration) {
	for _, w := range nxosWaves {
		if w.Ago >= ago {
			continue
		}
		for _, f := range e.Inputs.Fabric {
			for _, s := range w.Switches {
				if f.Switch == s {
					f.Version = nxosOld
				}
			}
		}
	}
	refs, wave := e.rolloutHosts()
	for i, r := range refs {
		if esxWaves[wave[i]] >= ago {
			continue
		}
		for _, x := range e.Exports {
			if x.VC == r[0] {
				h := x.ESX[r[1]]
				h.Build = esxOld
				x.ESX[r[1]] = h
			}
		}
	}
}

// rolloutFlaps is a host port's up/down changes in the hour ending at t:
// 2 (one flap) or 0, more often after its host got the bad build. A UCS
// host has no switch port of its own (NPV: its vHBAs log in on the FI's
// port-channel, which does not flap with one host): its flaps show in
// ESXi's active path count instead (hostFlaps).
func (m *Metrics) rolloutFlaps(p PortInfo, t float64) float64 {
	if !p.HostPort || t < 0 || strings.HasPrefix(p.Port, "port-channel") {
		return 0
	}
	rate := flapBase
	if p.BadSince > 0 && t >= m.now()-p.BadSince+3600 {
		rate = flapBad
	}
	if frac(p.Switch+"/"+p.Port+"#"+strconv.FormatInt(int64(st(t)/3600), 10)) < rate {
		return 2
	}
	return 0
}

// rolloutQuery: the Rollouts page's hourly off-normal latency query over 14
// days. The demo has no such hours, and making 36k VM series for it would
// take seconds in the browser.
func rolloutQuery(q string) bool {
	return strings.Contains(q, "max_over_time(sanset_vm_write_latency_ms[1h])) >")
}

// hostFlaps is a host's active-path changes (Aria) in the hour ending at t:
// 2 (a link down and back) or 0, more often after it got the bad build.
func (m *Metrics) hostFlaps(vc, host string, t float64) float64 {
	if t < 0 {
		return 0
	}
	rate := flapBase
	if bad := m.E.hostBad[vc+"/"+host]; bad > 0 && t >= m.now()-bad+3600 {
		rate = flapBad
	}
	if frac(vc+"/"+host+"#"+strconv.FormatInt(int64(st(t)/3600), 10)) < rate {
		return 2
	}
	return 0
}
