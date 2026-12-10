package mds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Switch hardware (docs/fabric-map.md, NDFC "Inventory"): chassis, modules,
// power supplies, fans, temperature sensors, licences and VSANs, read with
// plain show commands in ONE NX-API call every mds.health_every (default
// 6 h), next to the health call. A command a release refuses leaves only its
// own part empty. Never writes, never "show tech".

// HardwareCommands are read together in one call.
var HardwareCommands = []string{
	"show inventory",
	"show environment",
	"show license usage",
	"show vsan",
}

// Hardware is one switch's last hardware read.
type Hardware struct {
	At       time.Time `json:"at"`
	Items    []HWItem  `json:"items,omitempty"`    // show inventory: chassis, supervisors, line cards, PSUs, fans, SFP modules left out
	Fans     []EnvItem `json:"fans,omitempty"`     // show environment
	Power    []EnvItem `json:"power,omitempty"`    // show environment
	Temps    []Temp    `json:"temps,omitempty"`    // show environment
	Licenses []License `json:"licenses,omitempty"` // show license usage
	VSANs    []VSAN    `json:"vsans,omitempty"`    // show vsan
	Refused  []string  `json:"refused,omitempty"`  // commands the switch refused ("show license usage: % Invalid command")
}

// HWItem is one "show inventory" entry.
type HWItem struct {
	Name   string `json:"name"`             // "Chassis", "Slot 1", "Power supply 1"
	Desc   string `json:"desc,omitempty"`   // "MDS 9706 (6 Slot) Chassis"
	PID    string `json:"pid,omitempty"`    // DS-C9706
	Serial string `json:"serial,omitempty"` // JAF1234ABCD
}

// EnvItem is one fan or power supply and its state as the switch says it.
type EnvItem struct {
	Name   string `json:"name"`
	Model  string `json:"model,omitempty"`
	Status string `json:"status"` // ok | ... (switch's own word)
	OK     bool   `json:"ok"`
}

// Temp is one temperature sensor. Celsius changes every read, so it is left
// out of the inventory hash (no topology rebuild for a degree).
type Temp struct {
	Module  string  `json:"module,omitempty"`
	Sensor  string  `json:"sensor"`
	Celsius float64 `json:"celsius"`
	Major   float64 `json:"major,omitempty"` // major alarm threshold
	Minor   float64 `json:"minor,omitempty"` // minor alarm threshold
	Status  string  `json:"status,omitempty"`
}

// License is one "show license usage" feature.
type License struct {
	Feature   string `json:"feature"`
	Installed bool   `json:"installed"`
	Count     int    `json:"count,omitempty"` // licences in use (ports for PORT_ACTIVATION_PKG)
	Status    string `json:"status,omitempty"`
	Expiry    string `json:"expiry,omitempty"` // "Never", "2027-03-01", as given
}

// VSAN is one "show vsan" entry.
type VSAN struct {
	ID      int    `json:"id"`
	Name    string `json:"name,omitempty"`
	State   string `json:"state,omitempty"`   // active | suspended
	Oper    string `json:"oper,omitempty"`    // up | down
	Interop string `json:"interop,omitempty"` // default | ...
	LB      string `json:"lb,omitempty"`      // src-id/dst-id/oxid
}

// Model is the chassis PID ("DS-C9706"), "" when unread.
func (h *Hardware) Model() (pid, serial, desc string) {
	if h == nil {
		return "", "", ""
	}
	for _, it := range h.Items {
		if strings.Contains(strings.ToLower(it.Name), "chassis") {
			return it.PID, it.Serial, it.Desc
		}
	}
	if len(h.Items) > 0 {
		return h.Items[0].PID, h.Items[0].Serial, h.Items[0].Desc
	}
	return "", "", ""
}

// envOK: a fan, PSU or sensor state that is fine.
func envOK(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ok", "on", "good", "normal", "powered-up", "up", "present", "active":
		return true
	}
	return false
}

// slotEmpty: a power supply state that means nothing is in the bay.
func slotEmpty(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "absent", "not present", "notpresent", "empty", "not inserted", "missing":
		return true
	}
	return false
}

func lowerKeys(o map[string]any) map[string]any {
	m := make(map[string]any, len(o))
	for k, v := range o {
		switch v.(type) {
		case map[string]any, []any:
			continue
		}
		m[squash(k)] = v
	}
	return m
}

