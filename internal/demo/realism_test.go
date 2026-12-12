package demo

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// NPV (docs/demo.md, "Fabric shape"): a UCS vHBA has no MDS port of its
// own. Its FDISC comes in on its FI's F port-channel, on the switch that
// port-channel lands on, never on a plain F port.
func TestNPVLoginsOnPortChannel(t *testing.T) {
	for _, sc := range []Scale{{VCenters: 3, Hosts: 160, VMs: 2400}, Full} {
		e := Build(sc)
		at := map[string][][2]string{} // wwpn -> its logins: switch, port
		for _, inv := range e.Inputs.Fabric {
			for _, l := range inv.Logins {
				at[l.WWPN] = append(at[l.WWPN], [2]string{inv.Switch, l.Port})
			}
		}
		fi := map[string]FIInfo{}
		for _, f := range e.FIs {
			fi[f.Domain+"/"+f.Side] = f
		}
		n := 0
		for _, inv := range e.Inputs.UCS {
			for _, v := range inv.VHBAs {
				ls, ok := at[v.WWPN]
				if !ok {
					continue // logged out (the fault host's fabric B HBA)
				}
				n++
				want := fi[inv.Domain+"/"+v.FI]
				// One login, on its FI's port-channel; the planted duplicate
				// FLOGI (pcdup.go) logs in a second time on another domain's.
				if len(ls) > 1 && (v.WWPN != DupFLOGI[0] || len(ls) != 2) {
					t.Errorf("%v: vHBA %s of %s FI-%s logs in %d times: %v", sc, v.WWPN, inv.Domain, v.FI, len(ls), ls)
				}
				if !strings.HasPrefix(want.MDSPC, "port-channel") || !slices.Contains(ls, [2]string{want.Switch, want.MDSPC}) {
					t.Errorf("%v: vHBA %s of %s FI-%s logs in on %v, want %s %s", sc, v.WWPN, inv.Domain, v.FI, ls, want.Switch, want.MDSPC)
				}
			}
		}
		if n == 0 {
			t.Fatalf("%v: no vHBA logged in", sc)
		}
		// The host-side faults sit on the port-channel members, and the
		// port-channel's own numbers follow them.
		for _, f := range e.FIs {
			pc := e.Ports[f.mdsPC]
			var crc, loss float64
			for _, u := range f.Ports {
				crc += e.Ports[u.mds].CRC
				loss += e.Ports[u.mds].CreditLoss
			}
			if pc.CRC != crc || pc.CreditLoss != loss {
				t.Errorf("%v: %s %s: CRC %v / credit loss %v, members %v / %v", sc, f.Switch, f.MDSPC, pc.CRC, pc.CreditLoss, crc, loss)
			}
		}
	}
}

// No demo object is named after the cause planted on it: the case VMs keep
// their own names, the case volumes and pools are numbered (docs/demo.md).
func TestNoCauseNames(t *testing.T) {
	e := Build(Full)
	codes := map[string]bool{}
	add := func(c string) {
		c, _, _ = strings.Cut(strings.ToLower(c), "#")
		if c == "" || c == "clean" {
			return
		}
		codes[strings.ReplaceAll(c, "-", "_")] = true
		for _, pre := range []string{"na-", "pf-", "pmax-", "fab-", "fi-", "host-", "combo-", "port-"} {
			if rest, ok := strings.CutPrefix(c, pre); ok && (len(rest) >= 5 || strings.Contains(rest, "-")) {
				codes[strings.ReplaceAll(rest, "-", "_")] = true
			}
		}
	}
	for _, sc := range e.Scenarios {
		add(sc.Cause)
		add(sc.Key)
	}
	for _, dc := range naDelayCases {
		add("na-" + dc.code)
	}
	if len(codes) < 50 {
		t.Fatalf("only %d cause codes", len(codes))
	}
	var names []string
	for _, v := range e.VMs {
		names = append(names, v.Name)
	}
	for _, x := range e.Exports {
		for n := range x.DS {
			names = append(names, n)
		}
	}
	for _, g := range e.Groups {
		names = append(names, g.Name)
	}
	for _, l := range e.NALuns {
		names = append(names, l.Volume, l.LUN)
	}
	for _, p := range e.PFPools {
		names = append(names, p.Name)
	}
	for _, v := range e.PFCaseVols {
		names = append(names, v.Name, v.Pool)
	}
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				names = append(names, v.Name)
			}
		}
	}
	for _, x := range e.EMS {
		names = append(names, x.Volume, x.LUN)
	}
	for _, n := range names {
		k := strings.ReplaceAll(strings.ToLower(n), "-", "_")
		for c := range codes {
			if strings.Contains(k, c) {
				t.Errorf("%q carries the cause code %q", n, c)
			}
		}
	}
}

