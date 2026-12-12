// Package gameday holds the game day scenarios (docs/gamedays.md): storage
// problems to practise on, each with what SANset should conclude, hints, the
// answer, a simulated version (numbers laid over SANset's own reads, seen only
// by the player) and, where the test lab allows, the exact commands a person
// runs on the test gear to cause it for real and to undo it.
//
// SANset runs none of these commands, except in lab mode (internal/gamelab):
// a step with an Act, on a listed lab system, after a person confirms it.
package gameday

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Step is one thing a person does: where, what it does, and the command.
type Step struct {
	Where string `json:"where"`         // "ONTAP CLI", "MDS CLI", "PowerCLI (vCenter)", "vSphere Client", "Test VM (Linux)", "Test VM (Windows)", "By hand"
	Say   string `json:"say"`           // what it does, in plain words
	Cmd   string `json:"cmd,omitempty"` // the command, with {{var}} filled in; empty for a by-hand step
	// Act: the same change as one allow-listed lab action (internal/gamelab),
	// so lab mode can apply it itself; nil for a step a person does.
	Act *Act `json:"act,omitempty"`
}

// Act is a step as a lab action: Kind from gamelab.Kinds, System the lab
// system's name, Params; all may hold {{var}}.
type Act struct {
	Kind   string            `json:"kind"`
	System string            `json:"system"`
	Params map[string]string `json:"params"`
}

// Lab is how to cause the problem for real on test gear.
type Lab struct {
	Before []Step    `json:"before"` // read and write down what is set now (undo puts it back)
	Do     []Step    `json:"do"`
	Undo   []Step    `json:"undo"`
	Safety []string  `json:"safety"`
	Wait   string    `json:"wait"` // when SANset can see it (source pace)
	Needs  []string  `json:"needs"`
	Asks   []VarSpec `json:"asks,omitempty"` // values the person reads off the gear in Before
}

// VarSpec is a value the person types: what it is and a default.
type VarSpec struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Default string `json:"default"`
	Hint    string `json:"hint"`
}