func pick(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}

// ParseInventory reads "show inventory" (TABLE_inv/ROW_inv: name, desc,
// productid, vendorid, serialnum). SFP entries (one per port) are left out.
func ParseInventory(body any) []HWItem {
	if txt, ok := body.(string); ok {
		return parseInventoryText(txt)
	}
	var out []HWItem
	seen := map[string]bool{}
	walk(body, nil, func(o, _ map[string]any) {
		m := lowerKeys(o)
		name := str(pick(m, "name", "invname", "entityname"))
		pid := str(pick(m, "productid", "pid", "partnum", "partnumber"))
		if name == "" || (pid == "" && pick(m, "desc", "description") == nil) {
			return
		}
		ln := strings.ToLower(name)
		if strings.HasPrefix(ln, "fc") || strings.Contains(ln, "sfp") || strings.Contains(ln, "transceiver") || strings.Contains(ln, "xcvr") {
			return
		}
		if seen[name] {
			return
		}
		seen[name] = true
		out = append(out, HWItem{Name: name, Desc: str(pick(m, "desc", "description", "descr")), PID: pid,
			Serial: str(pick(m, "serialnum", "serialnumber", "sn", "serial"))})
	})
	return out
}

// ParseEnvironment reads "show environment": fans (fanname, fanstatus),
// power supplies (psnum, psmodel, ps_status) and temperature sensors
// (tempmod, sensor, curtemp, majthres, minthres, alarmstatus). Rows are told
// apart by the keys they carry.
func ParseEnvironment(body any) (fans, power []EnvItem, temps []Temp) {
	if txt, ok := body.(string); ok {
		return parseEnvironmentText(txt)
	}
	walk(body, nil, func(o, ctx map[string]any) {
		m := lowerKeys(o)
		switch {
		case pick(m, "curtemp", "currenttemp", "temperature", "curtempc") != nil && pick(m, "sensor", "sensorname", "tempsensor") != nil:
			// NX-OS 9.4 (real MDS 9132T 9.4(3) and 9148V 9.4(5) "show
			// environment" in NetApp Harvest's test data,
			// https://github.com/NetApp/harvest/tree/main/cmd/collectors/cisco/plugins/environment/testdata):
			// TABLE_temp_info/ROW_temp_info{mod, sensor, major_thres,
			// minor_thres, cur_temp, alarm_status}, numbers as strings.
			c, ok := dbm(pick(m, "curtemp", "currenttemp", "temperature", "curtempc"))
			if !ok {
				return // a sensor that reads "--" / "N/A": no reading, not 0 °C
			}
			mj, _ := dbm(pick(m, "majthres", "majorthres", "majorthreshold", "majorthresh", "majthresh"))
			mn, _ := dbm(pick(m, "minthres", "minorthres", "minorthreshold", "minorthresh", "minthresh"))
			mod := str(pick(m, "tempmod", "module", "mod", "slot"))
			temps = append(temps, Temp{Module: mod, Sensor: str(pick(m, "sensor", "sensorname", "tempsensor")), Celsius: c, Major: mj, Minor: mn,
				Status: str(pick(m, "alarmstatus", "status", "tempstatus"))})
		case pick(m, "fanname", "fan") != nil && pick(m, "fanstatus", "status") != nil:
			st := str(pick(m, "fanstatus", "status"))
			fans = append(fans, EnvItem{Name: str(pick(m, "fanname", "fan")), Model: str(pick(m, "fanmodel", "model")), Status: st, OK: envOK(st)})
		case pick(m, "psnum", "psname", "powersupply", "ps") != nil && pick(m, "psstatus", "status", "psoperstatus") != nil:
			st := str(pick(m, "psstatus", "psoperstatus", "status"))
			if slotEmpty(st) {
				// An empty PSU bay (a 9706 has 4, a 9710 8, often half
				// filled): listed as "Absent", it is not a fault.
				return
			}
			n := str(pick(m, "psnum", "psname", "powersupply", "ps"))
			if !strings.Contains(strings.ToLower(n), "power") && !strings.HasPrefix(strings.ToLower(n), "ps") {
				n = "Power supply " + n
			}
			power = append(power, EnvItem{Name: n, Model: str(pick(m, "psmodel", "model")), Status: st, OK: envOK(st)})
		}
	})
	return
}