// A device carries the VMs on it: its IOPS are at least what its VMs send it
// (a VM's IOPS split over its disks), and a VM alone on its datastore never
// shows more IOPS than the datastore's device (review 2026-12-11).
func TestDeviceIOPSCoversVMs(t *testing.T) {
	e := Build(Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	m := &Metrics{E: e}
	ts := m.now()
	vmIOPS := map[string]float64{}
	for _, name := range []string{"sanset_vm_read_iops", "sanset_vm_write_iops"} {
		for _, g := range m.series(name, name) {
			vmIOPS[g.labels["vc"]+"/"+g.labels["vm"]] += g.f(ts)
		}
	}
	dev := map[string]string{} // naa -> array/device
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				dev[strings.ToLower(v.NAA)] = a.Array + "/" + v.ID
			}
		}
	}
	want := map[string]float64{}
	for _, x := range e.Exports {
		for name, vm := range x.VMs {
			var disks []string
			if ds, ok := x.DS[vm.Datastore]; ok && ds.NAA != "" {
				disks = append(disks, ds.NAA)
			}
			for _, n := range vm.NAAs {
				if !e.idleNAA[strings.ToLower(n)] { // an RDM the VM never reads (idle.go)
					disks = append(disks, n)
				}
			}
			for _, n := range disks {
				if d, ok := dev[strings.ToLower(n)]; ok {
					want[d] += vmIOPS[x.VC+"/"+name] / float64(len(disks))
				}
			}
		}
	}
	n := 0
	for _, d := range m.deviceSeries("sanset_powermax_device_io_rate") {
		k := d.labels["array"] + "/" + d.labels["device"]
		w, ok := want[k]
		if !ok {
			continue
		}
		n++
		if got := d.f(ts); got < w*0.999 {
			t.Errorf("device %s: %.0f IOPS under its VMs' %.0f", k, got, w)
		}
	}
	if n < 100 {
		t.Fatalf("%d devices with VMs", n)
	}
}

// A SAN Analytics flow carries its HBA's share of the host's I/O: the flows
// of one initiator add up to that HBA's IOPS in Aria (review 2026-12-11).
func TestFlowIOPSMatchHBA(t *testing.T) {
	e := Build(Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	m := &Metrics{E: e}
	ts := m.now()
	m.hostLoad()
	sum := map[string]float64{}
	for _, f := range e.Flows {
		sum[f.Init] += m.flowIOPS(f, ts)
	}
	n := 0
	for id, s := range sum {
		h, ok := m.flowHBA[id]
		if !ok {
			continue
		}
		hba := 0.0
		for _, name := range []string{"sanset_esx_hba_read_iops", "sanset_esx_hba_write_iops"} {
			for _, g := range m.series(name, name+`{host="`+h.host+`"}`) {
				if g.labels["vc"] == h.vc && g.labels["hba"] == "vmhba"+string(rune('2'+h.k)) {
					hba += g.f(ts)
				}
			}
		}
		n++
		if math.Abs(s-hba) > 0.01*hba+0.5 {
			t.Errorf("%s/%s vmhba%d: flows %.0f IOPS, HBA %.0f", h.vc, h.host, 2+h.k, s, hba)
		}
	}
	if n < 20 {
		t.Fatalf("%d initiators checked", n)
	}
}

// The permanent faults stay off every case: no case VM sits in a UCS
// domain whose FI port-channel carries a fault it did not plant, and the
// slow-HBA host holds no case VM. Unfit names the VMs a game should skip.
func TestPermanentFaultsOffCases(t *testing.T) {
	e := Build(Full)
	a, b, c, d, f := e.WearingPorts()
	if a < 0 || b < 0 || c < 0 || d < 0 || f < 0 {
		t.Fatal("no optics forecast ports")
	}
	permanent := map[int]bool{a: true, b: true, c: true, d: true, f: true}
	// The flapping link is on the fault host's own FI (by design: its VMs,
	// the healthy-case VM among them, see it); no case is picked there.
	for i, p := range e.Ports {
		if p.RxDrop > 0 || p.CRC > 1000 {
			permanent[i] = true
		}
	}
	hostDom := map[string]string{}
	for _, x := range e.Exports {
		for n, h := range x.ESX {
			hostDom[x.VC+"/"+n] = h.FI
		}
	}
	faultDom := map[string]bool{}
	for _, fi := range e.FIs {
		for _, u := range fi.Ports {
			if permanent[u.mds] {
				faultDom[fi.Domain] = true
			}
		}
	}
	if len(faultDom) == 0 {
		t.Fatal("no permanent fault on an FI port-channel")
	}
	unfit := e.Unfit()
	for _, sc := range e.Scenarios {
		for _, v := range e.VMs {
			if v.VC != sc.VC || v.Name != sc.VM {
				continue
			}
			if faultDom[hostDom[v.VC+"/"+v.Host]] {
				t.Errorf("%s (%s) in %s, with a permanent port fault", v.Name, sc.Cause, hostDom[v.VC+"/"+v.Host])
			}
			if v.VC+"/"+v.Host == e.SlowHBAHost() {
				t.Errorf("%s (%s) on the slow-HBA host", v.Name, sc.Cause)
			}
			if unfit[v.VC+"/"+v.Name] == "" {
				t.Errorf("%s: a case VM, not in Unfit", v.Name)
			}
		}
	}
	fit := 0
	for _, v := range e.VMs {
		if faultDom[hostDom[v.VC+"/"+v.Host]] && unfit[v.VC+"/"+v.Name] == "" {
			t.Fatalf("%s: in a faulted domain, not in Unfit", v.Name)
		}
		if unfit[v.VC+"/"+v.Name] == "" {
			fit++
		}
	}
	if fit < len(e.VMs)/4 {
		t.Errorf("only %d of %d VMs fit for a game", fit, len(e.VMs))
	}
}
