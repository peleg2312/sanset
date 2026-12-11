package gamelab

// MDS lab executor over NX-API (NX-OS 8.x-9.4 on MDS 9000).
//
// The request is the ins_api form SANset's MDS source already sends
// (internal/sources/mds: POST /ins, {"ins_api":{"version":"1.0","type":...,
// "chunk":"0","sid":"1","input":"cmd1 ;cmd2","output_format":"json"}}).
// That client is read-only by construction (it refuses anything but safe
// show commands), so this file has its own small client for the lab switch:
//   - reads are "cli_show_ascii" (the printed text, the cli_show family):
//     "show running-config interface X", "show running-config" (zones) and
//     "show zone status vsan N" are parsed as the operator sees them;
//   - changes are "cli_conf" with the lines joined by " ;" (NX-API enters
//     configuration mode itself).
//   - Each output carries code "200" on success; a refused command makes
//     NX-API answer HTTP 400 with the per-command code, msg and clierror.
//
// NX-OS facts used (MDS 9000 interfaces and fabric configuration guides):
//   - "switchport speed {1000|...|32000|64000|auto [max 2000]}" sets a port's
//     speed; the default (auto) prints no "switchport speed" line. The undo
//     of a port that had no line is "no switchport speed": it puts the
//     default back exactly (an explicit "switchport speed auto" would print a
//     line the port did not have before on releases that show it).
//   - "shutdown" / "no shutdown"; running-config prints "shutdown" for an
//     administratively down port and "no shutdown" for an up one.
//   - Zones: "zone name Z vsan N" then "member ..." / "no member ...";
//     "zoneset activate name ZS vsan N". With enhanced zoning ("show zone
//     status vsan N" prints "mode: enhanced") changes go to a session that
//     "zone commit vsan N" distributes and closes; basic zoning has none.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

func init() {
	executors[MDS] = func(sys System) (Executor, error) {
		hc, err := httpClient(sys)
		if err != nil {
			return nil, err
		}
		return &mdsExec{sys: sys, hc: hc, base: strings.TrimRight(sys.URL, "/")}, nil
	}
}

type mdsExec struct {
	sys  System
	hc   *http.Client
	base string
}

func (e *mdsExec) Preview(a Action) (Preview, error) {
	if err := validate(a, e.sys); err != nil {
		return Preview{}, err
	}
	p := a.Params
	sw := e.sys.Name
	switch a.Kind {
	case "mds-port-speed":
		return Preview{Target: fmt.Sprintf("interface %s on switch %s", p["port"], sw),
			Calls: speedLines(p["port"], p["speed"]),
			Undo:  []string{"interface " + p["port"], "switchport speed <as before>  (or: no switchport speed, when it had none)"}}, nil
	case "mds-port-shut":
		return Preview{Target: fmt.Sprintf("interface %s on switch %s", p["port"], sw),
			Calls: []string{"interface " + p["port"], "shutdown"},
			Undo:  []string{"interface " + p["port"], "no shutdown  (only if it was up before)"}}, nil
	case "mds-zone-member":
		calls := zoneLines(p, "no "+p["member"], true)
		undo := zoneLines(p, p["member"], true)
		return Preview{Target: fmt.Sprintf("zone %s in VSAN %s on switch %s (zoneset %s)", p["zone"], p["vsan"], sw, p["zoneset"]),
			Calls: append(calls[:len(calls)-1], "zone commit vsan "+p["vsan"]+"  (only when the VSAN uses enhanced zoning)"),
			Undo:  append(undo[:len(undo)-1], "zone commit vsan "+p["vsan"]+"  (only when the VSAN uses enhanced zoning)")}, nil
	}
	return Preview{}, fmt.Errorf("gamelab: %s is not an MDS action", a.Kind)
}

func speedLines(port, speed string) []string {
	return []string{"interface " + port, "switchport speed " + speed}
}

func zoneLines(p map[string]string, member string, commit bool) []string {
	l := []string{"zone name " + p["zone"] + " vsan " + p["vsan"], member, "exit",
		"zoneset activate name " + p["zoneset"] + " vsan " + p["vsan"]}
	if commit {
		l = append(l, "zone commit vsan "+p["vsan"])
	}
	return l
}

func (e *mdsExec) Read(ctx context.Context, a Action) (State, error) {
	if err := validate(a, e.sys); err != nil {
		return nil, err
	}
	p := a.Params
	switch a.Kind {
	case "mds-port-speed":
		sp, _, err := e.portConfig(ctx, p["port"])
		if err != nil {
			return nil, err
		}
		return State{"speed": sp}, nil
	case "mds-port-shut":
		_, shut, err := e.portConfig(ctx, p["port"])
		if err != nil {
			return nil, err
		}
		return State{"shutdown": fmt.Sprint(shut)}, nil
	case "mds-zone-member":
		m, err := e.zoneMembers(ctx, p["zone"], p["vsan"])
		if err != nil {
			return nil, err
		}
		return State{"members": strings.Join(m, "\n")}, nil
	}
	return nil, fmt.Errorf("gamelab: %s is not an MDS action", a.Kind)
}

