package api

// Slow-drain protection coverage: the rules (docs/slow-drain-protection.md).
// Pure functions, for table tests: which ESXi HBA drivers act on FPIN, what
// an NX-OS release can do (FPIN, DIRL), what a switch's running config turns
// on, and whether a repeat slow-drain offender is covered.

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/interop"
)

// Verdicts for one side of the protection.
const (
	sdYes     = "yes"
	sdNo      = "no"
	sdBug     = "bug" // supported, but on a release with a known FPIN bug: the vendor says turn FPIN off
	sdUnknown = "unknown"
)

// Sources of the built-in facts (docs/slow-drain-protection.md, Version table).
const (
	linkCiscoNfnicPathLoss = "https://www.cisco.com/c/en/us/support/docs/servers-unified-computing/ucs-hypervisors-operating-systems/223037-troubleshoot-temporary-storage-path.html"
	linkCiscoVIC43         = "https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/release/notes/VIC/4-3/b-release-notes-for-cisco-ucs-virtual-interface-card-drivers-release-4-3.html"
	linkCiscoVIC60         = "https://www.cisco.com/c/en/us/td/docs/unified_computing/ucs/release/notes/VIC/6-0/b-release-notes-for-cisco-ucs-vic-drivers-rel-6-0.html"
	linkMDSCongestion      = "https://www.cisco.com/c/en/us/td/docs/dcn/mds9000/sw/9x/configuration/interfaces/cisco-mds-9000-nx-os-interfaces-configuration-guide-9x/congestion_avoidance_isolation.html"
	linkFPINFixedU3e       = "https://community.cisco.com/t5/unified-computing-system-discussions/bug-storagefpin-on-esxi-8-0-u2-and-newer-fixed/td-p/5280500"
)

// ESXi releases that matter for FPIN.
const (
	esxiFPINFirst = "8.0U2" // the ESXi storage stack handles FPIN from 8.0 Update 2 (Cisco 223037)
	esxiFPINFixed = "8.0U3e"
	// esxiU3eBuild is 8.0 Update 3e's build: an export that gives only
	// "8.0.3-<build>" is compared on the build inside the 8.0.3 train.
	esxiU3eBuild = 24674464
)

// HostFPINRule is one row of the built-in driver table.
type HostFPINRule struct {
	Driver     string // nfnic | lpfc | qlnativefc
	MinVersion string // "" = no documented minimum
	MinESXi    string
	Verdict    string // yes | unknown
	Note, Link string
}

// hostFPINTable: what the vendors document. lpfc and qlnativefc have no
// documented FPIN minimum for ESXi in the release notes found, so they stay
// "unknown" until the site adds a row (api.slow_drain.host_fpin).
var hostFPINTable = []HostFPINRule{
	{Driver: "nfnic", MinVersion: "5.0.0.45", MinESXi: "8.0U3", Verdict: sdYes,
		Note: "Cisco VIC 4.3(5): nfnic 5.0.0.45 and later handle FPIN (also in NPV mode, behind a UCS FI) on ESXi 8.0 U3 and later", Link: linkCiscoVIC43},
	{Driver: "nfnic", Verdict: sdNo,
		Note: "nfnic before 5.0.0.45 has no FPIN support (Cisco VIC 4.3(5) release notes)", Link: linkCiscoVIC43},
	{Driver: "lpfc", Verdict: sdUnknown,
		Note: "Broadcom's ESXi lpfc release notes name no FPIN minimum: add a site row once checked", Link: ""},
	{Driver: "qlnativefc", Verdict: sdUnknown,
		Note: "Marvell's ESXi qlnativefc notes name no FPIN minimum: add a site row once checked", Link: ""},
}