// ParseLicenses reads "show license usage" (TABLE_lic_usage/ROW_lic_usage:
// feature_name, installed_lic_count / ins, lic_count, status, expiry_date).
func ParseLicenses(body any) []License {
	if txt, ok := body.(string); ok {
		return parseLicensesText(txt)
	}
	var out []License
	seen := map[string]bool{}
	walk(body, nil, func(o, _ map[string]any) {
		m := lowerKeys(o)
		f := str(pick(m, "featurename", "feature", "licfeature", "licensename"))
		if f == "" {
			f = smartFeature(m)
		}
		if f == "" || seen[f] {
			return
		}
		seen[f] = true
		l := License{Feature: f, Status: str(pick(m, "status", "licstatus", "state")),
			Expiry: str(pick(m, "expirydate", "expiry", "expires", "expirationdate"))}
		if l.Status == "" {
			l.Status = smartField(m, "status", "export", "auth", "enforce")
		}
		// install_status ("Yes"/"No"): NX-OS lic_usage rows (feature_name,
		// install_status, lic_count, status, expiry, comments) as a Nexus
		// answer shows them; MDS layout not published.
		ins := strings.ToLower(str(pick(m, "ins", "installed", "insflag", "installstatus", "installedliccount")))
		l.Installed = ins == "yes" || ins == "true" || ins == "y" || (ins != "" && ins != "no" && ins != "0" && ins != "false" && ins != "n")
		l.Count = intOf(pick(m, "liccount", "count", "inuse", "usedcount"))
		if l.Count == 0 {
			l.Count = intOf(smartField(m, "count"))
		}
		if !l.Installed && l.Count > 0 { // Smart Licensing: no install flag, a count in use is installed
			l.Installed = true
		}
		out = append(out, l)
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Feature < out[j].Feature })
	return out
}

// Smart Licensing (MDS 9.x, Smart Licensing Using Policy) answers "show
// license usage" with TABLE_show_smart_lic_usage_auth_status (the
// authorization row, no feature) and TABLE_show_smart_lic_usage rows whose
// key names carry a prefix (the layout is not published). smartFeature and
// smartField read such a row by key suffix: the entitlement tag or feature
// name, the count, the status.
func smartFeature(m map[string]any) string {
	for _, suf := range []string{"featurename", "entitlementtag", "entitlement", "tag", "shortname", "name"} {
		if v := smartField(m, suf, "description", "auth", "export", "enforce", "version", "host"); v != "" {
			return v
		}
	}
	return ""
}

// smartField: the value of the key ending in suf (squashed), skipping keys
// that contain any of not. Keys are tried in sorted order, so the answer is
// stable.
func smartField(m map[string]any, suf string, not ...string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
outer:
	for _, k := range keys {
		if !strings.HasSuffix(k, suf) {
			continue
		}
		for _, n := range not {
			if strings.Contains(k, n) {
				continue outer
			}
		}
		if v := strings.TrimSpace(str(m[k])); v != "" {
			return v
		}
	}
	return ""
}

