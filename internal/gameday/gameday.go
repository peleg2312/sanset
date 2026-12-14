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
	"strconv"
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

	// How the value is laid over the base (the real number). At most one of
	// Plus and Factor; neither: the series reads Value (the old behaviour).
	// Use Plus and Factor to keep levels consistent: a LUN's extra 5k IOPS is
	// Plus 5000 on the LUN, its volume, its aggregate and node, so parents
	// stay >= the sum of their members and read + write = total.
	//
	// Plus: Value is added to the base (a load on top of the usual one).
	Plus bool `json:"plus,omitempty"`
	// Factor, when not 0: the base is multiplied by it (Value is ignored).
	// lun_remote_ops Factor 0.7 on a LUN whose total stays as it is.
	Factor float64 `json:"factor,omitempty"`
	// From and Until: when the rule is on, as offsets from the overlay's
	// start (the game's start minus SimLead). From 0: from the start;
	// negative From: before it (a herring that began earlier); Until 0: to
	// the end. A herring that rises at the same minute as the cause is a
	// strong false pointer: give it another From.
	From  time.Duration `json:"from,omitempty"`
	Until time.Duration `json:"until,omitempty"`
	// Drop removes the matching series' points while the rule is on (a
	// series that stops: an SDS gone, a port that no longer reports).
	Drop bool `json:"drop,omitempty"`
	// Of, when set: Value is a multiple of the game var Of, a usual number
	// SANset read at the start (pmax_sg_iops, pf_pool_wiops, vm_iops), so a
	// load or a limit fits the group it lands on: Value 1.25, Of
	// "pmax_sg_iops" is a limit a quarter over the group's usual IOPS.
	// FillRules does the multiplication; a game without the var drops the rule.
	Of string `json:"of,omitempty"`
	// Jitter, when not 0: a set Value or a Factor differs a little per
	// object (up to +-Jitter of it, fixed by the series' labels), so the
	// neighbours a Spread slows do not all read the same 8.5 ms.
	Jitter float64 `json:"jitter,omitempty"`
	// AtLeast: a set Value never lowers the series (the number is the larger
	// of the two): a neighbour a Spread slows that is already slower keeps
	// its own, worse number.
	AtLeast bool `json:"at_least,omitempty"`
}

// LogLine is an ESXi log line a simulated game adds, every Every from the start.
type LogLine struct {
	App   string        `json:"app"`
	Msg   string        `json:"msg"`
	Every time.Duration `json:"every"`
	// Before: the lines begin this long before the game starts (a problem
	// already going on when the player is called).
	Before time.Duration `json:"before,omitempty"`
	// Once: the line is logged one time only, Before the game's start (a
	// burst: paths dying when a zone lost a member), not every Every.
	Once bool `json:"once,omitempty"`
	// Hosts: the ESXi hosts that log the line, comma-separated, {{vars}}
	// allowed ("{{host}},{{root_host}}", or a var that fills to a list).
	// Empty: the game's host (Events.Host), or every host of Events.Hosts.
	Hosts string `json:"hosts,omitempty"`
}

// Spread scopes (Scenario.Spread): what else shares the saturated resource.
const (
	SpreadDevice      = "device"       // the other VMs on the game's device (naa)
	SpreadLUNSiblings = "lun-siblings" // the other LUNs of the NetApp volume ({{na_volume}}) and their VMs
	SpreadVolume      = "volume"       // same as lun-siblings (the volume is the shared thing)
	SpreadAggr        = "aggr"         // every volume on {{na_aggr}}, their LUNs and VMs
	SpreadSG          = "sg"           // every device of the PowerMax storage group {{pmax_sg}} and their VMs
	SpreadPool        = "pool"         // every PowerFlex volume of {{pf_pool}} and their VMs
	SpreadArray       = "array"        // devices of the whole array ({{pmax_array}} or {{na_cluster}}), capped
	SpreadHost        = "host"         // the other VMs on {{host}}
	SpreadFIPC        = "fi-pc"        // the VMs on the hosts behind the same FI ({{fi}}) port-channel
)

// SpreadScopes lists the scopes Spread takes.
var SpreadScopes = []string{SpreadDevice, SpreadLUNSiblings, SpreadVolume, SpreadAggr, SpreadSG, SpreadPool, SpreadArray, SpreadHost, SpreadFIPC}

