package mds

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources"
)

// Inventory is what the topology needs from one switch. It changes rarely, so
// it is read hourly and saved as JSON next to topology.db.
// FlogiState values of Inventory.
const (
	FlogiRead    = "read"
	FlogiRefused = "refused"
	FlogiNPV     = "npv"
	FlogiFailed  = "failed"
)

type Inventory struct {
	Switch    string    `json:"switch"` // source name
	Fabric    string    `json:"fabric"` // A | B | ""
	Collected time.Time `json:"collected"`
	Ports     []Port    `json:"ports"`
	Logins    []Login   `json:"logins"`
	Zones     []Zone    `json:"zones,omitempty"`
	ZonesRead bool      `json:"zones_read"`
	// FlogiState says how "show flogi database" went in this inventory read:
	// FlogiRead, FlogiRefused (refused, zones read), FlogiNPV (FLOGI and
	// zoneset both refused: an NPV-mode switch, its servers log in on the
	// core switch) or FlogiFailed (error, last known logins kept).
	// FlogiWhy is the plain reason. Empty in files saved before the field.
	FlogiState string `json:"flogi_state,omitempty"`
	FlogiWhy   string `json:"flogi_why,omitempty"`
	// ZonesAt is when Zones were last read from this switch (zero in files
	// saved before it: Collected stands in). A failed zoneset read keeps the
	// old zones and their old ZonesAt, so the topology build takes a
	// fabric's zoneset from the switch that read it last, not from a stale copy.
	ZonesAt time.Time `json:"zones_at,omitempty"`
	// Version is the NX-OS release from "show version" (hourly), for the
	// version history and the Rollouts page. Empty when unread.
	Version string `json:"version,omitempty"`
	// SwitchWWN ("show wwn switch") resolves zone members given as
	// "interface fc1/5 swwn <this switch>".
	SwitchWWN string `json:"switch_wwn,omitempty"`
	// Aliases is the device-alias database (alias -> pWWN), read hourly with
	// the zones: it resolves device-alias zone members, also offline ones.
	Aliases map[string]string `json:"aliases,omitempty"`
	// AnalyticsPorts have SAN Analytics on; empty means no flow data from
	// this switch, and AnalyticsNote says why.
	AnalyticsPorts []string `json:"analytics_ports,omitempty"`
	AnalyticsNote  string   `json:"analytics_note,omitempty"`
	// PortChannels: members of each port-channel ("show port-channel
	// database", hourly in the inventory call); kept when a read is refused.
	PortChannels []PortChannel `json:"port_channels,omitempty"`
	// ISLs: the far switch and port of each E/TE port and port-channel
	// ("show topology", hourly in the inventory call; docs/fabric-map.md);
	// kept when a read is refused. ISLsRead is false when never read.
	ISLs     []ISLPeer `json:"isls,omitempty"`
	ISLsRead bool      `json:"isls_read,omitempty"`
	// Hostname is the switch's own name ("show version" host_name) and
	// MgmtIP the address SANset polls: they match this switch to the peer
	// another switch's "show topology" names.
	Hostname string `json:"hostname,omitempty"`
	MgmtIP   string `json:"mgmt_ip,omitempty"`
	// Hardware: chassis, modules, fans, power, temperatures, licences and
	// VSANs (every mds.health_every; docs/fabric-map.md). Nil when unread.
	Hardware *Hardware `json:"hardware,omitempty"`
	// IVRZones: the active IVR zoneset ("show ivr zoneset active", hourly
	// with the zones, only on switches with IVR enabled; kept when a read
	// fails). Each member carries its own VSAN.
	IVRZones []IVRZone `json:"ivr_zones,omitempty"`
	// SmartZoning: VSAN -> smart zoning on, from "show zone status" in the
	// health read (nil: not read yet; the running-config copy stands in).
	SmartZoning map[int]bool `json:"smart_zoning,omitempty"`
	// FCAliasDB: the fcalias database ("vsan/name" -> pWWNs) when "show
	// fcalias" was read for unexpanded zone members; nil otherwise (the
	// running-config copy stands in).
	FCAliasDB map[string][]string `json:"fcalias_db,omitempty"`
}

// Hash is stable for the same content (Collected excluded), so an unchanged
// fabric does not trigger a topology rebuild.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	c.ZonesAt = time.Time{} // moves every hour: no rebuild for it alone
	if inv.Hardware != nil {
		// Temperatures and the read time change every read: no rebuild for them.
		hw := *inv.Hardware
		hw.At = time.Time{}
		hw.Temps = nil
		for _, t := range inv.Hardware.Temps {
			t.Celsius = 0
			hw.Temps = append(hw.Temps, t)
		}
		c.Hardware = &hw
	}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes the inventory to dir/mds-<switch>.json atomically.
func (inv *Inventory) Save(dir string) error {
	return sources.SaveJSON(dir, "mds-"+inv.Switch+".json", inv)
}

// LoadDir reads every saved switch inventory in dir. A missing dir is not an error.
func LoadDir(dir string) ([]*Inventory, error) {
	files, err := filepath.Glob(filepath.Join(dir, "mds-*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Inventory
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var inv Inventory
		if err := json.Unmarshal(b, &inv); err != nil || inv.Switch == "" {
			// One broken file (cut short by a full disk, or written by an
			// older release in another shape) must not stop the topology
			// build for every source: that switch is left out until its
			// collector writes it again (hourly).
			if err == nil {
				err = errors.New("no switch name")
			}
			sources.Problem(config.TypeMDS, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "mds-"), ".json"), "inventory_unreadable",
				fmt.Sprintf("%s: %v: left out of the topology until the next hourly read", filepath.Base(f), err))
			continue
		}
		out = append(out, &inv)
	}
	return out, nil
}

// Collector runs the 5-minute cycle for one switch.
type Collector struct {
	c        *Client
	dupSaid  string // duplicate-switch text last logged (dupswitch.go)
	Dir      string // where Save writes; empty = keep in memory only
	inv      *Inventory
	invAt    time.Time
	lastHash string
	// matched: fuzzy metric -> NX-OS keys that fed it in the last cycle (for probe).
	matched map[string]map[string]bool
	// optics: last SFP readings (hourly); opticsOff when the release refused the command.
	optics    map[string]*Optic
	opticsAt  time.Time
	opticsOff time.Time
	// opticsTried: the last attempt (a failed read waits 30 minutes).
	opticsTried time.Time
	// health: last switch health read (every mds.health_every);
	// healthSkip: commands that broke a joined call, left out for a week.
	health      *Health
	healthAt    time.Time
	clockLoc    *time.Location // the switch's zone from "show clock", cached for ClockEvery
	clockAt     time.Time
	healthTried time.Time
	healthSkip  map[string]time.Time
	// cfgDay: UTC day of the last kept running-config copy; cfgAt its read
	// time; cfgTried the last attempt (retried after an hour).
	cfgDay string
	cfgAt  time.Time
	// cfgAnalytics: ports the last running-config copy enables SAN
	// Analytics on (second opinion for readAnalytics); cfgRead: it was read.
	cfgAnalytics []string
	cfgRead      bool
	cfgTried     time.Time
	// swwn: this switch's WWN, read once ("show wwn switch"); swwnTried
	// spaces out the asks while a release refuses it.
	swwn      string
	swwnTried time.Time
	// aliasOff: when the device-alias database was last refused.
	aliasOff time.Time
	// ivrOff: when "show ivr zoneset active" was last refused (no IVR).
	ivrOff time.Time
	// pcOff: when "show port-channel database" was last refused (asked again a day later).
	pcOff time.Time
	// topoOff: when "show topology" was last refused (asked again a day later).
	topoOff time.Time
	// hw: last hardware read (every mds.health_every); hwTried spaces out retries.
	hw      *Hardware
	hwAt    time.Time
	hwTried time.Time
	// chunked: commands the last cycles read in chunk mode (for probe).
	chunked map[string]bool
	// counterOff: extra counter commands with no JSON on this release, by
	// when they were last refused (asked again a day later).
	counterOff map[string]time.Time
	// textRead: commands read as printed text because their JSON was
	// refused or unreadable on this release (for probe).
	textRead map[string]bool
	// textPref: commands whose JSON parsed to nothing on this switch although
	// it had rows, by when the printed form was first used; read as text
	// first for a day (keys.go).
	textPref map[string]time.Time
	// flogiNote says why this switch's FLOGI database was not read in the
	// last inventory read (for probe); "" when it was.
	flogiNote string
	// invTried: the last inventory attempt; a failed one is asked again
	// after invRetry, not every cycle (it is the heaviest call: FLOGI,
	// zoneset, chunk mode). invErr: why the last attempt failed ("" = read).
	invTried time.Time
	invErr   string
	// loginsAt: when FLOGI was last read (zero: not in this process; the
	// logins came from the saved file). loginsErr: why the last FLOGI read
	// failed while the rest of the inventory was read and kept ("" = read).
	loginsAt  time.Time
	loginsErr string
	// reason: the last cycle's Reason, so a change is logged once.
	reason string
	// ifTextAt: when "show interface" was last read as printed text because
	// its JSON gave no port (refused, or keys this parser does not know).
	// For a day the JSON is not asked; then it is tried again.
	ifTextAt time.Time
	// invPend: inventory commands of the current round not read yet (a slow
	// switch reached the cycle deadline): asked first, after the counters,
	// in the next cycles. invParts: the answers read so far in the round;
	// invRound: the cycles the round has used. The last good inventory is
	// served until the round is complete.
	invPend  []string
	invParts map[string]Output
	invRound int
	// healthPend, healthParts, healthRound: the same for the health read.
	healthPend  []string
	healthParts []Output
	healthRound int
	// cmdTime: the answer time last seen per command, so a command is not
	// started when the cycle deadline would cut it.
	cmdTime map[string]time.Duration
	// itl: the per initiator-target-LUN read's state (itl.go).
	itl *ITLState
	// dirl: DIRL rate limits, asked in the counter call where configured (dirl.go).
	dirl dirlState
}

// HealthUnreadKind: the source problem kind that says why a switch's health
// was not read (or is still being read); the Switch health page shows it.
const HealthUnreadKind = "health_unread"

// carryRounds: cycles a carried-over read may use before its unread
// commands count as failed (and the next round starts from scratch).
const carryRounds = 6

// minCmdTime: the least time left before the cycle deadline for which a
// command other than the counters is started (when none was seen for it).
var minCmdTime = 10 * time.Second

// carryError: a read that continues in the next cycle (not a failure).
type carryError struct {
	what        string
	done, total int
}

func (e *carryError) Error() string {
	return fmt.Sprintf("%s continues next cycle: %d of %d commands read (slow switch, cycle deadline)", e.what, e.done, e.total)
}

