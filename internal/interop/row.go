// Package interop is SANset's offline interoperability (HCL) check: rows of
// supported and known-bad combinations imported from the vendors' lists
// (Broadcom Compatibility Guide, Cisco UCS HCL, Dell E-Lab, NetApp IMT),
// matched against what SANset already knows of every ESXi host (HBA model,
// driver, firmware, ESXi build, UCS release) and the arrays and switches the
// host uses. docs/interop.md.
package interop

import (
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/advisory"
)

// Components a row can be about. hba: the host's HBA or VIC with its driver
// and firmware on an ESXi release (Broadcom, Cisco UCS HCL). The others: an
// array or switch OS together with the host side (Dell E-Lab, NetApp IMT).
const (
	CompHBA       = "hba"
	CompPowerMax  = "powermax"
	CompONTAP     = "ontap"
	CompPowerFlex = "powerflex"
	CompMDS       = "mds"
)

// Components in display order.
var Components = []string{CompHBA, CompPowerMax, CompONTAP, CompPowerFlex, CompMDS}

// Sources a row may name (free text is kept as "other").
var Sources = []string{"broadcom", "cisco", "dell", "netapp", "other"}

// Row statuses: a supported combination, or one the vendor says is bad
// (a known issue, a withdrawn driver).
const (
	Supported = "supported"
	Bad       = "bad"
)

// Row is one line of a compatibility list. Every field left empty means
// "any"; a host or system matches a row when every field the row sets
// matches. Version fields are ranges in the advisory pack's form
// (from/to/below/prefix) and use its version order.
type Row struct {
	ID        string `json:"id"`
	Source    string `json:"source"`           // broadcom | cisco | dell | netapp | other
	Component string `json:"component"`        // one of Components
	Status    string `json:"status,omitempty"` // supported (default) | bad
	// HBA or VIC: model names (one must match the host's HBA model, by
	// words: "VIC 1440" matches "Cisco UCS VIC 1440 mLOM") and PCI ids
	// (vid:did[:svid:ssid], hex). SANset does not see PCI ids: a row that
	// names a device by PCI id only cannot be matched.
	Models []string `json:"models,omitempty"`
	PCI    []string `json:"pci,omitempty"`
	// Driver is the ESXi driver name (nfnic, lpfc, qlnativefc), matched
	// whole; DriverVersions its versions.
	Driver         string           `json:"driver,omitempty"`
	DriverVersions []advisory.Range `json:"driver_versions,omitempty"`
	Firmware       []advisory.Range `json:"firmware,omitempty"`
	// ESXi releases ("8.0U3": prefix 8.0.3) and UCS Manager releases
	// ("4.3(4a)") the row holds for.
	ESXi []advisory.Range `json:"esxi,omitempty"`
	UCS  []advisory.Range `json:"ucs,omitempty"`
	// ServerModels: UCS server models (UCSB-B200-M6). SANset does not poll
	// them: a row that names one is matched without it and says "check".
	ServerModels []string `json:"server_models,omitempty"`
	// OS: the array or switch OS for the other components (PowerMaxOS
	// ucode as Unisphere gives it, ONTAP 9.14.1P3, PowerFlex 4.5.2, NX-OS 9.4(2)).
	OS    []advisory.Range `json:"os,omitempty"`
	Title string           `json:"title,omitempty"` // one line, shown with the match
	Note  string           `json:"note,omitempty"`  // footnotes, conditions
	Link  string           `json:"link,omitempty"`  // the vendor page (opened on a connected PC)
	// Origin says where the row came from: "pack", "csv:<file>",
	// "vcg:<file>", "draft:<doc>" (filled by SANset).
	Origin string `json:"origin,omitempty"`
}

func oneOf(s string, list []string) bool {
	for _, x := range list {
		if s == x {
			return true
		}
	}
	return false
}