// Spread says a game's effect reaches what shares the saturated resource:
// the game VM's latency rules (sanset_vm_*latency*, Value x Factor; the
// device scope copies every sanset_vm_ rule at full value) and its ESXi
// per-LUN rules (sanset_esx_lun_*) go to the VMs and devices of Scope; the
// object rules (lun_ latency on {{na_lun}}, volume_ latency on
// {{na_volume}}, sanset_powermax_device_ on the game's device,
// sanset_powerflex_volume_ on {{pf_volume}}) go to the scope's other
// objects of the same kind. The copies go before the game's own rules, so
// the game's own object keeps its value. Done in api spreadGameRules.
type Spread struct {
	Scope string `json:"scope"`
	// Factor scales the copies: 0.5 = half the game VM's value (a Plus
	// rule: half its delta; a Factor rule: half its rise). 0 means 1.
	Factor float64 `json:"factor,omitempty"`
}

// Inventory overlay kinds (InvRule.Kind). Args per kind; every value may
// hold {{vars}}. The practice view's topology reads (paths, zones, LUN
// routes, multipathing, FI uplinks, LIFs, SDSs, Changes) see the change;
// the real snapshot is never written (api gameday_inv.go: temporary views
// over the read-only snapshot, per game).
const (
	// zone, wwpn: the member leaves the zone (every fabric's zone of that name).
	InvZoneMemberRemoved = "zone-member-removed"
	// host, hba (vmhba2) or wwpn, optional naa: the HBA's paths read dead
	// (ESXi path counts and states; with naa only that device's).
	InvPathDead = "path-dead"
	// host, value (VMW_PSP_MRU, VMW_PSP_FIXED, VMW_PSP_RR), optional naa: the path policy.
	InvPSP = "psp"
	// host, value (16), optional naa: the device queue depth (DQLEN).
	InvDQLEN = "dqlen"
	// switch, member (fc1/28): the port-channel member is down (MDS member
	// and port state, the FI uplink that logs in there, its logins).
	InvPCMemberDown = "pc-member-down"
	// cluster, lif, optional host: the FC LIF is down (its state, and the
	// host's paths to it dead).
	InvLIFDown = "lif-down"
	// system, sds: the PowerFlex SDS reads disconnected.
	InvSDSDown = "sds-down"
	// system, sds (new name), like (an SDS to copy the protection domain
	// and fault set from): an SDS is added.
	InvSDSAdded = "sds-added"
	// host, vc, optional system: the host's PowerFlex client (SDC) reads
	// Disconnected from the MDM (pflex_sdcs.state).
	InvSDCDown = "sdc-down"
	// wwpn: the initiator is left out of every NetApp igroup and PowerMax
	// initiator group that holds it (LUN masking: the array no longer
	// presents its LUNs to that HBA).
	InvInitiatorUnmasked = "initiator-unmasked"
)

// InvKinds lists the inventory overlay kinds.
var InvKinds = []string{InvZoneMemberRemoved, InvPathDead, InvPSP, InvDQLEN, InvPCMemberDown, InvLIFDown, InvSDSDown, InvSDSAdded, InvInitiatorUnmasked}

// InvRule changes one inventory fact in a simulated game's practice view.
type InvRule struct {
	Kind string            `json:"kind"`
	Args map[string]string `json:"args"`
}