// fits: whether cmd can still be answered before ctx's deadline, from the
// answer time seen for it (at least minCmdTime, plus a quarter).
func (col *Collector) fits(ctx context.Context, cmd string) bool {
	dl, ok := ctx.Deadline()
	if !ok {
		return ctx.Err() == nil
	}
	need := max(col.cmdTime[cmd], minCmdTime)
	need += need / 4
	if w := answerWait(col.c.src); need > w {
		need = w // the client gives up then anyway
	}
	return time.Until(dl) >= need
}

// timedOne is showOne that keeps the answer time seen for cmd: the time
// taken, decaying slowly when faster; a call cut by the deadline counts
// double (it would have taken longer), up to mds.answer_timeout.
func (col *Collector) timedOne(ctx context.Context, cmd string) Output {
	t := time.Now()
	o := col.showOne(ctx, cmd)
	col.noteTime(cmd, time.Since(t), o.Err != nil && ctx.Err() != nil)
	return o
}

// flowsKey: the cmdTime entry of the per-cycle SAN Analytics flow read.
const flowsKey = "analytics flows"

// noteTime keeps the answer time d seen for cmd; cut: the deadline ended it.
func (col *Collector) noteTime(cmd string, d time.Duration, cut bool) {
	if col.cmdTime == nil {
		col.cmdTime = map[string]time.Duration{}
	}
	old := col.cmdTime[cmd]
	switch {
	case cut:
		d = min(max(old, 2*d), answerWait(col.c.src))
	case d < old:
		d = (old + d) / 2
	}
	col.cmdTime[cmd] = d
}

// ifaceText reads cmd ("show interface") as printed text.
func (col *Collector) ifaceText(ctx context.Context, cmd string) (string, time.Time, error) {
	t, err := col.c.ShowText(ctx, cmd)
	if err == nil && len(t) != 1 {
		err = fmt.Errorf("mds: %q as text: %d outputs", cmd, len(t))
	}
	if err == nil && t[0].Err != nil {
		err = t[0].Err
	}
	if err != nil {
		return "", time.Time{}, err
	}
	txt, _ := t[0].Body.(string)
	return txt, t[0].At, nil
}

// invRetry: how long a failed hourly inventory read waits before the next try.
const invRetry = 15 * time.Minute

// NewCollector wraps a client.
func NewCollector(c *Client, dir string) *Collector {
	col := &Collector{c: c, Dir: dir}
	// A new collector (restart, leader failover, config reload) starts from
	// the switch's saved inventory, so the first hourly read that fails
	// part way (zoneset, device-alias, port-channel or topology read
	// refused) keeps what was known instead of saving it away.
	col.inv = loadSaved(dir, c.src.Name)
	return col
}

// upFPorts counts the ports up in F or TF mode: each has at least one login.
func upFPorts(ports []Port) int {
	n := 0
	for _, p := range ports {
		m := strings.ToUpper(strings.TrimSpace(p.Mode))
		st := strings.ToLower(strings.TrimSpace(p.State))
		if (m == "F" || m == "TF") && (st == "up" || st == "trunking") {
			n++
		}
	}
	return n
}

// loadSaved reads dir/mds-<name>.json; nil when absent or unreadable.
func loadSaved(dir, name string) *Inventory {
	if dir == "" || name == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, sources.SafeName("mds-"+name+".json")))
	if err != nil {
		return nil
	}
	var inv Inventory
	if json.Unmarshal(b, &inv) != nil || inv.Switch != name {
		return nil
	}
	return &inv
}

// Result of one cycle.
type Result struct {
	Samples []metrics.Sample // counters, stamped with the time the switch answered (NX-API has no sample time)
	State   []metrics.Sample
	Pull    metrics.PullResult
	// Inventory is set when this cycle read a changed inventory.
	Inventory *Inventory
}

const inventoryEvery = time.Hour

// flogiRetryAfter: an inventory read whose FLOGI failed is tried again this
// much later (the rest of it was kept).
const flogiRetryAfter = invRetry

// refusedCmd: the switch answered and refused the command (not a timeout,
// a too-large answer or a release without JSON for it).
func refusedCmd(ctx context.Context, err error) bool {
	return err != nil && !errors.Is(err, errNoAnswer) && !errors.Is(err, errTooLarge) && !errors.Is(err, errNoJSON) && ctx.Err() == nil
}

// knownLogins: the logins of the last inventory, from memory or, after a
// restart or a leader change, from the file the collector saved.
func (col *Collector) knownLogins() []Login {
	if col.inv != nil {
		return col.inv.Logins
	}
	if col.Dir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(col.Dir, sources.SafeName("mds-"+col.c.src.Name+".json")))
	if err != nil {
		return nil
	}
	var saved Inventory
	if json.Unmarshal(b, &saved) != nil {
		return nil
	}
	return saved.Logins
}