// ParseVSANs reads "show vsan" (TABLE_vsan/ROW_vsan: vsan_id, vsan_name,
// state, oper_state, interop_mode, loadbalancing). VSAN 4079 (evfp
// isolated) and 4094 (isolated) are left out.
func ParseVSANs(body any) []VSAN {
	if txt, ok := body.(string); ok {
		return parseVSANsText(txt)
	}
	byID := map[int]VSAN{}
	walk(body, nil, func(o, _ map[string]any) {
		m := lowerKeys(o)
		idv := pick(m, "vsanid", "vsan", "id")
		if idv == nil || pick(m, "vsanname", "name", "state", "adminstate", "operstate") == nil {
			return
		}
		id := intOf(idv)
		if id <= 0 || id == 4079 || id == 4094 {
			return
		}
		byID[id] = VSAN{ID: id, Name: str(pick(m, "vsanname", "name")), State: str(pick(m, "state", "adminstate")),
			Oper: str(pick(m, "operstate", "operationalstate", "oper")), Interop: str(pick(m, "interopmode", "interop")),
			LB: str(pick(m, "loadbalancing", "lb", "loadbalance"))}
	})
	out := make([]VSAN, 0, len(byID))
	for _, v := range byID {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ParseHardware reads the outputs of HardwareCommands.
func ParseHardware(outs []Output, now time.Time) *Hardware {
	h := &Hardware{At: now}
	for _, o := range outs {
		if o.Err != nil {
			h.Refused = append(h.Refused, fmt.Sprintf("%s: %v", o.Cmd, o.Err))
			continue
		}
		switch o.Cmd {
		case "show inventory":
			h.Items = ParseInventory(o.Body)
		case "show environment":
			h.Fans, h.Power, h.Temps = ParseEnvironment(o.Body)
		case "show license usage":
			h.Licenses = ParseLicenses(o.Body)
		case "show vsan":
			h.VSANs = ParseVSANs(o.Body)
		}
	}
	sort.Strings(h.Refused)
	return h
}

// readHardware reads every hardware command in ONE call; a release that
// breaks the joined call gets each command alone.
func (col *Collector) readHardware(ctx context.Context, now time.Time) error {
	outs, err := col.c.Show(ctx, HardwareCommands...)
	if errors.Is(err, errOutputCount) || errors.Is(err, errTooLarge) {
		slog.Info("hardware: joined call broken, asking one by one", "switch", col.c.src.Name, "err", err)
		outs, err = nil, nil
		for _, c := range HardwareCommands {
			o, e := col.c.Show(ctx, c)
			if e != nil && !errors.Is(e, errOutputCount) && !errors.Is(e, errTooLarge) {
				return e
			}
			if e != nil {
				o = []Output{{Cmd: c, Err: e}}
			}
			outs = append(outs, o[0])
		}
	}
	if err != nil {
		return err
	}
	col.hw = ParseHardware(outs, now)
	// JSON rows the parsers read nothing from (another release's keys): the
	// printed table, remembered for this switch.
	for i, o := range outs {
		if o.Err != nil || !hasRows(o.Body) {
			continue
		}
		if _, isText := o.Body.(string); isText || !hwEmpty(col.hw, o.Cmd) {
			continue
		}
		to := col.textOutput(ctx, o.Cmd)
		if to.Err != nil {
			continue
		}
		one := ParseHardware([]Output{to}, now)
		if hwEmpty(one, o.Cmd) {
			kind := "keys_unread"
			if o.Cmd == "show license usage" { // optional: a note, the switch is read
				kind = "optional_unread"
			}
			sources.Problem(config.TypeMDS, col.c.src.Name, kind,
				fmt.Sprintf("%s: the answer has rows but none could be read, JSON or text (keys seen: %s)", o.Cmd, strings.Join(KeysSeen(15, o.Body), ", ")))
			continue
		}
		outs[i] = to
		col.markText(o.Cmd, now)
	}
	col.hw = ParseHardware(outs, now)
	return nil
}

// HardwareSamples are the state series of one hardware read: temperature per
// sensor and its major threshold, and fan/PSU state (1 ok, 0 not).
func HardwareSamples(sw, fabric string, h *Hardware) []metrics.Sample {
	if h == nil {
		return nil
	}
	base := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric)}
	var out []metrics.Sample
	for _, t := range h.Temps {
		ls := append(append([]metrics.Label{}, base...), metrics.L("module", t.Module), metrics.L("sensor", t.Sensor))
		out = append(out, metrics.NewSample("sanset_mds_temperature_celsius", t.Celsius, h.At, ls...))
		if t.Major > 0 {
			out = append(out, metrics.NewSample("sanset_mds_temperature_major_celsius", t.Major, h.At, ls...))
		}
	}
	for _, x := range append(append([]EnvItem{}, h.Fans...), h.Power...) {
		v := 0.0
		if x.OK {
			v = 1
		}
		out = append(out, metrics.NewSample("sanset_mds_env_ok", v, h.At, append(append([]metrics.Label{}, base...), metrics.L("item", x.Name))...))
	}
	return out
}

// hwEmpty: nothing was read for cmd in h.
func hwEmpty(h *Hardware, cmd string) bool {
	switch cmd {
	case "show inventory":
		return len(h.Items) == 0
	case "show environment":
		return len(h.Fans)+len(h.Power)+len(h.Temps) == 0
	case "show license usage":
		return len(h.Licenses) == 0
	case "show vsan":
		return len(h.VSANs) == 0
	}
	return false
}