// ChangeRow is a row a simulated game adds to the change history (the
// Changes page, a VM's "Changes, 24 h", What changed). At: offset from the
// overlay's start (the game's start minus SimLead), so 0 is when the
// problem began. Kind is a topology change kind (zone, login, port, ucs,
// powerflex, config, sg, ...). Object, Detail and Refs may hold {{vars}};
// Refs are the objects it touches ("host:{{vc}}/{{host}}", "lun:{{naa}}",
// "port:{{switch}}/{{port}}", "pflex:{{pf_system}}/...").
type ChangeRow struct {
	At     time.Duration `json:"at"`
	Kind   string        `json:"kind"`
	Action string        `json:"action"` // added | removed | changed
	Object string        `json:"object"`
	Detail string        `json:"detail"`
	Refs   []string      `json:"refs,omitempty"`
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
	// root_vc, root_naa, root_ds, root_container, the kind's root_* extras
	// and the root's objects, RootKinds) and the Sim rules use them.
	Root *Root `json:"-"`
	// NoRoot: why the case has no exact root to name (a setting the cause
	// already names, a fault with one place only). Every scenario has a Root
	// or a NoRoot (TestCatalogueRules).
	NoRoot string `json:"-"`
	// FixAt: where the fix is done, for grouping the fix choices: vm,
	// fabric, netapp, pmax, pflex. Empty: from Where and Platforms (fixAt).
	FixAt string `json:"-"`
	// Herrings are the red herrings laid in, told at the end.
	Herrings []string `json:"herrings,omitempty"`
	// AcceptFull: other cause codes that earn full cause points when the
	// root is named right (the rule is "cause = mechanism, root = who": a
	// player who names the mechanism by another fair name and the right
	// root has it). Without the root they count as Accept (near).
	AcceptFull []string `json:"-"`
	// Simulated game. Empty Sim, Logs and Inv: no simulated version (Lab only).
	Sim  []Rule    `json:"-"`
	Logs []LogLine `json:"-"`
	// Spread: what else the game's effect reaches (scopes above). Empty: a
	// cause in the array, back end or array port reaches the other VMs on
	// the game's device (SpreadDevice); anything else stays with the VM.
	Spread []Spread `json:"-"`
	// Inv: inventory facts the game changes (a zone member gone, paths dead,
	// a path policy, a port-channel member down, a LIF down, an SDS down).
	Inv []InvRule `json:"-"`
	// Changes: rows the game adds to the change history.
	Changes []ChangeRow `json:"-"`
	// Lab: nil when the test lab cannot make it (simulated only).
	Lab *Lab `json:"lab,omitempty"`
	// HasSim is set from Sim for the page.
	HasSim bool `json:"has_sim"`
	// Techs: the technologies the case works through (teaches.go), in
	// TechOrder on the case list so the order names no cause. Teaches: the
	// skill it trains, one line.
	Techs   []string `json:"techs,omitempty"`
	Teaches string   `json:"teaches,omitempty"`
}

// Root is the exact thing the player names. Kind says where the game looks
// for candidates (RootKinds; topology.GameShares).
type Root struct {
	Kind string `json:"kind"`
	Ask  string `json:"ask"` // the question the player answers
	// Also: other candidates (game vars, "{{lif_owner_b}}") that are the
	// root just as well and earn full root points: the evidence cannot
	// tell them apart (both owner LIFs down).
	Also []string `json:"-"`
}

// RootKind is one Root.Kind: what the candidates are, the root_* vars the
// game fills besides root (the object's name), root_vm/root_vc (a VM that
// uses it), root_naa, root_ds, root_container and root_peer_1..7 (the other
// objects offered), and an example.
type RootKind struct {
	Kind, Candidates, Vars, Example string
	// VMStep: the player also names the VM behind the object (second root
	// step, run.root_vms): the object alone earns part of the root points.
	VMStep bool
	// Min: fewest candidates for the case to fit a VM (3 when 0).
	Min int
}