// Cycle reads the counters and, hourly, FLOGI and the active zoneset in one
// NX-API call. Hourly a second call checks SAN Analytics; on a switch that
// has it, one more call per cycle reads the initiator-target flow totals.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := col.c.src
	c0, t0 := col.c.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeMDS, Instance: src.Name}}

	// ifCmd: the counter command with the port rows ("show interface").
	// A release whose JSON for it gives no port is read as printed text.
	ifCmd := ""
	if len(src.MDS.CounterCommands) > 0 {
		ifCmd = src.MDS.CounterCommands[0]
	}
	canText := strings.EqualFold(strings.TrimSpace(ifCmd), "show interface")
	textIf := canText && !col.ifTextAt.IsZero() && now.Sub(col.ifTextAt) < 24*time.Hour
	var cmds []string
	for k, c := range src.MDS.CounterCommands {
		if k == 0 && textIf {
			continue // read as text below; its JSON is tried again a day later
		}
		if k > 0 && now.Sub(col.counterOff[c]) < 24*time.Hour {
			continue // no JSON on this release: asked again a day later
		}
		cmds = append(cmds, c)
	}
	// DIRL state rides with the counters (dirl.go): only on a release that
	// has DIRL and a switch whose config turns it on.
	askDIRL := col.dirlWanted(now)
	if askDIRL {
		cmds = append(cmds, cmdDIRL)
	}
	counterCmds := append(append([]string(nil), src.MDS.CounterCommands...), cmdDIRL)
	// An inventory round a slow switch could not finish before the cycle
	// deadline continues with the commands not read yet.
	cont := len(col.invPend) > 0
	wantInv := cont || (col.inv == nil || now.Sub(col.invAt) >= inventoryEvery) && now.Sub(col.invTried) >= invRetry
	if cont {
		cmds = append(cmds, col.invPend...)
	} else if wantInv {
		col.invTried = now
		col.invParts, col.invRound = map[string]Output{}, 0
		cmds = append(cmds, cmdFLOGI)
		if src.MDS.ReadZones() {
			cmds = append(cmds, cmdZoneset)
			if now.Sub(col.aliasOff) >= 24*time.Hour {
				cmds = append(cmds, cmdAliases)
			}
			if now.Sub(col.ivrOff) >= 24*time.Hour {
				// Refused where IVR is not enabled: asked again a day later.
				cmds = append(cmds, cmdIVR)
			}
		}
		if now.Sub(col.pcOff) >= 24*time.Hour {
			cmds = append(cmds, cmdPortChannel)
		}
		if now.Sub(col.topoOff) >= 24*time.Hour {
			cmds = append(cmds, cmdTopology)
		}
		// Last, so a release that rejects it cannot shift the other outputs.
		cmds = append(cmds, cmdVersion)
	}
	var textOnly []string
	if wantInv && !cont {
		cmds, textOnly = col.splitTextPref(cmds, now)
	}
	// Counters first, always: on a text-mode switch the printed
	// "show interface" is its own call, before anything else.
	var ifTxt string
	var ifTxtAt time.Time
	var ifTxtErr error
	if textIf {
		ifTxt, ifTxtAt, ifTxtErr = col.ifaceText(ctx, ifCmd)
	}
	nc := countersIn(cmds, counterCmds)
	var outs []Output
	var left []string // inventory commands carried over to the next cycle
	var err error
	ask := func() {
		switch {
		case len(cmds) == 0:
		case wantInv && col.c.Slow():
			// A slow switch splits every call into one command each. Counters
			// go in their own call first: a cycle deadline hit during a slow
			// inventory command must not throw away counters already read.
			outs, left, err = col.showSplit(ctx, cmds, nc)
		default:
			outs, err = col.c.Show(ctx, cmds...)
		}
	}
	ask()
	if askDIRL && errors.Is(err, errOutputCount) {
		// A release that stops a joined call at a command it does not know:
		// DIRL is left out for a day and the call asked again without it.
		col.dirl.off = now
		slog.Info("joined call stopped at the DIRL status, left out for a day", "switch", src.Name)
		cmds = slices.DeleteFunc(cmds, func(c string) bool { return c == cmdDIRL })
		nc--
		outs, left, err = nil, nil, nil
		ask()
	}
	if errors.Is(err, errTooLarge) || errors.Is(err, errOutputCount) || (err != nil && wantInv && ctx.Err() == nil && !errors.Is(err, httpx.ErrNotReadOnly) && !unreachable(err)) {
		if !errors.Is(err, errTooLarge) && !errors.Is(err, errOutputCount) {
			// A timeout or any other failure of the joined hourly call:
			// counters must not wait on the slow inventory commands.
			slog.Info("joined inventory call failed, asking one by one", "switch", src.Name, "err", err)
		}
		// The switch stopped at a command it rejects, or the joined answer
		// is too large: counters alone, then each inventory command alone,
		// so one bad command costs only itself.
		joinErr := err
		outs, left, err = col.showSplit(ctx, cmds, nc)
		if err == nil && len(outs) == 0 && len(left) == len(cmds)-nc && len(left) > 0 && joinErr != nil &&
			!errors.Is(joinErr, errTooLarge) && !errors.Is(joinErr, errOutputCount) {
			// Nothing was asked one by one (the deadline left no room) and
			// nothing answered: the joined call's own failure (HTTP 500, reset)
			// is the cycle's answer, not "continues next cycle".
			err = joinErr
		}
	}
	if err == nil && len(outs) < nc {
		err = fmt.Errorf("mds: asked %d counter commands, got %d answers: %w", nc, len(outs), errOutputCount)
	}
	if err == nil {
		// One output too large for a joined reply: read it alone, chunked if need be.
		// One with no JSON on this release (NX-OS 8.2): its printed form.
		for i := range outs {
			if errors.Is(outs[i].Err, errTooLarge) || errors.Is(outs[i].Err, errNoJSON) && textForms[outs[i].Cmd] {
				outs[i] = col.showOne(ctx, outs[i].Cmd)
			}
		}
	}
	var errs []error
	// side: what failed besides the counters, for the Sources page (Reason).
	var side []string
	if err != nil && textIf && ifTxtErr == nil {
		// The printed show interface came back: its counters are kept; the
		// rest of this cycle's reads wait for the next one.
		errs = append(errs, err)
		side = append(side, "other counter and inventory commands: "+Why(err))
		outs, nc, err, left, wantInv = nil, 0, nil, nil, false
	}
	if err != nil {
		r.Pull.Reason = Why(err)
		col.logReason(r.Pull.Reason, 0)
		return col.finish(r, t0, c0, err)
	}
	var bodies []any
	// Counters are stamped with the time the switch answered them.
	at := now
	var ifBody any     // the JSON show interface answer
	ifRefused := false // it has no JSON on this release
	for _, o := range outs[:nc] {
		if o.Cmd == cmdDIRL {
			if why := col.dirlAnswer(ctx, o, now); why != "" {
				side = append(side, why)
			}
			continue
		}
		if o.Cmd == ifCmd && canText && errors.Is(o.Err, errNoJSON) {
			ifRefused = true // read as printed text below
			continue
		}
		if o.Err != nil && o.Cmd != ifCmd && errors.Is(o.Err, errNoJSON) {
			// An extra counter command this release prints only as text
			// (NX-OS 8.2: "show interface counters detailed"): its counters
			// (TxWait, credit loss) stay empty; not a failed cycle.
			if col.counterOff == nil {
				col.counterOff = map[string]time.Time{}
			}
			col.counterOff[o.Cmd] = now
			slog.Info("counter command has no JSON on this release, left out for a day", "switch", src.Name, "cmd", o.Cmd)
			continue
		}
		if o.Err != nil {
			errs = append(errs, o.Err)
			side = append(side, Why(o.Err))
			continue
		}
		bodies = append(bodies, o.Body)
		if o.Cmd == ifCmd {
			ifBody = o.Body
		}
		if !o.At.IsZero() {
			at = o.At
		}
	}
	textNote := ""
	switch {
	case textIf && ifTxtErr != nil:
		errs = append(errs, fmt.Errorf("%s as text: %w", ifCmd, ifTxtErr))
		side = append(side, ifCmd+" as text: "+Why(ifTxtErr))
	case textIf:
		bodies = append(bodies, ifaceTextRows(ifTxt))
		if !ifTxtAt.IsZero() {
			at = ifTxtAt
		}
	case canText && (ifRefused || ifBody != nil && len(ParseInterfaces(ifBody)) == 0):
		// JSON refused, or in a layout with no port this parser knows: the
		// printed table is the same on every release. Kept for a day.
		txt, tat, terr := col.ifaceText(ctx, ifCmd)
		rows := ifaceTextRows(txt)
		switch {
		case terr != nil:
			textNote = "; as printed text: " + Why(terr)
		case len(rows) == 0:
			textNote = "; the printed text has no port line either"
		default:
			col.ifTextAt = now
			slog.Info("show interface JSON gave no port, read as printed text (JSON tried again in a day)", "switch", src.Name, "json_refused", ifRefused, "ports", len(rows))
			bodies = append(bodies, rows)
			if !tat.IsZero() {
				at = tat
			}
		}
	}
	if textIf && ifTxtErr == nil || !col.ifTextAt.IsZero() && col.ifTextAt.Equal(now) {
		if col.textRead == nil {
			col.textRead = map[string]bool{}
		}
		col.textRead[ifCmd] = true
	}
	ifaces := ParseInterfaces(bodies...)
	countersFailed := ifRefused || textNote != "" || textIf && ifTxtErr != nil
	if len(ifaces) == 0 && (len(bodies) > 0 || ifRefused) || textNote != "" {
		// The switch answered but no port came out: keys this parser does not
		// know (a new release), not a switch with no ports. Never "ok, 0 ports".
		// The keys seen go into the error, so a site log tells the layout.
		seen := "none"
		kb := bodies
		if ifBody != nil {
			kb = []any{ifBody}
		}
		if ks := KeysSeen(15, kb...); len(ks) > 0 {
			seen = strings.Join(ks, ", ")
		}
		if ifRefused {
			seen = "JSON refused (no JSON on this release)"
		}
		e := fmt.Errorf("counters answered but no port read (keys seen: %s%s): check the show interface keys on this release (sanset probe -capture)", seen, textNote)
		errs = append(errs, e)
		side = append(side, e.Error())
	}
	col.matched = map[string]map[string]bool{}
	for _, f := range ifaces {
		_, m := f.Counters()
		for metric, keys := range m {
			if col.matched[metric] == nil {
				col.matched[metric] = map[string]bool{}
			}
			col.matched[metric][keys] = true
		}
	}

	flogiRetry := false
	assemble := wantInv
	if wantInv {
		if col.invParts == nil {
			col.invParts = map[string]Output{}
		}
		for _, o := range outs[nc:] {
			col.invParts[o.Cmd] = o
		}
		for _, c := range textOnly {
			o := col.textOutput(ctx, c)
			if o.Err != nil {
				delete(col.textPref, c) // JSON next time
			}
			col.invParts[c] = o
		}
		col.invPend = left
		col.invRound++
		switch {
		case len(left) > 0 && col.invRound < carryRounds:
			// A slow switch ran out of cycle time: the rest is asked first
			// in the next cycles; the last good inventory is served meanwhile.
			assemble = false
			ce := &carryError{what: "inventory", done: len(col.invParts), total: len(col.invParts) + len(left)}
			side = append(side, ce.Error())
			slog.Info("mds: inventory read continues next cycle", "switch", src.Name, "read", ce.done, "of", ce.total, "left", left)
		case len(left) > 0:
			for _, c := range left {
				delete(col.cmdTime, c) // measured afresh next round, not skipped for good
				col.invParts[c] = Output{Cmd: c, Err: fmt.Errorf("%w: not read in %d cycles before the cycle deadline (slow switch)", errNoAnswer, carryRounds)}
			}
			col.invPend = nil
		}
	}
	if assemble {
		byCmd := col.invParts
		col.invParts, col.invPend, col.invRound = nil, nil, 0
		inv := &Inventory{Switch: src.Name, Fabric: src.MDS.Fabric, Collected: now}
		fl := byCmd[cmdFLOGI]
		ok := fl.Err == nil
		col.flogiNote = ""
		col.loginsErr = ""
		flogiRefused, npv := false, false
		if ok {
			inv.Logins = ParseFLOGI(fl.Body)
			inv.Logins = col.checkFLOGI(ctx, fl.Body, inv.Logins)
			col.loginsAt = now
		} else {
			// FLOGI unread: the ports, zones and the rest are still saved,
			// with the last known logins (from memory, or the saved file
			// after a restart), and the next try is in 15 minutes, not every
			// cycle (each try re-ran every inventory command and the
			// analytics check).
			inv.Logins = col.knownLogins()
			flogiRefused = len(inv.Logins) == 0 && refusedCmd(ctx, fl.Err)
			ok, flogiRetry = true, true
		}
		if src.MDS.ReadZones() {
			z := byCmd[cmdZoneset]
			if z.Err == nil {
				inv.Zones, inv.ZonesRead = ParseZones(z.Body), true
				inv.ZonesAt = now
			}
			if z.Err == nil && ZonesWithoutMembers(inv.Zones) {
				// Zone rows read, member rows in a layout the parser does not
				// know: every HBA would look unzoned. Read the printed zoneset.
				sources.Problem(config.TypeMDS, src.Name, "zone_members_unread",
					fmt.Sprintf("%d zones read from JSON without one member; asking the printed zoneset", len(inv.Zones)))
				inv.Zones, inv.ZonesRead = nil, false // not read until the printed zoneset says otherwise
			}
			if z.Err != nil && !errors.Is(z.Err, errNoAnswer) || z.Err == nil && len(inv.Zones) == 0 && z.Body != nil {
				// No JSON on this release, or JSON in a layout the parser
				// does not know: the printed zoneset is the same everywhere.
				if zs, err := col.zonesText(ctx); err == nil && len(zs) > 0 {
					inv.Zones, inv.ZonesRead, z.Err = zs, true, nil
					inv.ZonesAt = now
				} else if z.Err == nil && hasRows(z.Body) {
					sources.Problem(config.TypeMDS, src.Name, "keys_unread",
						fmt.Sprintf("%s: the answer has rows but no zone could be read, JSON or text (keys seen: %s)", cmdZoneset, strings.Join(KeysSeen(15, z.Body), ", ")))
					// Rows the parser cannot read are not "no zones": every HBA
					// would show "no zone". Not read; the last good zones stay.
					inv.Zones, inv.ZonesRead = nil, false
				}
			}
			// Zones made of fcaliases the zoneset did not expand: their pWWNs
			// come from "show fcalias" (one text call, only when needed).
			if inv.ZonesRead && HasFCAliasRefs(inv.Zones) {
				if t, err := col.c.ShowText(ctx, cmdFCAlias); err == nil && len(t) == 1 && t[0].Err == nil {
					txt, _ := t[0].Body.(string)
					pw, al := ParseFCAliases(txt)
					ResolveFCAliases(inv.Zones, pw, al)
					inv.FCAliasDB = pw
				} else {
					sources.Problem(config.TypeMDS, src.Name, "fcalias_unread",
						fmt.Sprintf("zones hold fcalias members, but %s could not be read: their HBAs may show as in no zone (%v)", cmdFCAlias, err))
				}
			}
			// An NPV-mode MDS refuses both for good: it has no FLOGI
			// database and no zoning (its servers log in through the core
			// switch's port, zoned there). A note, not a failed cycle.
			npv = flogiRefused && refusedCmd(ctx, z.Err)
			if npv {
				sources.Problem(config.TypeMDS, src.Name, "zoneset_refused", fmt.Sprintf("%v (NPV mode?)", z.Err))
			} else if z.Err != nil {
				errs = append(errs, z.Err)
				side = append(side, "zones not read, last ones kept: "+Why(z.Err))
			}
			if a, asked := byCmd[cmdAliases]; asked && a.Err == nil {
				inv.Aliases = ParseDeviceAliases(a.Body)
				if len(inv.Aliases) == 0 {
					if txt, ok := col.textIfEmpty(ctx, cmdAliases, a.Body, now, func(t string) int { return len(ParseDeviceAliases(t)) }); ok {
						inv.Aliases = ParseDeviceAliases(txt)
					}
				}
			} else {
				if asked { // refused or failed: asked again a day later; not an error (aliases only help)
					col.aliasOff = now
					slog.Info("device-alias database not read", "switch", src.Name, "err", a.Err)
				}
				if col.inv != nil {
					inv.Aliases = col.inv.Aliases // keep what we knew
				}
			}
			if len(inv.Aliases) == 0 {
				inv.Aliases = nil
			}
			col.readIVR(ctx, inv, byCmd, now)
			inv.SwitchWWN = col.switchWWN(ctx, now)
		}
		inv.FlogiState = FlogiRead
		switch {
		case npv:
			inv.FlogiState, inv.FlogiWhy = FlogiNPV, Why(fl.Err)
			col.flogiNote = "refused (" + fl.Err.Error() + "): no FLOGI database or zoning on this switch (NPV mode?); its servers show on the core switch"
			sources.Problem(config.TypeMDS, src.Name, "flogi_refused", col.flogiNote)
			flogiRetry = false // asked hourly, like the rest
		case fl.Err != nil:
			inv.FlogiState, inv.FlogiWhy = FlogiFailed, Why(fl.Err)
			if flogiRefused {
				inv.FlogiState = FlogiRefused
			}
			col.flogiNote = fmt.Sprintf("not read (%v): kept the %d last known logins", fl.Err, len(inv.Logins))
			col.loginsErr = cmdFLOGI + ": " + Why(fl.Err)
			errs = append(errs, fl.Err)
		}
		if pc, asked := byCmd[cmdPortChannel]; asked && pc.Err == nil {
			inv.PortChannels = ParsePortChannels(pc.Body)
			if len(inv.PortChannels) == 0 {
				if txt, ok := col.textIfEmpty(ctx, cmdPortChannel, pc.Body, now, func(t string) int { return len(ParsePortChannelsText(t)) }); ok {
					inv.PortChannels = ParsePortChannelsText(txt)
				}
			}
		} else {
			if asked { // refused or failed: not an error (membership only helps), asked again a day later
				col.pcOff = now
				slog.Info("port-channel database not read", "switch", src.Name, "err", pc.Err)
			}
			if col.inv != nil {
				inv.PortChannels = col.inv.PortChannels // keep what we knew
			}
		}
		if len(inv.PortChannels) == 0 {
			inv.PortChannels = nil
		}
		if t, asked := byCmd[cmdTopology]; asked && t.Err == nil {
			if txt, ok := t.Body.(string); ok {
				inv.ISLs = ParseTopologyText(txt)
			} else {
				inv.ISLs = ParseTopology(t.Body)
				if len(inv.ISLs) == 0 {
					if txt, ok := col.textIfEmpty(ctx, cmdTopology, t.Body, now, func(x string) int { return len(ParseTopologyText(x)) }); ok {
						inv.ISLs = ParseTopologyText(txt)
					}
				}
			}
			inv.ISLsRead = true
		} else {
			if asked { // refused or failed: not an error (peers only help), asked again a day later
				col.topoOff = now
				slog.Info("show topology not read", "switch", src.Name, "err", t.Err)
			}
			if col.inv != nil {
				inv.ISLs, inv.ISLsRead = col.inv.ISLs, col.inv.ISLsRead // keep what we knew
			}
		}
		if len(inv.ISLs) == 0 {
			inv.ISLs = nil
		}
		inv.MgmtIP = col.c.Host()
		inv.Hardware = col.hw
		if col.health != nil && col.health.SmartZoning != nil {
			inv.SmartZoning = col.health.SmartZoning
		} else if col.inv != nil {
			inv.SmartZoning = col.inv.SmartZoning
		}
		// The site runs NX-OS 8.4 to 9.4; the Sources page shows each switch's release.
		if v := byCmd[cmdVersion]; v.Err == nil {
			if ver := nxosVersion(v.Body); ver != "" {
				metrics.SourceInfo(config.TypeMDS, src.Name, ver)
				inv.Version = ver
			}
			if m, ok := v.Body.(map[string]any); ok {
				inv.Hostname = str(first(m, nil, "host_name", "hostname"))
			}
		} else if col.inv != nil {
			inv.Version, inv.Hostname = col.inv.Version, col.inv.Hostname // unread this hour: not an upgrade
		}
		for _, name := range sortedNames(ifaces) {
			inv.Ports = append(inv.Ports, ifaces[name].Port)
		}
		if !col.fits(ctx, queryPorts) {
			// No time left this cycle (slow switch): the last check is kept.
			if col.inv != nil {
				inv.AnalyticsPorts, inv.AnalyticsNote = col.inv.AnalyticsPorts, col.inv.AnalyticsNote
			}
		} else if ports, note, err := col.readAnalytics(ctx); err != nil {
			errs = append(errs, fmt.Errorf("analytics check: %w", err))
			side = append(side, "analytics check: "+Why(err))
			if col.inv != nil { // keep what we knew
				inv.AnalyticsPorts, inv.AnalyticsNote = col.inv.AnalyticsPorts, col.inv.AnalyticsNote
			}
		} else {
			inv.AnalyticsPorts, inv.AnalyticsNote = ports, note
		}
		// An answer with no login while F ports are up is not an empty
		// switch: a release whose FLOGI layout the parser does not know, or a
		// cut-short chunked read. Saving it would call every HBA on the switch
		// "not logged in": keep the last logins and say why.
		if n := upFPorts(inv.Ports); ok && !flogiRefused && len(inv.Logins) == 0 && n > 0 {
			err := fmt.Errorf("show flogi database: no login read although %d F ports are up", n)
			if col.inv != nil && len(col.inv.Logins) > 0 {
				inv.Logins = col.inv.Logins
				err = fmt.Errorf("%w: kept the last %d logins", err, len(inv.Logins))
			} else {
				ok = false
			}
			slog.Warn("flogi read gave no login", "switch", src.Name, "err", err)
			errs = append(errs, err)
		}
		// Keep the last good inventory if this read failed or came back empty.
		switch {
		case !ok:
			col.invErr = cmdFLOGI + ": " + Why(fl.Err)
		case len(inv.Ports) == 0:
			col.invErr = "no ports in the counters"
		default:
			col.invErr = ""
		}
		if col.invErr != "" {
			slog.Warn("mds: inventory not read, keeping the last one", "switch", src.Name, "why", col.invErr,
				"kept_from", keptFrom(col.invAt), "next_try", now.Add(invRetry))
		}
		if ok && len(inv.Ports) > 0 {
			if col.inv != nil && !inv.ZonesRead && col.inv.ZonesRead {
				inv.Zones, inv.ZonesRead = col.inv.Zones, true // zone read failed: keep the old zones
				inv.ZonesAt = col.inv.ZonesAt
				if inv.ZonesAt.IsZero() {
					inv.ZonesAt = col.inv.Collected
				}
			}
			col.inv, col.invAt = inv, now
			if flogiRetry {
				col.invAt = now.Add(flogiRetryAfter - inventoryEvery)
			}
			// Saved on every (hourly) read, not only on change: a saved
			// file that was lost or broken (crash, full disk) is rewritten
			// within the hour. The build key ignores collected: no rebuild.
			if col.Dir != "" {
				if err := inv.Save(col.Dir); err != nil {
					errs = append(errs, err)
				}
			}
			if h := inv.Hash(); h != col.lastHash {
				col.lastHash, r.Inventory = h, inv
			}
		}
	}

	if col.inv != nil {
		fillPortChannelSpeed(ifaces, col.inv.PortChannels) // no speed on its row: its members' sum
	}
	var pcs []PortChannel
	if col.inv != nil {
		pcs = col.inv.PortChannels
	}
	r.Samples = Samples(src.Name, src.MDS.Fabric, ifaces, at, pcs...)
	if col.inv != nil && len(col.inv.AnalyticsPorts) > 0 && !col.fits(ctx, flowsKey) {
		// A slow switch with no cycle time left after a carried-over read:
		// flow totals are cumulative, the next cycle's read covers this one.
		side = append(side, "flows: no cycle time left (slow switch), read next cycle")
	} else if col.inv != nil && len(col.inv.AnalyticsPorts) > 0 {
		ft := time.Now()
		flows, fat, err := col.readFlows(ctx)
		col.noteTime(flowsKey, time.Since(ft), err != nil && ctx.Err() != nil)
		var pe *PartialError
		if err != nil && !errors.As(err, &pe) {
			errs = append(errs, err)
			side = append(side, "flows: "+Why(err))
		} else {
			if pe != nil {
				errs = append(errs, err)
			}
			if fat.IsZero() {
				fat = now
			}
			r.Samples = append(r.Samples, FlowSamples(src.Name, src.MDS.Fabric, flows, fat)...)
			r.State = append(r.State, metrics.NewSample("sanset_mds_flows", float64(len(flows)), now,
				metrics.L("instance", src.Name), metrics.L("fabric", src.MDS.Fabric)))
		}
	}
	if col.itl != nil && !col.itl.lastRead.IsZero() && now.Sub(col.itl.lastRead) <= 3*src.MDS.ITL.Interval() {
		r.State = append(r.State, metrics.NewSample("sanset_mds_itl_rows", float64(col.itl.Rows), now,
			metrics.L("instance", src.Name), metrics.L("fabric", src.MDS.Fabric)))
	}
	// Not in the cycle of the hourly inventory: both are slow on a real
	// switch, and together they ran past the cycle deadline every hour.
	// A failed read is tried again 30 minutes later, not every cycle.
	if src.MDS.ReadOptics() && !wantInv && (col.optics == nil || now.Sub(col.opticsAt) >= inventoryEvery) &&
		now.Sub(col.opticsOff) >= 24*time.Hour && now.Sub(col.opticsTried) >= 30*time.Minute {
		col.opticsTried = now
		if err := col.readOptics(ctx, now); err != nil {
			errs = append(errs, fmt.Errorf("optics: %w", err))
			side = append(side, "optics: "+Why(err))
		}
	}
	// One slow extra read per cycle at most, never in the inventory cycle:
	// after a restart, health used to run with the inventory and hardware
	// with the optics, and a slow switch ran past the cycle deadline.
	busy := wantInv || col.opticsTried.Equal(now)
	// A health read a slow switch could not finish continues first.
	if src.MDS.ReadHealth() && !busy && (len(col.healthPend) > 0 || (col.health == nil || now.Sub(col.healthAt) >= src.MDS.HealthInterval()) &&
		now.Sub(col.healthTried) >= 30*time.Minute) {
		col.healthTried = now
		var ce *carryError
		switch err := col.readHealth(ctx, now); {
		case errors.As(err, &ce):
			side = append(side, ce.Error())
			// The Switch health page shows why the switch has no read yet.
			sources.Problem(config.TypeMDS, src.Name, HealthUnreadKind, ce.Error())
		case err != nil:
			errs = append(errs, fmt.Errorf("health: %w", err))
			side = append(side, "health: "+Why(err))
			sources.Problem(config.TypeMDS, src.Name, HealthUnreadKind, "health not read: "+Why(err))
		}
	}
	busy = busy || col.healthTried.Equal(now)
	// Not in the cycle that read health: one extra call per cycle at most.
	if src.MDS.ReadHealth() && !busy && (col.hw == nil || now.Sub(col.hwAt) >= src.MDS.HealthInterval()) &&
		now.Sub(col.hwTried) >= 30*time.Minute {
		col.hwTried = now
		if err := col.readHardware(ctx, now); err != nil {
			errs = append(errs, fmt.Errorf("hardware: %w", err))
			side = append(side, "hardware: "+Why(err))
		} else {
			col.hwAt = now
			if col.inv != nil && col.Dir != "" {
				// Into the saved inventory at once, not an hour later.
				inv := *col.inv
				inv.Hardware = col.hw
				col.inv = &inv
				if err := inv.Save(col.Dir); err != nil {
					errs = append(errs, err)
				}
				if h := inv.Hash(); h != col.lastHash {
					col.lastHash, r.Inventory = h, &inv
				}
			}
		}
	}
	busy = busy || col.hwTried.Equal(now)
	// Optics (hourly), health and hardware (every mds.health_every) are state:
	// sent every cycle while their last read is recent, stamped now. Sent
	// only in the cycle that read them, they were re-emitted for 15 minutes
	// and then gone: the Switch health page (last_over_time 1h) was empty
	// for most of every 6 hours and its alerts resolved and fired again.
	// Their values keep the read time (health_value{key="read_at"}).
	if col.optics != nil && now.Sub(col.opticsAt) <= 3*inventoryEvery {
		r.State = append(r.State, OpticSamples(src.Name, src.MDS.Fabric, col.optics, now)...)
	}
	keep := 2*src.MDS.HealthInterval() + time.Hour
	if col.health != nil && now.Sub(col.healthAt) <= keep {
		r.State = append(r.State, restamp(HealthSamples(src.Name, src.MDS.Fabric, col.health), now)...)
	}
	if col.hw != nil && now.Sub(col.hwAt) <= keep {
		r.State = append(r.State, restamp(HardwareSamples(src.Name, src.MDS.Fabric, col.hw), now)...)
	}
	if src.MDS.ReadConfigBackup() && col.Dir != "" && !busy && col.configDue(now) {
		col.cfgTried = now
		if err := col.readConfig(ctx, now); err != nil {
			errs = append(errs, fmt.Errorf("config backup: %w", err))
			side = append(side, "config backup: "+Why(err))
		} else if inv := col.analyticsFromNewConfig(); inv != nil {
			r.Inventory = inv
		}
	}
	busy = busy || col.cfgTried.Equal(now)
	// Per-ITL rows (docs/path-latency.md): every mds.itl.every, as the one
	// extra read of a cycle (never with the inventory, optics, health or
	// hardware read); a round a slow switch could not finish continues.
	if !busy && col.itlDue(now) {
		s, err := col.readITL(ctx, now)
		r.Samples = append(r.Samples, s...)
		var ce *carryError
		switch {
		case errors.As(err, &ce):
			side = append(side, ce.Error())
		case err != nil:
			side = append(side, "ITL: "+Why(err))
		}
	}
	base := []metrics.Label{metrics.L("instance", src.Name), metrics.L("fabric", src.MDS.Fabric)}
	if !col.cfgAt.IsZero() {
		r.State = append(r.State, metrics.NewSample("sanset_mds_config_backup_timestamp", float64(col.cfgAt.Unix()), now, base...))
	}
	up := 0
	for _, f := range ifaces {
		if f.Port.Up() {
			up++
		}
	}
	r.State = append(r.State, metrics.NewSample("sanset_mds_ports_up", float64(up), now, base...))
	r.State = append(r.State, col.dirlSamples(now)...) // DIRL rate limits (dirl.go)
	if col.inv != nil {
		r.State = append(r.State,
			metrics.NewSample("sanset_mds_logins", float64(len(col.inv.Logins)), now, base...),
			metrics.NewSample("sanset_mds_zones", float64(len(col.inv.Zones)), now, base...))
	}

	// No-gap rule 4: every port the inventory knows should have reported.
	// Counters are cumulative, so the next cycle covers a missed port.
	r.Pull.Objects = len(ifaces)
	r.Pull.Progress = 1
	missing := 0
	if col.inv != nil && len(col.inv.Ports) > 0 {
		got := 0
		for _, p := range col.inv.Ports {
			if ifaces[p.Name] != nil {
				got++
			}
		}
		r.Pull.Progress = float64(got) / float64(len(col.inv.Ports))
		missing = len(col.inv.Ports) - got
		// A port removed since the hourly inventory (a port-channel deleted,
		// a module pulled) is no error: partial only when the counters read
		// itself failed or gave nothing (sources.Absent).
		if err := sources.Absent(config.TypeMDS, src.Name, countersFailed, got, len(col.inv.Ports), "ports in counters",
			"removed since the hourly inventory", httpx.ErrIncomplete); err != nil {
			errs = append(errs, err)
			side = append(side, fmt.Sprintf("%d of %d ports missing from counters", missing, len(col.inv.Ports)))
		} else {
			r.Pull.Progress = 1 // all there is answered: not "finished 98%"
		}
	}
	if len(ifaces) == 0 {
		r.Pull.Progress = 0
	}
	if d := col.duplicateOf(now); d != "" {
		side = append(side, d)
	}
	// Stale inventory is kept (zones, logins, paths) but said, with its age.
	switch {
	case col.inv == nil && col.invErr != "":
		side = append(side, "no inventory yet: "+col.invErr)
	case col.inv != nil && col.invErr != "":
		side = append(side, fmt.Sprintf("inventory %s old (last read failed: %s)", ageText(now.Sub(col.invAt)), col.invErr))
	case col.loginsErr != "" && col.inv != nil && len(col.inv.Logins) == 0:
		// The rest of the inventory was read and kept; FLOGI was not, and
		// no login is known: every HBA on this switch shows unmapped.
		side = append(side, "no logins yet: "+col.loginsErr)
	case col.loginsErr != "" && col.loginsAt.IsZero():
		side = append(side, fmt.Sprintf("logins from the saved file (last read failed: %s)", col.loginsErr))
	case col.loginsErr != "":
		side = append(side, fmt.Sprintf("logins %s old (last read failed: %s)", ageText(now.Sub(col.loginsAt)), col.loginsErr))
	}
	r.Pull.Reason = joinReasons(side)
	if len(ifaces) > 0 {
		r.Pull.Lag = max(time.Since(at), 0)
	}
	// Always written (also 0), so a re-emitted old count never outlives the fix.
	r.State = append(r.State, metrics.NewSample("sanset_pull_missing_objects", float64(missing), now,
		metrics.L("source", config.TypeMDS), metrics.L("instance", src.Name)))
	r, err = col.finish(r, t0, c0, errors.Join(errs...))
	// Counters flowed: the source is up (last success moves), the rest is
	// partial and named in Reason. A switch whose optics or hourly reads
	// fail no longer shows "failing" while every port's numbers arrive.
	if len(ifaces) > 0 {
		r.Pull.OK = true
	}
	col.logReason(r.Pull.Reason, len(ifaces))
	return r, err
}