var reESXiBuild = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)-(\d+)$`)

// esxiAtLeast compares an ESXi build string ("8.0U3b", "8.0 Update 3", "8.0.3-24022510")
// with a release ("8.0U3e"). ok is false when the answer is not known
// (a build number in another train than the release's).
func esxiAtLeast(esxi, rel string) (at, ok bool) {
	esxi = strings.TrimSpace(esxi)
	if m := reESXiBuild.FindStringSubmatch(esxi); m != nil && rel == esxiFPINFixed {
		train := m[1] + "." + m[2] + "." + m[3]
		switch {
		case advisory.Compare(train, "8.0.3") < 0:
			return false, true
		case train == "8.0.3":
			b, _ := strconv.Atoi(m[4])
			return b >= esxiU3eBuild, true
		}
		return true, true
	}
	if m := reESXiBuild.FindStringSubmatch(esxi); m != nil {
		esxi = m[1] + "." + m[2] + "." + m[3] // the update number is the third part
	}
	return advisory.Compare(esxi, rel) >= 0, true
}

// hostFPIN says whether one ESXi HBA acts on FPIN: site rows first, then
// the ESXi stack, then the driver table. Never a guess: what is not known is
// "unknown" with the reason.
func hostFPIN(esxi, driver string, site []config.HostFPINRow) (verdict, why, link string) {
	name, ver := interop.SplitDriver(driver)
	if esxi == "" {
		return sdUnknown, "ESXi build not in the kuparashit export", ""
	}
	for _, r := range site {
		if !strings.EqualFold(r.Driver, name) || name == "" {
			continue
		}
		if r.MinESXi != "" {
			if at, ok := esxiAtLeast(esxi, r.MinESXi); !ok || !at {
				continue
			}
		}
		if r.MinVersion != "" && (ver == "" || advisory.Compare(ver, r.MinVersion) < 0) {
			continue
		}
		v := strings.ToLower(r.Verdict)
		if v != sdNo {
			v = sdYes
		}
		why := "site row: " + r.Driver
		if r.MinVersion != "" {
			why += " " + r.MinVersion + "+"
		}
		if r.Note != "" {
			why += " (" + r.Note + ")"
		}
		return v, why, ""
	}
	if at, _ := esxiAtLeast(esxi, esxiFPINFirst); !at {
		return sdNo, "ESXi " + esxi + " has no FPIN handling (added in 8.0 U2)", linkCiscoNfnicPathLoss
	}
	if at, ok := esxiAtLeast(esxi, esxiFPINFixed); !ok || !at {
		return sdBug, "ESXi " + esxi + " has the StorageFPIN memory bug (fixed in 8.0 U3e); Broadcom and Cisco advise FPIN off until then", linkFPINFixedU3e
	}
	if name == "" {
		return sdUnknown, "HBA driver not in the kuparashit export", ""
	}
	for _, r := range hostFPINTable {
		if r.Driver != name {
			continue
		}
		if r.MinVersion != "" {
			if ver == "" {
				return sdUnknown, name + " version not in the export", r.Link
			}
			if advisory.Compare(ver, r.MinVersion) < 0 {
				continue
			}
		}
		if r.MinESXi != "" {
			if at, ok := esxiAtLeast(esxi, r.MinESXi); !ok || !at {
				continue
			}
		}
		return r.Verdict, r.Note, r.Link
	}
	return sdUnknown, "driver " + name + " is not in the FPIN table", ""
}

// NX-OS releases (Cisco MDS 9000 Interfaces Configuration Guide, Congestion
// Management, feature history).
const (
	nxosFPIN     = "8.5(1)" // Fabric Notifications (FPIN, congestion signals); production from 9.2(1)
	nxosDIRL     = "8.5(1)" // Dynamic Ingress Rate Limiting
	nxosFPINProd = "9.2(1)"
)

// nxosCan says what a release can do: FPIN and DIRL, each yes, no or unknown.
func nxosCan(version string) (fpin, dirl, note string) {
	if version == "" || !advisory.Valid(version) {
		return sdUnknown, sdUnknown, "NX-OS release not read"
	}
	fpin, dirl = sdNo, sdNo
	if advisory.Compare(version, nxosFPIN) >= 0 {
		fpin = sdYes
	}
	if advisory.Compare(version, nxosDIRL) >= 0 {
		dirl = sdYes
	}
	switch {
	case fpin == sdNo:
		note = "NX-OS " + version + " has no FPIN or DIRL (both from 8.5(1))"
	case advisory.Compare(version, nxosFPINProd) < 0:
		note = "FPIN on NX-OS " + version + " is a preview (production from 9.2(1))"
	}
	return fpin, dirl, note
}

// switchProt is what one switch's running config turns on against slow drain.
type switchProt struct {
	Known    bool   // a config copy was read
	Version  string // the "version" line, when the copy has one
	FPM      bool   // feature fpm (needed by FPIN and DIRL from 8.5(1))
	Policies []string
	// Actions on the active edge policy (or one with no logical type): DIRL, FPIN,
	// congestion-signals, cong-isolate, flap, errordisable.
	Actions []string
	// SlowportMs: system timeout slowport-monitor for edge (F) ports, 0 = off (the default).
	SlowportMs int
	// CongDropMs: congestion-drop for edge ports (500 = Cisco's default when not set).
	CongDropMs int
	// NoCreditDropMs: no-credit-drop for edge ports, 0 = off (the default).
	NoCreditDropMs int
}

func (p switchProt) has(a string) bool {
	for _, x := range p.Actions {
		if strings.EqualFold(x, a) {
			return true
		}
	}
	return false
}

var (
	reTimeout  = regexp.MustCompile(`^system timeout (slowport-monitor|congestion-drop|no-credit-drop) (\d+)(?: (?:logical-type|mode) (\S+))?`)
	rePortgrd  = regexp.MustCompile(`\bportguard (\S+)`)
	reVersion  = regexp.MustCompile(`^version (\S+)`)
	edgeModes  = map[string]bool{"": true, "edge": true, "f": true}
	pmonAction = map[string]string{"dirl": "DIRL", "fpin": "FPIN", "congestion-signals": "congestion-signals",
		"cong-isolate": "cong-isolate", "cong-isolate-recover": "cong-isolate", "flap": "flap", "errordisable": "errordisable"}
)

// parseProtection reads only the lines slow-drain protection needs from a
// running config: feature fpm, the active port-monitor policies' portguard
// actions, and the system timeouts. A small reader on purpose: it should
// move to the shared port-monitor parser (docs/port-monitor.md) once that lands.
func parseProtection(text string) switchProt {
	p := switchProt{Known: text != "", CongDropMs: 500}
	type pol struct {
		logical string
		actions []string
	}
	pols := map[string]*pol{}
	active := []string{}
	var cur *pol
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, "\r ")
		ind := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		t := strings.TrimSpace(line)
		if !ind {
			cur = nil
		}
		switch {
		case t == "":
		case !ind && reVersion.MatchString(t):
			p.Version = reVersion.FindStringSubmatch(t)[1]
		case !ind && t == "feature fpm":
			p.FPM = true
		case !ind && strings.HasPrefix(t, "port-monitor name "):
			n := strings.TrimSpace(strings.TrimPrefix(t, "port-monitor name "))
			cur = &pol{}
			pols[n] = cur
		case !ind && strings.HasPrefix(t, "port-monitor activate"):
			n := strings.TrimSpace(strings.TrimPrefix(t, "port-monitor activate"))
			if n == "" {
				n = "default"
			}
			active = append(active, n)
		case !ind && reTimeout.MatchString(t):
			m := reTimeout.FindStringSubmatch(t)
			if !edgeModes[strings.ToLower(m[3])] {
				continue // core (E port) timeouts do not protect host ports
			}
			ms, _ := strconv.Atoi(m[2])
			switch m[1] {
			case "slowport-monitor":
				p.SlowportMs = ms
			case "congestion-drop":
				p.CongDropMs = ms
			case "no-credit-drop":
				p.NoCreditDropMs = ms
			}
		case ind && cur != nil && strings.HasPrefix(t, "logical-type "):
			cur.logical = strings.ToLower(strings.TrimPrefix(t, "logical-type "))
		case ind && cur != nil && strings.HasPrefix(t, "counter ") && !strings.HasPrefix(t, "no "):
			if m := rePortgrd.FindStringSubmatch(t); m != nil {
				if a, ok := pmonAction[strings.ToLower(m[1])]; ok {
					cur.actions = append(cur.actions, a)
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, n := range active {
		pl := pols[n]
		if pl == nil || pl.logical == "core" {
			continue
		}
		p.Policies = append(p.Policies, n)
		for _, a := range pl.actions {
			if !seen[a] {
				seen[a] = true
				p.Actions = append(p.Actions, a)
			}
		}
	}
	return p
}

// sideCover is what protects one offender on each side.
type sideCover struct {
	SwitchFPIN string // the switch sends FPIN to the device: yes, no, unknown
	DIRL       string // DIRL slows the port: yes, no, unknown
	Portguard  string // port-monitor flaps or error-disables the port: yes, no, unknown
	HostFPIN   string // the host side acts on FPIN: yes, no, bug, unknown (array ports: n/a)
}

// switchSides says what the switch side does for host ports, from its
// release and config: FPIN and DIRL need the release, feature fpm and the
// action on the active edge policy.
func switchSides(version string, p switchProt) (fpinSend, dirl, portguard string) {
	canF, canD, _ := nxosCan(version)
	if !p.Known {
		pg := sdUnknown
		f, d := sdUnknown, sdUnknown
		if canF == sdNo {
			f = sdNo
		}
		if canD == sdNo {
			d = sdNo
		}
		return f, d, pg
	}
	on := func(can string, act ...string) string {
		any := false
		for _, a := range act {
			any = any || p.has(a)
		}
		switch {
		case !any || !p.FPM:
			return sdNo
		case can == sdUnknown:
			return sdUnknown
		}
		return can
	}
	fpinSend = on(canF, "FPIN", "congestion-signals")
	dirl = on(canD, "DIRL")
	portguard = sdNo
	if p.has("flap") || p.has("errordisable") {
		portguard = sdYes
	}
	return fpinSend, dirl, portguard
}

// coverage folds the sides into one word: protected (DIRL, or FPIN from the
// switch that the host acts on), portguard (the port is flapped or shut:
// stops the spread, drops the host's path), unprotected, or unknown.
func coverage(c sideCover) (level, how string) {
	var ways []string
	if c.DIRL == sdYes {
		ways = append(ways, "DIRL")
	}
	if c.SwitchFPIN == sdYes && c.HostFPIN == sdYes {
		ways = append(ways, "FPIN")
	}
	if len(ways) > 0 {
		return "protected", strings.Join(ways, " + ")
	}
	if c.Portguard == sdYes {
		return "portguard", "port-monitor portguard (flap or error-disable)"
	}
	fpinMaybe := (c.SwitchFPIN == sdUnknown && c.HostFPIN != sdNo && c.HostFPIN != sdBug) ||
		(c.SwitchFPIN == sdYes && c.HostFPIN == sdUnknown)
	if c.DIRL == sdUnknown || c.Portguard == sdUnknown || fpinMaybe {
		return "unknown", "not all facts are read"
	}
	return "unprotected", "no DIRL, no FPIN that the device acts on, no portguard"
}