func (e *mdsExec) Apply(ctx context.Context, a Action, _ State) error {
	if err := validate(a, e.sys); err != nil {
		return err
	}
	p := a.Params
	switch a.Kind {
	case "mds-port-speed":
		return e.conf(ctx, speedLines(p["port"], p["speed"]))
	case "mds-port-shut":
		return e.conf(ctx, []string{"interface " + p["port"], "shutdown"})
	case "mds-zone-member":
		cur, err := e.zoneMembers(ctx, p["zone"], p["vsan"])
		if err != nil {
			return err
		}
		if !hasLine(cur, p["member"]) {
			return nil // already out (an Apply tried again)
		}
		enh, err := e.enhanced(ctx, p["vsan"])
		if err != nil {
			return err
		}
		return e.conf(ctx, zoneLines(p, "no "+p["member"], enh))
	}
	return fmt.Errorf("gamelab: %s is not an MDS action", a.Kind)
}

func (e *mdsExec) Undo(ctx context.Context, a Action, b State) error {
	if err := validate(a, e.sys); err != nil {
		return err
	}
	p := a.Params
	switch a.Kind {
	case "mds-port-speed":
		old, err := before(b, "speed", reOldSpeed)
		if err != nil {
			return err
		}
		if old == "auto" {
			return e.conf(ctx, []string{"interface " + p["port"], "no switchport speed"})
		}
		return e.conf(ctx, speedLines(p["port"], old))
	case "mds-port-shut":
		shut, err := before(b, "shutdown", reBool)
		if err != nil {
			return err
		}
		if shut == "true" {
			return nil // it was down before the game: leave it down
		}
		return e.conf(ctx, []string{"interface " + p["port"], "no shutdown"})
	case "mds-zone-member":
		if _, ok := b["members"]; !ok {
			return fmt.Errorf("gamelab: the state before has no members (read it first)")
		}
		if !hasLine(splitMembers(b["members"]), p["member"]) {
			return nil // the line was not there before: nothing to put back
		}
		cur, err := e.zoneMembers(ctx, p["zone"], p["vsan"])
		if err != nil {
			return err
		}
		if hasLine(cur, p["member"]) {
			return nil
		}
		enh, err := e.enhanced(ctx, p["vsan"])
		if err != nil {
			return err
		}
		return e.conf(ctx, zoneLines(p, p["member"], enh))
	}
	return fmt.Errorf("gamelab: %s is not an MDS action", a.Kind)
}

func (e *mdsExec) Same(ctx context.Context, a Action, b State) (bool, string, error) {
	now, err := e.Read(ctx, a)
	if err != nil {
		return false, "", err
	}
	switch a.Kind {
	case "mds-zone-member":
		x, y := splitMembers(b["members"]), splitMembers(now["members"])
		sort.Strings(x)
		sort.Strings(y)
		if strings.Join(x, "\n") != strings.Join(y, "\n") {
			return false, fmt.Sprintf("zone %s members: before %q, now %q", a.Params["zone"], x, y), nil
		}
		return true, "", nil
	default:
		for k, v := range now {
			if b[k] != v {
				return false, fmt.Sprintf("%s %s: before %q, now %q", a.Params["port"], k, b[k], v), nil
			}
		}
		return true, "", nil
	}
}

var (
	reSpeedLine  = regexp.MustCompile(`^\s*switchport speed (\S+(?: max \d+)?)\s*$`)
	reShutLine   = regexp.MustCompile(`^\s*shutdown\s*$`)
	reZoneMode   = regexp.MustCompile(`(?i)\bmode:\s*(enhanced|basic)\b`)
	reZoneHeader = regexp.MustCompile(`^zone name (\S+) vsan (\d+)\s*$`)
)

// portConfig reads "show running-config interface X": the configured speed
// ("auto" when no switchport speed line) and whether it is shut.
func (e *mdsExec) portConfig(ctx context.Context, port string) (speed string, shut bool, err error) {
	txt, err := e.show(ctx, "show running-config interface "+port)
	if err != nil {
		return "", false, err
	}
	speed, inside, seen := "auto", false, false
	for _, ln := range strings.Split(txt, "\n") {
		ln = strings.TrimRight(ln, "\r")
		if strings.HasPrefix(ln, "interface ") {
			inside = strings.TrimSpace(strings.TrimPrefix(ln, "interface ")) == port
			seen = seen || inside
			continue
		}
		if !inside {
			continue
		}
		if m := reSpeedLine.FindStringSubmatch(ln); m != nil {
			speed = m[1]
		}
		if reShutLine.MatchString(ln) {
			shut = true
		}
	}
	if !seen {
		return "", false, fmt.Errorf("gamelab: MDS %s: interface %s not in its running-config", e.sys.Name, port)
	}
	return speed, shut, nil
}