// logReason logs a switch's problem once when it starts or changes, and
// once when it clears (the cycle log repeats the raw error every cycle).
func (col *Collector) logReason(reason string, ports int) {
	if reason == col.reason {
		return
	}
	switch {
	case reason == "":
		slog.Info("mds: switch problem cleared", "switch", col.c.src.Name, "was", col.reason)
	case ports == 0:
		slog.Error("mds: switch not read", "switch", col.c.src.Name, "url", col.c.src.URL, "why", reason)
	default:
		slog.Warn("mds: switch read in part", "switch", col.c.src.Name, "ports", ports, "why", reason)
	}
	col.reason = reason
}

// splitHelps: whether asking the commands of a failed joined call one by
// one can get more. Not when the switch refused the login (401/403: every
// extra Basic-auth try is one more AAA failure towards a TACACS lockout),
// has no NX-API at that URL (404), is busy (429/503), or cannot be reached
// or trusted: each command alone would fail the same way.
func splitHelps(err error) bool {
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return false
		}
		return true
	}
	low := strings.ToLower(err.Error())
	for _, s := range []string{"connection refused", "no such host", "x509", "tls:", "no route to host", "network is unreachable"} {
		if strings.Contains(low, s) {
			return false
		}
	}
	return true
}

// restamp sets every sample's time to at (state re-sent each cycle).
func restamp(ss []metrics.Sample, at time.Time) []metrics.Sample {
	for i := range ss {
		ss[i].Time = at
	}
	return ss
}