// RootKinds are the kinds Root.Kind takes. Every root also gets the root's
// objects (api rootObjectVars, topology.GameRootVars): root_host (the root
// VM's host), root_na_cluster/svm/volume/lun/node/aggr, root_pmax_array/dev/sg,
// root_pf_system/pool/volume, for rootLoad.
var RootKinds = []RootKind{
	{Kind: "host-vm", Candidates: "the other VMs on the game VM's ESXi host", Example: `Root{Kind: "host-vm", Ask: "Which VM on the host fills its queues?"}`},
	{Kind: "device-vm", Candidates: "the other VMs on the game's device (naa)", Example: `Root{Kind: "device-vm", Ask: "Which VM on the datastore sends the misaligned writes?"}`},
	{Kind: "arrayport-vm", Candidates: "VMs on any host zoned to the game's array port ({{target_wwpn}})", Vars: "root_host", Example: `Root{Kind: "arrayport-vm", Ask: "Which VM sends the bursts to the array port?"}`},
	{Kind: "volume-lun", Candidates: "the other LUNs in the game LUN's NetApp volume", VMStep: true, Example: `Root{Kind: "volume-lun", Ask: "Which LUN in the volume, and which VM on it?"}`},
	{Kind: "aggr-volume", Candidates: "other volumes on the game volume's aggregate", Example: `Root{Kind: "aggr-volume", Ask: "Which volume on the aggregate?"}`},
	{Kind: "node-port", Candidates: "the FC target ports of the cluster's nodes (where its LIFs sit); only the owner node's can be the root", Vars: "root_node, root_port",
		Example: `Root{Kind: "node-port", Ask: "Which target port refuses commands?"}; Sim: Rule{Metric: "fcp_threshold_full", Labels: map[string]string{"node": "{{root_node}}", "port": "{{root_port}}"}, ...}`},
	{Kind: "path-lif", Candidates: "the FC LIFs of the game's SVM; only the owner node's can be the root", Vars: "root_node, root_port, root_lif_wwpn",
		Example: `Root{Kind: "path-lif", Ask: "Which LIF is down?"}; Inv: InvRule{Kind: InvLIFDown, Args: map[string]string{"cluster": "{{na_cluster}}", "lif": "{{root}}"}}`},
	{Kind: "aggr-disk", Candidates: "the disks of the game's aggregate (Harvest disk_busy by disk, else 24 made-up shelf.bay names)", Vars: "root_aggr",
		Example: `Root{Kind: "aggr-disk", Ask: "Which disk is slow?"}; Sim: rootAndPeers("disk_busy", "disk", naAggrLabels(), 93, 30)`},
	{Kind: "node-volume-efficiency", Candidates: "the other volumes on the node that owns the game LUN", Vars: "root_svm, root_aggr", Min: 3,
		Example: `Root{Kind: "node-volume-efficiency", Ask: "Which volume's efficiency job runs now?"}`},
	{Kind: "sg-device", Candidates: "the other devices in the game device's PowerMax storage group", VMStep: true, Example: `Root{Kind: "sg-device", Ask: "Which device, and which VM on it?"}`},
	{Kind: "array-sg", Candidates: "the other storage groups on the game's PowerMax array that a VM uses", Vars: "root_array", Example: `Root{Kind: "array-sg", Ask: "Which storage group floods the cache?"}`},
	{Kind: "pool-volume", Candidates: "the other volumes in the game volume's PowerFlex pool", VMStep: true, Example: `Root{Kind: "pool-volume", Ask: "Which volume, and which VM on it?"}`},
	{Kind: "sds", Candidates: "the SDSs of the protection domain under the game's pool", Vars: "root_pd", Example: `Root{Kind: "sds", Ask: "Which SDS failed?"}; Inv: InvRule{Kind: InvSDSDown, Args: map[string]string{"system": "{{pf_system}}", "sds": "{{root}}"}}`},
	{Kind: "pc-member", Candidates: "the port-channel members on {{pc_switch}} (\"switch member\"); only the FI port-channel's members can be the root", Vars: "root_switch, root_channel, root_member",
		Example: `Root{Kind: "pc-member", Ask: "Which member is down?"}; Inv: InvRule{Kind: InvPCMemberDown, Args: map[string]string{"switch": "{{root_switch}}", "member": "{{root_member}}"}}`},
	{Kind: "zone-member", Candidates: "the zones that hold one of the game host's HBAs; only {{hba_wwpn}}'s zones can be the root", Vars: "root_fabric, root_member, root_vsan", Min: 2,
		Example: `Root{Kind: "zone-member", Ask: "Which zone lost a member?"}; Inv: InvRule{Kind: InvZoneMemberRemoved, Args: map[string]string{"zone": "{{root}}", "wwpn": "{{root_member}}"}}`},
	{Kind: "vmdk-limit", Candidates: "the game VM's own virtual disks as sanset_vm_disk_iops_limit names them, \"scsi0:N\" (its datastore device first; padded to 3 on that device until the per-VMDK inventory lands)", Vars: "root_disk_naa",
		Example: `Root{Kind: "vmdk-limit", Ask: "Which virtual disk is capped?"}`},
	{Kind: "own-disk", Candidates: "the game VM's own datastores and RDMs", Example: `Root{Kind: "own-disk", Ask: "Which of its disks?"}`},
}