// Rule lays one number over SANset's reads in a simulated game. It applies
// to a query that mentions Metric (and every Query part), to the answer
// series whose labels match Labels (a label the series does not carry does
// not count against it), from the game's start on.
type Rule struct {
	Metric string            `json:"metric"`
	Query  []string          `json:"query,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Value  float64           `json:"value"` // in the query's own unit (ms, %, ratio, count)
	// Add puts a series with Labels in the answer when none matches (a
	// delay center ONTAP had no time in, a counter with no series yet).
	Add bool `json:"add,omitempty"`
	// Daily: a routine that runs at this hour every day (a nightly backup,
	// a busy hour). Queries for the same hours on earlier days ("usual at
	// this hour", an offset in seconds) see it too, so the page shows it as
	// usual, not as a change.
	Daily bool `json:"daily,omitempty"`
}

// LogLine is an ESXi log line a simulated game adds, every Every from the start.
type LogLine struct {
	App   string        `json:"app"`
	Msg   string        `json:"msg"`
	Every time.Duration `json:"every"`
	// Before: the lines begin this long before the game starts (a problem
	// already going on when the player is called).
	Before time.Duration `json:"before,omitempty"`
}

// Scenario is one game.
type Scenario struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Story is the complaint the player gets, as a user would say it.
	Story     string   `json:"story"`
	Level     string   `json:"level"`     // easy | medium | hard
	Platforms []string `json:"platforms"` // what the VM's path must have: netapp, fc, pmax, pflex, ucs
	Minutes   int      `json:"minutes"`   // par time to solve
	// The answer.
	Cause  string   `json:"cause"`            // main cause code (docs/diagnosis.md)
	Accept []string `json:"accept,omitempty"` // other codes that count as SANset seeing it
	Where  string   `json:"where"`            // layer key (Layers)
	// AcceptWhere: other layers that are fair answers too (the evidence sits
	// on both sides, e.g. misaligned writes: the guest writes them, the LUN shows them).
	AcceptWhere []string `json:"-"`
	Fix         string   `json:"fix"`
	Explain     string   `json:"explain"`
	Hints       []string `json:"hints"` // old one-line nudges; the game hands out Clues
	// Clues are the way to the answer, one page and one number at a time:
	// hints give them in order, Give up shows them all as the walkthrough.
	Clues []Clue `json:"-"`
	// Root, when set: the player must also name the exact thing behind the
	// problem (which VM on the host, which LUN in the volume...). The game
	// picks it at start among the VM's neighbours (vars root, root_vm,
	// root_vc, root_naa, root_ds, root_container) and the Sim rules use them.
	Root *Root `json:"-"`
	// Herrings are the red herrings laid in, told at the end.
	Herrings []string `json:"herrings,omitempty"`
	// Simulated game. Empty Sim: no simulated version (Lab only).
	Sim  []Rule    `json:"-"`
	Logs []LogLine `json:"-"`
	// Lab: nil when the test lab cannot make it (simulated only).
	Lab *Lab `json:"lab,omitempty"`
	// HasSim is set from Sim for the page.
	HasSim bool `json:"has_sim"`
}

// Root is the exact thing the player names. Kind says where the game looks
// for candidates (topology.GameShares): host-vm, volume-lun, sg-device,
// pool-volume, own-disk.
type Root struct {
	Kind string `json:"kind"`
	Ask  string `json:"ask"` // the question the player answers
}

// Codename is the name a game shows until it ends: no hint of the answer.
func Codename(id string) string {
	for i, s := range catalogue {
		if s.ID == id {
			return fmt.Sprintf("Case %02d", i+1)
		}
	}
	return "Case"
}

// CaseID is the id a player sees until the game ends ("case-07", matching
// Codename "Case 07"): the real id ("quiet-throttle") names the answer, and
// the browser's network tab shows every id the API sends. Get takes both.
func CaseID(id string) string {
	for i, s := range catalogue {
		if s.ID == id {
			return fmt.Sprintf("case-%02d", i+1)
		}
	}
	return id
}

// realID maps a case id back to the scenario's real id; any other id stays.
func realID(id string) string {
	n, ok := strings.CutPrefix(id, "case-")
	if !ok {
		return id
	}
	var i int
	if _, err := fmt.Sscanf(n, "%d", &i); err != nil || fmt.Sprintf("%02d", i) != n || i < 1 || i > len(catalogue) {
		return id
	}
	return catalogue[i-1].ID
}

// Clue is one step of the way to the answer: where to go, what to read,
// what it tells. Page, Do, Look and Means may hold {{vars}}.
type Clue struct {
	Page  string `json:"page,omitempty"` // UI link to open
	Do    string `json:"do"`             // where to go and what to click
	Look  string `json:"look"`           // the number to read
	Means string `json:"means"`          // what it tells you
	// For the click-through test: the "Why it is slow" step (diagnosis hop
	// key) and the check label that must show the number as bad or warn.
	// Item, when set, is text in the item's name. Empty Hop: nothing to check.
	Hop, Check, Item string `json:"-"`
	// API, when set: the API read behind the clue's page ({{vars}} filled).
	// In the practice view its answer must hold Want; when Want is {{root}}
	// the root must come before every other candidate (the page sorts the
	// culprit to the top, or the player could not pick it out).
	API, Want string `json:"-"`
}

// Layers are the places a cause can be, for the player's answer.
var Layers = []Choice{
	{"guest", "Inside the VM (guest OS, its load)"},
	{"host", "ESXi host (queues, multipathing, CPU)"},
	{"fi", "UCS fabric interconnect uplinks"},
	{"switch", "MDS switch port, cable or zoning"},
	{"array-port", "Array front end (target ports, LIFs, directors)"},
	{"array", "The LUN, volume or storage group itself (QoS, its own I/O)"},
	{"backend", "Array back end (aggregate, pool, disks, node)"},
}

// Choice is a value and its words.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Causes are the answers a player picks from: every scenario's cause and a few more.
var Causes = []Choice{
	{"na-throttle", "NetApp QoS limit holds the LUN back"},
	{"na-misaligned", "Writes not aligned to 4 KB (read-modify-write)"},
	{"na-indirect", "I/O goes through the partner node (indirect paths)"},
	{"na-aggr", "NetApp aggregate past its optimal point (busy neighbour)"},
	{"na-lun-load", "The LUN's own workload grew"},
	{"fab-slow-drain-host", "Slow drain toward the host (port can't take frames fast enough)"},
	{"fab-overload", "Switch port near line rate"},
	{"fab-crc", "Bit errors on a link: bad optic or cable"},
	{"fi-uplink-down", "FI port-channel running on fewer members"},
	{"path-dead-events", "Paths to the LUN dying (zoning, LIF or port down)"},
	{"host-queue-full", "Array answers QUEUE FULL, ESXi throttles"},
	{"host-psp-not-rr", "Multipathing not Round Robin: one path carries all I/O"},
	{"host-queue", "VM queues more I/O than the disk takes (queue depth)"},
	{"host-cpu", "VM waits for CPU"},
	{"pmax-io-limit", "PowerMax host I/O limit on the storage group"},
	{"pmax-fe-director", "PowerMax front-end director saturated"},
	{"pf-rebuild", "PowerFlex rebuilding after a failure"},
	// Close answers (Accept): what SANset sees on the way to the cause.
	{"na-node", "NetApp node past its optimal point (CPU)"},
	{"na-disk", "ONTAP's disk delay center takes the LUN's time"},
	{"na-data", "ONTAP's data (WAFL) delay center takes the LUN's time"},
	{"na-suspend", "ONTAP suspends I/O (consistency points) and the LUN waits"},
	{"na-network", "ONTAP's network delay center takes the LUN's time"},
	{"na-frontend", "ONTAP's front-end (protocol) delay center takes the LUN's time"},
	{"na-ems-port", "ONTAP logged an FC port or LIF down"},
	{"fab-slow-drain-array", "Slow drain toward the array port"},
	{"fab-rxwait-host", "Switch holds frames back toward the host (RxWait): congestion elsewhere"},
	{"fi-uplink-busy", "FI uplinks near line rate"},
	{"host-davg", "The device answers slowly below the host (DAVG)"},
	{"host-wide", "Many VMs on the ESXi host slow while the SAN is clean"},
	{"pmax-group", "PowerMax storage group slow on its own"},
	{"pmax-wp-limit", "PowerMax hits its write-pending limit in bursts"},
	{"pf-degraded", "PowerFlex pool degraded (data not fully protected)"},
	{"pf-volume", "One PowerFlex volume slow, its pool and disks fine"},
	{"clean", "Nothing is wrong"},
}

// CauseName is a cause code in words.
func CauseName(code string) string {
	for _, c := range Causes {
		if c.Value == code {
			return c.Label
		}
	}
	return code
}

// Get returns a scenario by its real id or its case id (CaseID).
func Get(id string) (Scenario, bool) {
	id = realID(id)
	for _, s := range All() {
		if s.ID == id {
			return s, true
		}
	}
	return Scenario{}, false
}

// All is the catalogue.
func All() []Scenario {
	out := slices.Clone(catalogue)
	for i := range out {
		out[i].HasSim = len(out[i].Sim) > 0 || len(out[i].Logs) > 0
	}
	return out
}

var varRE = regexp.MustCompile(`\{\{([a-z0-9_]+)\}\}`)

// Fill puts vars into s; names with no value stay as <name> and are returned.
func Fill(s string, vars map[string]string) (string, []string) {
	var missing []string
	out := varRE.ReplaceAllStringFunc(s, func(m string) string {
		k := m[2 : len(m)-2]
		if v := vars[k]; v != "" {
			return v
		}
		if !slices.Contains(missing, k) {
			missing = append(missing, k)
		}
		return "<" + k + ">"
	})
	return out, missing
}

// FillSteps fills every step.
func FillSteps(steps []Step, vars map[string]string) ([]Step, []string) {
	var missing []string
	out := make([]Step, len(steps))
	for i, s := range steps {
		var m1, m2 []string
		s.Say, m1 = Fill(s.Say, vars)
		s.Cmd, m2 = Fill(s.Cmd, vars)
		if s.Act != nil {
			a := Act{Kind: s.Act.Kind, Params: map[string]string{}}
			var m3 []string
			a.System, m3 = Fill(s.Act.System, vars)
			m2 = append(m2, m3...)
			for k, v := range s.Act.Params {
				a.Params[k], m3 = Fill(v, vars)
				m2 = append(m2, m3...)
			}
			s.Act = &a
		}
		out[i] = s
		for _, k := range append(m1, m2...) {
			if !slices.Contains(missing, k) {
				missing = append(missing, k)
			}
		}
	}
	return out, missing
}

// FillRules fills the rules' labels and query parts; a rule with a value missing is dropped.
func FillRules(rules []Rule, vars map[string]string) []Rule {
	var out []Rule
next:
	for _, r := range rules {
		c := r
		c.Labels = map[string]string{}
		for k, v := range r.Labels {
			f, miss := Fill(v, vars)
			if len(miss) > 0 {
				continue next
			}
			c.Labels[k] = f
		}
		c.Query = nil
		for _, q := range r.Query {
			f, miss := Fill(q, vars)
			if len(miss) > 0 {
				continue next
			}
			c.Query = append(c.Query, f)
		}
		out = append(out, c)
	}
	return out
}

// Covers says whether the VM's path has every platform the scenario needs.
func (s Scenario) Covers(have map[string]bool) bool {
	for _, p := range s.Platforms {
		if !have[p] {
			return false
		}
	}
	return true
}

// Detected says whether a diagnosis cause counts as SANset seeing this scenario.
func (s Scenario) Detected(code string) bool {
	return code != "" && (code == s.Cause || slices.Contains(s.Accept, code))
}

// TestNames says whether a name looks like test gear (test, tst, lab, dev,
// poc, sandbox, gameday, gd-): the page warns before a game on anything else.
func TestNames(names ...string) bool {
	for _, n := range names {
		l := strings.ToLower(n)
		for _, w := range []string{"test", "tst", "lab", "dev", "poc", "sandbox", "gameday", "gd-", "gd_", "practice", "train"} {
			if strings.Contains(l, w) {
				return true
			}
		}
	}
	return false
}

// VarNames lists the {{var}} names in s.
func VarNames(s string) []string {
	var out []string
	for _, m := range varRE.FindAllStringSubmatch(s, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}