// zoneMembers reads the member lines of zone Z in VSAN N from the
// running-config (the full zone database: "zone name Z vsan N" then
// indented "member ..." lines), normalized to single spaces.
func (e *mdsExec) zoneMembers(ctx context.Context, zone, vsan string) ([]string, error) {
	txt, err := e.show(ctx, "show running-config")
	if err != nil {
		return nil, err
	}
	var out []string
	found, inside := false, false
	for _, ln := range strings.Split(txt, "\n") {
		ln = strings.TrimRight(ln, "\r")
		if m := reZoneHeader.FindStringSubmatch(ln); m != nil {
			inside = m[1] == zone && m[2] == vsan
			found = found || inside
			continue
		}
		if ln == "" || ln[0] != ' ' {
			inside = false
			continue
		}
		if inside {
			if f := strings.Fields(ln); len(f) > 0 && f[0] == "member" {
				out = append(out, strings.Join(f, " "))
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("gamelab: MDS %s: zone %s vsan %s not in its running-config", e.sys.Name, zone, vsan)
	}
	return out, nil
}

// enhanced reads "show zone status vsan N": mode enhanced or basic.
func (e *mdsExec) enhanced(ctx context.Context, vsan string) (bool, error) {
	txt, err := e.show(ctx, "show zone status vsan "+vsan)
	if err != nil {
		return false, err
	}
	m := reZoneMode.FindStringSubmatch(txt)
	if m == nil {
		return false, fmt.Errorf("gamelab: MDS %s: no zoning mode in show zone status vsan %s", e.sys.Name, vsan)
	}
	return strings.EqualFold(m[1], "enhanced"), nil
}

func splitMembers(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func hasLine(l []string, s string) bool {
	s = strings.Join(strings.Fields(s), " ")
	for _, x := range l {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// show runs one show command (cli_show_ascii) and returns its text.
func (e *mdsExec) show(ctx context.Context, cmd string) (string, error) {
	outs, err := e.ins(ctx, "cli_show_ascii", []string{cmd})
	if err != nil {
		return "", err
	}
	s, _ := outs[0].Body.(string)
	return s, nil
}

// conf runs configuration lines in one cli_conf call.
func (e *mdsExec) conf(ctx context.Context, lines []string) error {
	_, err := e.ins(ctx, "cli_conf", lines)
	return err
}

type insOutput struct {
	Input    string `json:"input"`
	Code     string `json:"code"`
	Msg      string `json:"msg"`
	Body     any    `json:"body"`
	CLIError string `json:"clierror"`
}

// ins sends one NX-API ins_api request and checks every output's code.
func (e *mdsExec) ins(ctx context.Context, typ string, cmds []string) ([]insOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"ins_api": map[string]string{
		"version": "1.0", "type": typ, "chunk": "0", "sid": "1",
		"input": strings.Join(cmds, " ;"), "output_format": "json"}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.base+"/ins", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(e.sys.Username, e.sys.Password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: %v", e.sys.Name, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: %v", e.sys.Name, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: HTTP 401 (login refused for user %q)", e.sys.Name, e.sys.Username)
	}
	var r struct {
		API struct {
			Outputs struct {
				Output json.RawMessage `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.API.Outputs.Output) == 0 {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: HTTP %d, not an NX-API answer: %.200s", e.sys.Name, resp.StatusCode, raw)
	}
	var outs []insOutput
	if r.API.Outputs.Output[0] == '[' {
		err = json.Unmarshal(r.API.Outputs.Output, &outs)
	} else {
		var o insOutput
		err = json.Unmarshal(r.API.Outputs.Output, &o)
		outs = []insOutput{o}
	}
	if err != nil {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: %v", e.sys.Name, err)
	}
	for i, o := range outs {
		if o.Code != "200" {
			in := o.Input
			if in == "" && i < len(cmds) {
				in = cmds[i]
			}
			return nil, fmt.Errorf("gamelab: MDS %s refused %q: %s %s %s", e.sys.Name, in, o.Code, o.Msg, strings.TrimSpace(o.CLIError))
		}
	}
	if len(outs) == 0 {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: no output", e.sys.Name)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gamelab: MDS %s NX-API: HTTP %d", e.sys.Name, resp.StatusCode)
	}
	return outs, nil
}

var (
	reNXOSVer    = regexp.MustCompile(`(?m)^\s*(?:NXOS|system):\s+version\s+(\S+)`)
	reDeviceName = regexp.MustCompile(`(?m)^\s*Device name:\s*(\S+)`)
)

// Test runs "show version" (read only): the Settings > Game lab connection test.
func (e *mdsExec) Test(ctx context.Context) (string, error) {
	out, err := e.show(ctx, "show version")
	if err != nil {
		return "", err
	}
	ver, name := "unknown", ""
	if m := reNXOSVer.FindStringSubmatch(out); m != nil {
		ver = m[1]
	}
	if m := reDeviceName.FindStringSubmatch(out); m != nil {
		name = m[1]
	}
	res := fmt.Sprintf("MDS switch %s, NX-OS %s", cmp.Or(name, e.sys.Name), ver)
	if name != "" && !strings.EqualFold(name, e.sys.Name) {
		res += fmt.Sprintf(". Note: the switch calls itself %s; games name it %s, so the lab system's name should be %s", name, e.sys.Name, name)
	}
	return res, nil
}