// RootKindOf returns the kind's entry (ok false for an unknown kind).
func RootKindOf(kind string) (RootKind, bool) {
	for _, k := range RootKinds {
		if k.Kind == kind {
			if k.Min == 0 {
				k.Min = 3
			}
			return k, true
		}
	}
	return RootKind{}, false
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
	{"ipnet", "IP storage network (PowerFlex SDS / iSCSI / NVMe-TCP links, NICs, MTU)"},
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
	{"vm-iops-limit", "An IOPS limit on the VM's virtual disk"},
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
	{"fi-server-link", "The blade side of the lane loses frames (VIC, IOM or FI server port)"},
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
		out[i].HasSim = out[i].Simulated()
		if t, ok := teaches[out[i].ID]; ok {
			out[i].Techs, out[i].Teaches = slices.Clone(t.Techs), t.Teaches
		}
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
		if r.Of != "" {
			x, err := strconv.ParseFloat(vars[r.Of], 64)
			if err != nil || x <= 0 {
				continue next
			}
			c.Value, c.Of = r.Value*x, ""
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

// Simulated says whether the scenario has a simulated version: numbers,
// log lines or inventory facts to lay over the practice view.
func (s Scenario) Simulated() bool {
	return len(s.Sim) > 0 || len(s.Logs) > 0 || len(s.Inv) > 0 || len(s.Changes) > 0
}

// FillInv fills the inventory rules' args; a rule with a value missing is dropped.
func FillInv(rules []InvRule, vars map[string]string) []InvRule {
	var out []InvRule
next:
	for _, r := range rules {
		c := InvRule{Kind: r.Kind, Args: map[string]string{}}
		for k, v := range r.Args {
			f, miss := Fill(v, vars)
			if len(miss) > 0 {
				continue next
			}
			c.Args[k] = f
		}
		out = append(out, c)
	}
	return out
}

// FillChanges fills the change rows; a row with a value missing is dropped
// (a ref with a value missing is left out).
func FillChanges(rows []ChangeRow, vars map[string]string) []ChangeRow {
	var out []ChangeRow
	for _, r := range rows {
		c := r
		var m1, m2 []string
		c.Object, m1 = Fill(r.Object, vars)
		c.Detail, m2 = Fill(r.Detail, vars)
		if len(m1)+len(m2) > 0 {
			continue
		}
		c.Refs = nil
		for _, ref := range r.Refs {
			if f, miss := Fill(ref, vars); len(miss) == 0 {
				c.Refs = append(c.Refs, f)
			}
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

// commonWords are words of a ticket that every storage text uses: a fix
// that repeats them tells nothing (TicketWords leaves them out).
var commonWords = map[string]bool{"array": true, "storage": true, "writes": true, "reads": true, "reading": true, "writing": true, "every": true,
	"again": true, "another": true, "hours": true, "minutes": true, "speed": true, "throughput": true, "slower": true, "slowly": true,
	"faster": true, "latency": true, "though": true, "because": true, "things": true, "nothing": true, "changed": true, "change": true,
	"before": true, "about": true, "still": true, "since": true, "their": true, "there": true, "which": true, "where": true, "would": true,
	"could": true, "should": true, "after": true, "other": true, "times": true, "while": true, "during": true, "server": true,
	"network": true, "switch": true, "hosts": true, "disks": true, "volume": true, "volumes": true, "database": true, "machine": true}

var ticketWordRE = regexp.MustCompile(`[a-z][a-z-]{5,}`)

// TicketWords are the telling words of a ticket (story): six letters or
// more, {{vars}} and common storage words left out ("maintenance",
// "vmotion", "backup"). A fix choice that repeats one points at itself
// (or, as a decoy, pulls the wrong way): fix texts never carry them.
func TicketWords(story string) []string {
	story = strings.ToLower(varRE.ReplaceAllString(story, ""))
	var out []string
	for _, w := range ticketWordRE.FindAllString(story, -1) {
		w = strings.Trim(w, "-")
		if len(w) >= 6 && !commonWords[w] && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// RepeatsTicket returns the first ticket word text repeats ("" when none).
func RepeatsTicket(story, text string) string {
	l := strings.ToLower(text)
	for _, w := range TicketWords(story) {
		if regexp.MustCompile(`\b` + regexp.QuoteMeta(w) + `\b`).MatchString(l) {
			return w
		}
	}
	return ""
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