// Validate checks a row and fills its defaults (status supported, source
// other, lower case kinds). A row must say what it is about: an HBA row a
// model or PCI id, an array or switch row an OS range.
func (r *Row) Validate() error {
	r.Component = strings.ToLower(strings.TrimSpace(r.Component))
	r.Status = strings.ToLower(strings.TrimSpace(r.Status))
	r.Source = strings.ToLower(strings.TrimSpace(r.Source))
	r.Driver = strings.ToLower(strings.TrimSpace(r.Driver))
	if r.Status == "" {
		r.Status = Supported
	}
	if r.Source == "" || !oneOf(r.Source, Sources) {
		r.Source = normSource(r.Source)
	}
	name := r.ID
	if name == "" {
		name = r.Title
	}
	switch {
	case strings.TrimSpace(r.ID) == "":
		return fmt.Errorf("row with no id (%q)", r.Title)
	case !oneOf(r.Component, Components):
		return fmt.Errorf("%s: component %q is not one of %s", name, r.Component, strings.Join(Components, ", "))
	case r.Status != Supported && r.Status != Bad:
		return fmt.Errorf("%s: status %q is not supported or bad", name, r.Status)
	}
	for _, f := range []struct {
		what string
		rs   []advisory.Range
	}{{"driver_versions", r.DriverVersions}, {"firmware", r.Firmware}, {"esxi", r.ESXi}, {"ucs", r.UCS}, {"os", r.OS}} {
		for _, g := range f.rs {
			if g == (advisory.Range{}) {
				return fmt.Errorf("%s: empty %s range", name, f.what)
			}
			for _, v := range []string{g.From, g.To, g.Below, g.Prefix} {
				if v != "" && !advisory.Valid(v) {
					return fmt.Errorf("%s: %s %q is not a version", name, f.what, v)
				}
			}
		}
	}
	r.Models, r.PCI, r.ServerModels = clean(r.Models), cleanPCI(r.PCI), clean(r.ServerModels)
	for _, p := range r.PCI {
		if !validPCI(p) {
			return fmt.Errorf("%s: PCI id %q is not vid:did[:svid:ssid] in hex", name, p)
		}
	}
	if r.Component == CompHBA {
		if len(r.Models) == 0 && len(r.PCI) == 0 {
			return fmt.Errorf("%s: an hba row needs a model or a PCI id", name)
		}
		if len(r.OS) > 0 {
			return fmt.Errorf("%s: os is for array and switch rows; an hba row uses esxi, driver and firmware", name)
		}
	} else if len(r.OS) == 0 {
		return fmt.Errorf("%s: a %s row needs the %s versions (os)", name, r.Component, compName(r.Component))
	}
	return nil
}

func clean(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func cleanPCI(xs []string) []string {
	var out []string
	for _, x := range clean(xs) {
		out = append(out, strings.ToLower(strings.ReplaceAll(x, " ", "")))
	}
	return out
}

func validPCI(p string) bool {
	parts := strings.Split(p, ":")
	if len(parts) != 2 && len(parts) != 4 {
		return false
	}
	for _, x := range parts {
		x = strings.TrimPrefix(x, "0x")
		if len(x) == 0 || len(x) > 4 {
			return false
		}
		for _, c := range x {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

// normSource maps a vendor or list name to a source.
func normSource(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "broadcom") || strings.Contains(s, "vmware") || strings.Contains(s, "vcg"):
		return "broadcom"
	case strings.Contains(s, "cisco") || strings.Contains(s, "ucs"):
		return "cisco"
	case strings.Contains(s, "dell") || strings.Contains(s, "elab") || strings.Contains(s, "e-lab"):
		return "dell"
	case strings.Contains(s, "netapp") || strings.Contains(s, "imt"):
		return "netapp"
	}
	return "other"
}

// SourceName is the list as people call it.
func SourceName(s string) string {
	switch s {
	case "broadcom":
		return "Broadcom Compatibility Guide"
	case "cisco":
		return "Cisco UCS HCL"
	case "dell":
		return "Dell E-Lab"
	case "netapp":
		return "NetApp IMT"
	}
	return "other list"
}

func compName(c string) string {
	switch c {
	case CompHBA:
		return "HBA"
	case CompPowerMax:
		return "PowerMaxOS"
	case CompONTAP:
		return "ONTAP"
	case CompPowerFlex:
		return "PowerFlex"
	case CompMDS:
		return "NX-OS"
	}
	return c
}

// CompName is the component as people say it.
func CompName(c string) string { return compName(c) }

// RangesText shows a list of ranges ("any" when empty).
func RangesText(rs []advisory.Range) string {
	if len(rs) == 0 {
		return "any"
	}
	var out []string
	for _, r := range rs {
		out = append(out, r.String())
	}
	return strings.Join(out, ", ")
}

// Summary is the row in one line: "Cisco VIC 1440 nfnic 5.0.0.43, fw 5.2(3c), ESXi 8.0U3.x".
func (r Row) Summary() string {
	var p []string
	if r.Component != CompHBA {
		p = append(p, compName(r.Component)+" "+RangesText(r.OS))
	}
	if len(r.Models) > 0 {
		p = append(p, strings.Join(r.Models, " / "))
	} else if len(r.PCI) > 0 {
		p = append(p, "PCI "+strings.Join(r.PCI, " / "))
	}
	if r.Driver != "" || len(r.DriverVersions) > 0 {
		d := r.Driver
		if d == "" {
			d = "driver"
		}
		if len(r.DriverVersions) > 0 {
			d += " " + RangesText(r.DriverVersions)
		}
		p = append(p, d)
	}
	if len(r.Firmware) > 0 {
		p = append(p, "fw "+RangesText(r.Firmware))
	}
	if len(r.ESXi) > 0 {
		p = append(p, "ESXi "+RangesText(r.ESXi))
	}
	if len(r.UCS) > 0 {
		p = append(p, "UCS "+RangesText(r.UCS))
	}
	if len(r.ServerModels) > 0 {
		p = append(p, "server "+strings.Join(r.ServerModels, " / "))
	}
	return strings.Join(p, ", ")
}