// joinReasons keeps the Sources page line short: the first two, and a count.
func joinReasons(rs []string) string {
	rs = slices.Compact(rs)
	if len(rs) > 2 {
		return strings.Join(rs[:2], "; ") + fmt.Sprintf(" (+%d more)", len(rs)-2)
	}
	return strings.Join(rs, "; ")
}

func keptFrom(t time.Time) any {
	if t.IsZero() {
		return "nothing yet"
	}
	return t
}

func ageText(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

// Inventory commands of the hourly joined call.
const (
	cmdFLOGI   = "show flogi database"
	cmdZoneset = "show zoneset active"
	cmdFCAlias = "show fcalias"
	cmdAliases = "show device-alias database"
	cmdVersion = "show version"
	cmdSWWN    = "show wwn switch"
)

// showSplit runs cmds[:nc] (the counters) in one call and each later
// command in a call of its own. A counter failure fails the cycle; a failed
// inventory command is returned as that output's Err. Counters too large
// for one reply are asked one command at a time.
//
// A later command is not started when the cycle deadline would cut it
// (fits), and one the deadline cut is not an answer: those are returned in
// left, to be asked first in the next cycle.
func (col *Collector) showSplit(ctx context.Context, cmds []string, nc int) (outs []Output, left []string, err error) {
	if nc > 0 {
		o, err := col.c.Show(ctx, cmds[:nc]...)
		if errors.Is(err, errTooLarge) {
			o, err = nil, nil
			for _, cmd := range cmds[:nc] {
				x := col.showOne(ctx, cmd)
				if errors.Is(x.Err, errNoAnswer) {
					return nil, nil, x.Err
				}
				o = append(o, x)
			}
		}
		if err != nil {
			return nil, nil, err
		}
		outs = append(outs, o...)
	}
	for i, cmd := range cmds[nc:] {
		if !col.fits(ctx, cmd) {
			left = cmds[nc+i:]
			break
		}
		o := col.timedOne(ctx, cmd)
		if o.Err != nil && ctx.Err() != nil {
			left = cmds[nc+i:] // cut by the deadline: asked again first next cycle
			break
		}
		outs = append(outs, o)
	}
	for _, o := range outs[nc:] {
		if o.Err != nil && o.Cmd != cmdAliases && o.Cmd != cmdIVR && o.Cmd != cmdPortChannel && o.Cmd != cmdTopology {
			sources.Problem(config.TypeMDS, col.c.src.Name, "command_rejected", o.Err.Error())
		}
	}
	return outs, left, nil
}

// textForms: commands whose printed form (cli_show_ascii) SANset reads
// as well as their JSON.
var textForms = map[string]bool{
	cmdFLOGI: true, cmdZoneset: true, cmdIVR: true, OpticsCommand: true, "show fcns database local": true,
	"show system resources": true, "show system internal flash": true, "show cores": true, "show cfs lock": true,
	"show zone status": true, "show module": true, "show process creditmon credit-loss-events": true, "show version": true,
}

// errNoAnswer marks a command whose call failed as a whole (not refused by the switch).
var errNoAnswer = errors.New("no answer")

// showOne runs one command alone; an answer too large for one reply is
// read again in chunk mode. Errors are returned in Output.Err.
func (col *Collector) showOne(ctx context.Context, cmd string) Output {
	o, err := col.c.Show(ctx, cmd)
	if err == nil && len(o) == 1 && o[0].Err == nil {
		return o[0]
	}
	tooBig := errors.Is(err, errTooLarge) || (err == nil && len(o) == 1 && errors.Is(o[0].Err, errTooLarge))
	noJSON := err == nil && len(o) == 1 && errors.Is(o[0].Err, errNoJSON)
	if (tooBig || noJSON) && textForms[cmd] {
		// The printed table is several times smaller than its JSON or XML
		// and usually fits one reply: one call instead of dozens of chunks
		// (a large FLOGI database took 50 pieces and failed half-way on site).
		if t, terr := col.c.ShowText(ctx, cmd); terr == nil && len(t) == 1 && t[0].Err == nil {
			if txt, _ := t[0].Body.(string); strings.TrimSpace(txt) != "" {
				if col.textRead == nil {
					col.textRead = map[string]bool{}
				}
				col.textRead[cmd] = true
				return Output{Cmd: cmd, Body: txt, At: t[0].At}
			}
		}
	}
	if tooBig {
		slog.Info("answer too large for one NX-API reply, reading it in chunks", "switch", col.c.src.Name, "cmd", cmd)
		c, cerr := col.c.ShowChunked(ctx, cmd)
		if cerr == nil {
			if col.chunked == nil {
				col.chunked = map[string]bool{}
			}
			col.chunked[cmd] = true
			return c
		}
		return Output{Cmd: cmd, Err: fmt.Errorf("%w (chunk mode: %w)", errTooLarge, cerr)}
	}
	if err == nil && len(o) == 1 {
		return o[0]
	}
	if err == nil {
		err = fmt.Errorf("mds: %q: %d outputs", cmd, len(o))
	}
	return Output{Cmd: cmd, Err: fmt.Errorf("%w: %w", errNoAnswer, err)}
}

// switchWWN returns this switch's WWN, read once with "show wwn switch"
// (as text: the line is the same on every release). A refused or failed ask
// is tried again a day later; zones then keep interface members unresolved.
func (col *Collector) switchWWN(ctx context.Context, now time.Time) string {
	if col.swwn != "" || now.Sub(col.swwnTried) < 24*time.Hour {
		if col.swwn == "" && col.inv != nil {
			return col.inv.SwitchWWN
		}
		return col.swwn
	}
	col.swwnTried = now
	outs, err := col.c.ShowText(ctx, cmdSWWN)
	if err == nil && outs[0].Err == nil {
		text, _ := outs[0].Body.(string)
		col.swwn = ParseSwitchWWN(text)
	}
	if col.swwn == "" {
		slog.Info("switch WWN not read: zone members given as interface stay unresolved", "switch", col.c.src.Name, "err", errors.Join(err, firstErr(outs)))
	}
	return col.swwn
}

func firstErr(outs []Output) error {
	if len(outs) > 0 {
		return outs[0].Err
	}
	return nil
}

func (col *Collector) finish(r Result, t0 time.Time, c0 httpx.Stats, err error) (Result, error) {
	c1 := col.c.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

func sortedNames(m map[string]*Iface) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Port kinds (label port_kind on every sanset_mds_port_* series).
const (
	KindPort        = "port"        // a physical port in no port-channel
	KindMember      = "member"      // a physical port that is a member of a port-channel
	KindPortChannel = "portchannel" // the logical port-channel: its counters are the sum of its members'
)

// labelMembers is off: a member is known only after the first
// "show port-channel database" read, so its label would flip from port to
// member after every collector restart (new series, broken rates). Port-
// channels are known by name from the first cycle: {port_kind!="portchannel"}
// is the stable physical total.
const labelMembers = false

// PortKinds maps each interface name to its kind. A port-channel's own row
// repeats its members' traffic, so a sum over ports counts it twice unless
// the logical one is left out ({port_kind!="portchannel"}).
func PortKinds(names []string, pcs []PortChannel) map[string]string {
	members := map[string]bool{}
	for _, pc := range pcs {
		for _, m := range pc.Members {
			members[strings.ToLower(m.Port)] = true
		}
	}
	out := make(map[string]string, len(names))
	for _, n := range names {
		l := strings.ToLower(n)
		switch {
		case strings.HasPrefix(l, "port-channel") || strings.HasPrefix(l, "san-port-channel"):
			out[n] = KindPortChannel
		case members[l] && labelMembers:
			out[n] = KindMember
		default:
			out[n] = KindPort
		}
	}
	return out
}

// Samples turns interface counters into metric samples. pcs (optional) are the
// switch's known port-channels, to label members.
func Samples(sw, fabric string, ifaces map[string]*Iface, now time.Time, pcs ...PortChannel) []metrics.Sample {
	var out []metrics.Sample
	names := sortedNames(ifaces)
	kinds := PortKinds(names, pcs)
	for _, name := range names {
		f := ifaces[name]
		labels := []metrics.Label{metrics.L("instance", sw), metrics.L("fabric", fabric), metrics.L("port", name), metrics.L("port_kind", kinds[name])}
		vals, _ := f.Counters()
		for _, m := range sortedKeys(vals) {
			if !finite(vals[m]) {
				continue // NaN/Inf must not reach VictoriaMetrics
			}
			out = append(out, metrics.NewSample(m, vals[m], now, labels...))
		}
		out = append(out, metrics.NewSample("sanset_mds_port_up", b2f(f.Port.Up()), now, labels...))
		if f.Port.Up() {
			// Against the FC data rate (N Gbps = N*100 MB/s), not N/8 GB/s:
			// see LineRateBytes. No speed (auto, none): no utilisation.
			rx, okR := vals["sanset_mds_port_rx_bytes_per_second"]
			tx, okT := vals["sanset_mds_port_tx_bytes_per_second"]
			if u, ok := utilization(rx, tx, okR, okT, f.Port); ok {
				out = append(out, metrics.NewSample("sanset_mds_port_utilization_ratio", u, now, labels...))
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Probe runs one full cycle (counters, FLOGI, zones) and reports what it found,
// including which NX-OS keys fed TxWait and credit loss.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeMDS, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.Stats()
		return s.Calls, s.Bytes
	})
	outer := ctx
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()

	repaired0 := RepairedAnswers()
	defer func() {
		if n := RepairedAnswers() - repaired0; n > 0 {
			rec.R.Note("json repaired", fmt.Sprintf("%d answers had unescaped text in JSON strings (port descriptions?): repaired and read", n))
		}
	}()
	var ver string
	if err := rec.Step("show version", func() (int, error) {
		outs, err := c.Show(ctx, "show version")
		if err != nil {
			return 0, err
		}
		if outs[0].Err != nil {
			return 0, outs[0].Err
		}
		ver = nxosVersion(outs[0].Body)
		if m, ok := outs[0].Body.(map[string]any); ok {
			rec.R.Note("chassis", str(first(m, nil, "chassis_id")))
		}
		return 1, nil
	}); err != nil {
		// The cause and what to check first, then the raw error.
		return rec.Finish(fmt.Errorf("%s: %w", Why(err), err))
	}
	rec.R.Version = ver

	col := NewCollector(c, "")
	var res Result
	err := rec.Step("cycle (1 call: "+strconv.Itoa(len(c.src.MDS.CounterCommands))+" counter commands, flogi, zones)", func() (int, error) {
		var err error
		res, err = col.Cycle(ctx, now)
		// A slow switch that ran out of cycle time continues its inventory
		// in the next cycles, as the collector does: each with a deadline of its own.
		for k := 1; k < carryRounds && err == nil && len(col.invPend) > 0; k++ {
			rec.R.Note("inventory carried over", fmt.Sprintf("cycle %d: %s", k, res.Pull.Reason))
			sctx, cancel := context.WithTimeout(outer, c.src.Deadline())
			res, err = col.Cycle(sctx, now)
			cancel()
		}
		return res.Pull.Objects, err
	})
	rec.R.Objects = res.Pull.Objects
	if res.Pull.Reason != "" {
		// What the Sources page shows for this switch (collector outcome.go: sanset_source_last_error_timestamp).
		rec.R.Note("why", res.Pull.Reason)
	}
	// The collector reads optics and health in later cycles than the
	// inventory (each is slow on a real switch); the probe reads them now,
	// each with a deadline of its own, and shows how long each took.
	if c.src.MDS.ReadOptics() && col.optics == nil {
		_ = rec.Step("optics (1 call: "+OpticsCommand+")", func() (int, error) {
			sctx, cancel := context.WithTimeout(outer, c.src.Deadline())
			defer cancel()
			col.opticsTried = now
			err := col.readOptics(sctx, now)
			return len(col.optics), err
		})
	}
	if c.src.MDS.ReadHealth() && col.health == nil {
		_ = rec.Step("health (1 call: "+strconv.Itoa(len(HealthCommands))+" commands)", func() (int, error) {
			sctx, cancel := context.WithTimeout(outer, c.src.Deadline())
			defer cancel()
			col.healthTried = now
			err := col.readHealth(sctx, now)
			var ce *carryError
			for k := 1; k < carryRounds && errors.As(err, &ce); k++ {
				rec.R.Note("health carried over", fmt.Sprintf("cycle %d: %v", k, err))
				hctx, cancel := context.WithTimeout(outer, c.src.Deadline())
				err = col.readHealth(hctx, now)
				cancel()
			}
			return len(HealthCommands), err
		})
	}
	if inv := col.inv; inv != nil {
		rec.R.Note("ports", strconv.Itoa(len(inv.Ports)))
		rec.R.Note("flogi logins", strconv.Itoa(len(inv.Logins)))
		if col.flogiNote != "" {
			rec.R.Note("flogi", col.flogiNote)
		}
		unres := 0
		for _, z := range inv.Zones {
			unres += z.Unresolved
		}
		rec.R.Note("zones", fmt.Sprintf("%d (read %v, %d members without a pWWN)", len(inv.Zones), inv.ZonesRead, unres))
		if inv.ZonesRead {
			kinds, other := ZoneMemberKinds(inv)
			rec.R.Note("zone members", kinds)
			if len(other) > 0 {
				rec.R.Note("zone interface switch wwns", strings.Join(other, " "))
			}
		}
		if c.src.MDS.ReadZones() {
			sw := inv.SwitchWWN
			if sw == "" {
				sw = "not read (" + cmdSWWN + " refused?): zone members given as interface stay unresolved"
			}
			rec.R.Note("switch wwn", sw)
			rec.R.Note("device-alias database", fmt.Sprintf("%d aliases", len(inv.Aliases)))
		}
		switch {
		case !col.pcOff.IsZero():
			rec.R.Note("port-channels", "not read ("+cmdPortChannel+" refused?): uneven member traffic is not checked")
		default:
			members := 0
			for _, pc := range inv.PortChannels {
				members += len(pc.Members)
			}
			rec.R.Note("port-channels", fmt.Sprintf("%d with %d member ports", len(inv.PortChannels), members))
		}
		switch {
		case !col.topoOff.IsZero():
			rec.R.Note("isl peers", "not read ("+cmdTopology+" refused?): the fabric map cannot join ISL ends")
		default:
			var ps []string
			for _, p := range inv.ISLs {
				ps = append(ps, fmt.Sprintf("%s -> %s %s (domain %d, ip %s)", p.Port, p.PeerName, p.PeerPort, p.PeerDomain, p.PeerIP))
			}
			rec.R.Note("isl peers", fmt.Sprintf("%d: %s", len(inv.ISLs), strings.Join(ps, "; ")))
		}
		rec.R.Note("hostname", inv.Hostname)
		if col.dupSaid != "" {
			rec.R.Note("duplicate", col.dupSaid)
		}
	}
	if col.hw == nil && c.src.MDS.ReadHealth() {
		_ = col.readHardware(ctx, now)
	}
	if h := col.hw; h != nil {
		pid, sn, _ := h.Model()
		rec.R.Note("hardware", fmt.Sprintf("chassis %s %s, %d items, %d fans, %d power supplies, %d sensors, %d licences, %d VSANs",
			pid, sn, len(h.Items), len(h.Fans), len(h.Power), len(h.Temps), len(h.Licenses), len(h.VSANs)))
		if len(h.Refused) > 0 {
			rec.R.Note("hardware refused", strings.Join(h.Refused, "; "))
		}
	}
	if c.Slow() {
		rec.R.Note("slow switch", "a joined NX-API call timed out: one command per call")
	}
	if c.noCookieSaid.Load() {
		rec.R.Note("nxapi session", fmt.Sprintf("NO nxapi_auth cookie: each of the %d calls was a full login (AAA load on the switch)", c.Stats().Calls))
	} else {
		rec.R.Note("nxapi session", fmt.Sprintf("%d login(s), the nxapi_auth cookie reused for the other calls", c.Logins()))
	}
	if len(col.textRead) > 0 {
		rec.R.Note("text mode", strings.Join(sortedKeys(col.textRead), ", ")+": JSON refused or unreadable, read as printed text")
	}
	if len(col.chunked) > 0 {
		rec.R.Note("chunk mode", strings.Join(sortedKeys(col.chunked), ", ")+": too large for one NX-API reply, read in pieces")
	}
	rec.R.Note("samples", strconv.Itoa(len(res.Samples)))
	if c.src.MDS.ReadOptics() {
		switch {
		case !col.opticsOff.IsZero():
			rec.R.Note("optics", "refused by this release ("+OpticsCommand+")")
		case len(col.optics) == 0:
			rec.R.Note("optics", "no port with a monitored optic (check the keys on this release)")
		default:
			keys := map[string]bool{}
			for _, o := range col.optics {
				for _, k := range o.Keys {
					keys[k] = true
				}
			}
			rec.R.Note("optics", fmt.Sprintf("%d ports; keys %s", len(col.optics), strings.Join(sortedKeys(keys), " ")))
		}
	}
	if h := col.health; h != nil {
		for _, cmd := range HealthCommands {
			switch {
			case h.Refused[cmd] != "":
				rec.R.Note("health: "+cmd, "refused: "+h.Refused[cmd])
			case len(h.Keys[cmd]) == 0:
				rec.R.Note("health: "+cmd, "answered, no known key (empty, or check the keys on this release)")
			default:
				rec.R.Note("health: "+cmd, "keys "+strings.Join(h.Keys[cmd], " "))
			}
		}
		for _, c := range Judge(h.Values, h.Details) {
			rec.R.Note("health check "+c.Name, c.State+": "+c.Reason)
		}
	}
	for _, fc := range fuzzyCounters {
		keys := sortedKeys(col.matched[fc.metric])
		if len(keys) == 0 {
			rec.R.Note(fc.metric, "no matching key (check the counter commands on this release)")
		} else {
			rec.R.Note(fc.metric, strings.Join(keys, " | "))
		}
	}
	for _, lc := range linkCounters { // linkcounters.go: same answers, no new command
		if keys := sortedKeys(col.matched[lc.metric]); len(keys) > 0 {
			rec.R.Note(lc.metric, strings.Join(keys, " | "))
		} else {
			rec.R.Note(lc.metric, "no matching key (link resets / FEC not read on this release)")
		}
	}
	col.probeDIRL(rec) // dirl.go
	if err != nil && res.Pull.OK {
		// Counters came back; only a side read failed (a refused zoneset,
		// optics ...). The cycle step keeps the error, so the verdict is
		// CHECK naming it, not FAILED as for a switch SANset cannot read.
		return rec.Finish(nil)
	}
	return rec.Finish(err)
}

// ZoneMemberKinds says how the zone members of one switch are given (the
// probe's site-day line M4): by pWWN, device-alias (and how many the alias
// database resolves), interface (on this switch, or on which other switch
// WWNs), fcid (resolved from the fabric's FLOGI) and members with none of
// those, which nothing can resolve.
func ZoneMemberKinds(inv *Inventory) (string, []string) {
	var pwwn, alias, aliasKnown, intf, intfHere, fcidN, fcidHere, none int
	fcids := map[string]bool{}
	for _, l := range inv.Logins {
		fcids[l.FCID] = true
	}
	other := map[string]bool{}
	for _, z := range inv.Zones {
		pwwn += len(z.Members)
		for _, r := range z.Refs {
			switch {
			case r.Alias != "":
				alias++
				if inv.Aliases[r.Alias] != "" {
					aliasKnown++
				}
			case r.Port != "":
				intf++
				switch {
				case r.SWWN == "" && r.Domain > 0:
					other[fmt.Sprintf("domain-id %d", r.Domain)] = true
				case r.SWWN == "" || r.SWWN == inv.SwitchWWN:
					intfHere++
				default:
					other[r.SWWN] = true
				}
			case r.FCID != "":
				fcidN++
				if fcids[r.FCID] {
					fcidHere++
				}
			default:
				none++
			}
		}
	}
	s := fmt.Sprintf("pwwn %d, device-alias %d (%d in the alias database), interface %d (%d on this switch), fcid %d (%d logged in here), unknown form %d",
		pwwn, alias, aliasKnown, intf, intfHere, fcidN, fcidHere, none)
	return s, sortedKeys(other)
}

// nxosVersion reads the release from "show version" (the key differs by release).
func nxosVersion(body any) string {
	if m, ok := body.(map[string]any); ok {
		return str(first(m, nil, "nxos_ver_str", "sys_ver_str", "kickstart_ver_str", "version", "nxos_version", "sys_version"))
	}
	if txt, ok := body.(string); ok {
		return nxosVersionText(txt)
	}
	return ""
}

// readOptics reads the SFP table in its own call, so a large or refused answer
// cannot spoil the counters. A release that refuses the command is asked
// again a day later, not every hour.
func (col *Collector) readOptics(ctx context.Context, now time.Time) error {
	o := col.showOne(ctx, OpticsCommand) // too large for one reply: chunk mode
	if errors.Is(o.Err, errNoAnswer) {
		return o.Err
	}
	var optics map[string]*Optic
	if o.Err == nil {
		optics = ParseOptics(o.Body)
	}
	if len(optics) == 0 {
		// No JSON for this command on some releases ("Structured output
		// unsupported"), or keys the parser does not know: the printed
		// table is the same on every release.
		if t, err := col.c.ShowText(ctx, OpticsCommand); err == nil && len(t) == 1 && t[0].Err == nil {
			txt, _ := t[0].Body.(string)
			if tx := ParseOpticsText(txt); len(tx) > 0 {
				optics, o.Err = tx, nil
				if col.textRead == nil {
					col.textRead = map[string]bool{}
				}
				col.textRead[OpticsCommand] = true
			}
		}
	}
	col.opticsAt = now
	if o.Err != nil && len(optics) == 0 {
		slog.Info("optics refused", "switch", col.c.src.Name, "err", o.Err)
		col.opticsOff, col.optics = now, map[string]*Optic{}
		return nil
	}
	col.opticsOff = time.Time{}
	col.optics = optics
	return nil
}

// readHealth reads every health command in ONE call. A command the release
// refuses only leaves its own checks unknown. If a release breaks the whole
// joined call instead (fewer outputs than commands), the commands are asked
// one by one this once, and the ones refused are left out for a week.
//
// On a slow switch (one command per call) the commands are asked one at a
// time while the cycle deadline leaves time for them; the rest continue in
// the next cycles (a *carryError) and the read is judged once complete.
func (col *Collector) readHealth(ctx context.Context, now time.Time) error {
	if col.c.Slow() || len(col.healthPend) > 0 {
		outs, err := col.healthSplit(ctx, now)
		if err != nil {
			return err
		}
		return col.healthDone(ctx, outs, now)
	}
	var cmds []string
	for _, c := range HealthCommands {
		if now.Sub(col.healthSkip[c]) >= 7*24*time.Hour {
			cmds = append(cmds, c)
		}
	}
	outs, err := col.c.Show(ctx, cmds...)
	if err == nil {
		for i := range outs {
			if errors.Is(outs[i].Err, errTooLarge) { // a large FLOGI or name server: alone, as text
				outs[i] = col.showOne(ctx, outs[i].Cmd)
			}
		}
	}
	if errors.Is(err, errOutputCount) || errors.Is(err, errTooLarge) || (err != nil && isTimeout(err) && ctx.Err() == nil) {
		slog.Info("health: joined call failed, asking one by one", "switch", col.c.src.Name, "err", err)
		broken := errors.Is(err, errOutputCount)
		outs, err = nil, nil
		if col.healthSkip == nil {
			col.healthSkip = map[string]time.Time{}
		}
		for _, c := range cmds {
			o := col.showOne(ctx, c)
			if errors.Is(o.Err, errNoAnswer) && !errors.Is(o.Err, errOutputCount) && !isTimeout(o.Err) {
				return o.Err
			}
			if o.Err != nil && broken && !errors.Is(o.Err, errTooLarge) && !isTimeout(o.Err) {
				col.healthSkip[c] = now // it broke the joined call: left out of it for a week
			}
			outs = append(outs, o)
		}
	}
	if err != nil {
		return err
	}
	return col.healthDone(ctx, outs, now)
}

// healthDone judges a complete health read.
func (col *Collector) healthDone(ctx context.Context, outs []Output, now time.Time) error {
	for c, at := range col.healthSkip {
		if now.Sub(at) < 7*24*time.Hour {
			outs = append(outs, Output{Cmd: c, Err: fmt.Errorf("left out since %s: it broke the joined call", at.Format(time.DateOnly))})
		}
	}
	if col.fits(ctx, ClockCommand) {
		col.readClock(ctx, now)
	}
	loc := col.clockLoc
	if loc == nil {
		loc = time.Local // TZ from Helm global.timeZone
	}
	col.health, col.healthAt = ParseHealthIn(outs, now, loc), now
	col.healthText(ctx, outs, now)
	return nil
}

// healthSplit asks the health commands one per call, each only while the
// cycle deadline leaves time for it (fits); a JSON answer with no key the
// parser knows is asked as text at once. Not all read: the rest continue in
// the next cycle (*carryError); after carryRounds cycles they count as
// failed and the read is judged with what came.
func (col *Collector) healthSplit(ctx context.Context, now time.Time) ([]Output, error) {
	if len(col.healthPend) == 0 {
		col.healthParts, col.healthRound = nil, 0
		for _, c := range HealthCommands {
			if now.Sub(col.healthSkip[c]) >= 7*24*time.Hour {
				col.healthPend = append(col.healthPend, c)
			}
		}
	}
	for len(col.healthPend) > 0 {
		c := col.healthPend[0]
		if !col.fits(ctx, c) {
			break
		}
		o := col.timedOne(ctx, c)
		if o.Err != nil && ctx.Err() != nil {
			break // cut by the deadline: first in the next cycle
		}
		if _, isText := o.Body.(string); o.Err == nil && !isText && slices.Contains(healthTextCommands, c) &&
			len(ParseHealthIn([]Output{o}, now, time.UTC).Keys[c]) == 0 && col.fits(ctx, c) {
			if txt, at, err := col.ifaceText(ctx, c); err == nil && strings.TrimSpace(txt) != "" {
				o = Output{Cmd: c, Body: txt, At: at}
				if col.textRead == nil {
					col.textRead = map[string]bool{}
				}
				col.textRead[c] = true
			}
		}
		col.healthParts = append(col.healthParts, o)
		col.healthPend = col.healthPend[1:]
	}
	if len(col.healthPend) > 0 {
		col.healthRound++
		if col.healthRound < carryRounds {
			return nil, &carryError{what: "health read", done: len(col.healthParts), total: len(col.healthParts) + len(col.healthPend)}
		}
		for _, c := range col.healthPend {
			delete(col.cmdTime, c)
			col.healthParts = append(col.healthParts, Output{Cmd: c, Err: fmt.Errorf("%w: not read in %d cycles before the cycle deadline (slow switch)", errNoAnswer, carryRounds)})
		}
	}
	outs := col.healthParts
	col.healthPend, col.healthParts, col.healthRound = nil, nil, 0
	return outs, nil
}

// zonesText reads the active zoneset as printed text (one call).
func (col *Collector) zonesText(ctx context.Context) ([]Zone, error) {
	t, err := col.c.ShowText(ctx, cmdZoneset)
	if err != nil {
		return nil, err
	}
	if len(t) != 1 || t[0].Err != nil {
		return nil, fmt.Errorf("%s as text: %v", cmdZoneset, t)
	}
	txt, _ := t[0].Body.(string)
	zs := ParseZonesText(txt)
	if len(zs) > 0 {
		if col.textRead == nil {
			col.textRead = map[string]bool{}
		}
		col.textRead[cmdZoneset] = true
		col.markText(cmdZoneset, time.Now())
	}
	return zs, nil
}

// checkFLOGI compares the logins read with the switch's own count
// (total_no_of_flogi / "Total number of flogi = N"). Fewer logins than the
// switch counts means rows were lost (a cut answer, a layout the parser does
// not know): the printed table is asked once, and if that is no better the
// last good logins are kept instead of serving a half FLOGI table (half the
// HBAs would show "not logged in"). Every case is logged with the counts.
func (col *Collector) checkFLOGI(ctx context.Context, body any, logins []Login) []Login {
	if _, isText := body.(string); !isText && len(logins) == 0 {
		// JSON rows in keys this parser does not know: the printed table.
		if txt, ok := col.textIfEmpty(ctx, cmdFLOGI, body, time.Now(), func(t string) int { return len(ParseFLOGIText(t)) }); ok {
			return ParseFLOGIText(txt)
		}
	}
	total, ok := FLOGITotal(body)
	if !ok || len(logins) >= total {
		return logins
	}
	name := col.c.src.Name
	if _, isText := body.(string); !isText {
		if t, err := col.c.ShowText(ctx, cmdFLOGI); err == nil && len(t) == 1 && t[0].Err == nil {
			if txt, _ := t[0].Body.(string); txt != "" {
				tl := ParseFLOGIText(txt)
				// Better than the JSON is enough: the text rows leave out
				// logins on sup-fc0 that the switch's count includes.
				if len(tl) > len(logins) {
					slog.Warn("flogi JSON incomplete, read as text", "switch", name, "json_logins", len(logins), "switch_total", total, "text_logins", len(tl))
					if col.textRead == nil {
						col.textRead = map[string]bool{}
					}
					col.textRead[cmdFLOGI] = true
					return tl
				}
			}
		}
	}
	sources.Problem(config.TypeMDS, name, "flogi_incomplete",
		fmt.Sprintf("read %d of the %d logins the switch counts", len(logins), total))
	if col.inv != nil && len(col.inv.Logins) > len(logins) {
		return col.inv.Logins // keep the last good table
	}
	return logins
}

// healthTextCommands have a printed form the health parsers also read
// (healthtext.go). The FCNS and FLOGI tables are read as JSON only.
var healthTextCommands = []string{"show system resources", "show system internal flash", "show cores",
	"show cfs lock", "show zone status", "show module", "show process creditmon credit-loss-events", "show version",
	"show fcns database local"}

// healthText asks again, as printed text in one call, the health commands
// whose JSON the release refused ("Structured output unsupported"), left out
// (it broke the joined call) or answered with keys the parser does not know.
// NX-OS 8.4 to 9.4 differ in all three ways; the printed tables do not.
func (col *Collector) healthText(ctx context.Context, outs []Output, now time.Time) {
	h := col.health
	var ask []string
	for _, c := range healthTextCommands {
		for _, o := range outs {
			if o.Cmd != c {
				continue
			}
			if o.Err != nil || (o.Body != nil && len(h.Keys[c]) == 0) {
				ask = append(ask, c)
			}
		}
	}
	if len(ask) == 0 {
		return
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < time.Duration(len(ask))*minCmdTime {
		// A slow switch with no cycle time left: the JSON read is kept.
		slog.Info("health: no cycle time left for the text read", "switch", col.c.src.Name, "commands", ask)
		return
	}
	t, err := col.c.ShowText(ctx, ask...)
	if errors.Is(err, errOutputCount) && len(ask) > 1 {
		// A command that breaks the joined call as JSON may break it as text too.
		t, err = nil, nil
		for _, c := range ask {
			o, e := col.c.ShowText(ctx, c)
			if e != nil || len(o) != 1 {
				o = []Output{{Cmd: c, Err: fmt.Errorf("as text: %v", e)}}
			}
			t = append(t, o[0])
		}
	}
	if err != nil || len(t) != len(ask) {
		slog.Info("health: text read failed", "switch", col.c.src.Name, "commands", ask, "err", err)
		return
	}
	redo := append([]Output{}, outs...)
	got := false
	for _, x := range t {
		if x.Err != nil {
			continue
		}
		txt, _ := x.Body.(string)
		for i := range redo {
			if redo[i].Cmd == x.Cmd {
				redo[i] = Output{Cmd: x.Cmd, Body: txt, At: x.At}
				got = true
			}
		}
		if col.textRead == nil {
			col.textRead = map[string]bool{}
		}
		col.textRead[x.Cmd] = true
	}
	if got {
		col.health = ParseHealth(redo, now)
	}
}

// configDue: the daily running-config copy is due once a day per switch,
// in a slot between 01:00 and 03:00 UTC spread by switch name (so 12
// switches never read their configs together), or at once when there is
// no copy from yesterday either (new install, missed day).
func (col *Collector) configDue(now time.Time) bool {
	name := col.c.src.Name
	day := now.UTC().Format(time.DateOnly)
	if col.cfgDay == day || now.Sub(col.cfgTried) < time.Hour {
		return false
	}
	if HasConfig(col.Dir, name, day) {
		col.cfgDay = day // kept before a restart
		return false
	}
	midnight := now.UTC().Truncate(24 * time.Hour)
	slot := midnight.Add(time.Hour + time.Duration(nameSpread(name, 120))*time.Minute)
	if !now.Before(slot) {
		return true
	}
	return !HasConfig(col.Dir, name, now.UTC().Add(-24*time.Hour).Format(time.DateOnly))
}

// nameSpread maps a name to 0..n-1 (FNV-1a).
func nameSpread(s string, n int) int {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return int(h % uint32(n))
}

// readConfig reads "show running-config" as text in ONE call (a plain show
// command: network-operator may run it), masks the secrets, keeps the copy
// and drops copies older than ConfigKeep.
func (col *Collector) readConfig(ctx context.Context, now time.Time) error {
	src := col.c.src
	outs, err := col.c.ShowText(ctx, RunningConfigCommand)
	if err != nil {
		return err
	}
	if len(outs) != 1 {
		return fmt.Errorf("asked 1 command, got %d outputs", len(outs))
	}
	if outs[0].Err != nil {
		return fmt.Errorf("refused (does the account's role allow show running-config?): %w", outs[0].Err)
	}
	text, _ := outs[0].Body.(string)
	text = CleanConfig(text)
	if strings.TrimSpace(text) == "" {
		return errors.New("empty running config")
	}
	col.cfgAnalytics, col.cfgRead = AnalyticsPortsFromConfig(text), true
	col.dirl.cfg, col.dirl.cfgKnown = DIRLConfigured(text), true // dirl.go
	c := &ConfigCopy{Switch: src.Name, Fabric: src.MDS.Fabric, At: now, Text: text}
	if err := SaveConfig(col.Dir, c); err != nil {
		return err
	}
	col.cfgDay, col.cfgAt = c.Day(), now
	return PruneConfigs(col.Dir, src.Name, ConfigKeep, now)
}

// countersIn counts the leading commands of cmds that are counter commands.
func countersIn(cmds, counters []string) int {
	n := 0
	for _, c := range cmds {
		if !slices.Contains(counters, c) {
			break
		}
		n++
	}
	return n
}

// readClock asks "show clock" (alone, at most every ClockEvery) and keeps the
// switch's zone; a failure keeps the last zone, or none (the process zone,
// TZ, is used) and logs why.
func (col *Collector) readClock(ctx context.Context, now time.Time) {
	if col.clockLoc != nil && now.Sub(col.clockAt) < ClockEvery {
		return
	}
	o := col.showOne(ctx, ClockCommand)
	if o.Err != nil {
		slog.Warn("health: show clock failed, switch times read in the site zone (TZ)", "switch", col.c.src.Name, "err", o.Err)
		return
	}
	loc, ok := ClockZone(o.Body, now)
	if !ok {
		slog.Warn("health: show clock answer not understood, switch times read in the site zone (TZ)", "switch", col.c.src.Name)
		return
	}
	name, off := now.In(loc).Zone()
	slog.Info("switch clock zone", "switch", col.c.src.Name, "zone", name, "offset_s", off)
	col.clockLoc, col.clockAt = loc, now
}
