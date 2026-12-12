package gameday

import "slices"

// What each case teaches and the technologies the player works through
// (cause first). Shown on the case card (techs in a fixed order, so the
// order gives nothing away; the lesson behind a click) and in the reveal.
// TestTeaches: every scenario has both, techs from Techs.

// TechOrder: every technology a case may name, in the order the case list
// shows them.
var TechOrder = []string{"ESXi", "VM", "UCS", "MDS", "NetApp", "PowerMax", "PowerFlex", "OpenShift", "VAST"}

// SortedTechs is techs in TechOrder.
func SortedTechs(techs []string) []string {
	out := []string{}
	for _, t := range TechOrder {
		if slices.Contains(techs, t) {
			out = append(out, t)
		}
	}
	return out
}

type teach struct {
	Techs   []string
	Teaches string
}

var teaches = map[string]teach{
	"quiet-throttle":       {[]string{"NetApp", "VM"}, "Reading where ONTAP spends a LUN's time and telling a deliberate cap from a busy array."},
	"crooked-writes":       {[]string{"NetApp", "VM"}, "Reading LUN write-shape counters and tracing an odd write pattern back to the guest that sends it."},
	"wrong-side":           {[]string{"NetApp", "MDS", "ESXi"}, "Following ALUA path choice across the fabric and seeing when I/O takes the long way round."},
	"busy-neighbour":       {[]string{"NetApp", "VM"}, "Comparing volumes on one aggregate to find who changed while the victim stayed the same."},
	"narrow-pipe":          {[]string{"UCS", "MDS", "VM"}, "Looking at port-channel members one by one instead of trusting the channel total."},
	"one-leg-short":        {[]string{"UCS", "MDS", "ESXi"}, "Checking FI uplink and port-channel member health when a whole chassis slows together."},
	"ghost-path":           {[]string{"MDS", "ESXi"}, "Linking a one-off path event on the host to a change made on the fabric."},
	"one-lane-road":        {[]string{"ESXi"}, "Reading ESXi multipathing settings per device and spotting paths that carry no I/O."},
	"queue-jam":            {[]string{"VM", "ESXi"}, "Checking vCenter settings on the VM when the array says it is idle."},
	"starved-cpu":          {[]string{"VM", "ESXi"}, "Separating guest-reported disk latency from what ESXi and the SAN actually measure."},
	"dirty-fibre":          {[]string{"UCS", "MDS"}, "Reading optic light levels and error counters per link to find a physical-layer fault."},
	"queue-full":           {[]string{"PowerMax", "ESXi", "VM"}, "Using ESXi log status codes to find who overfills a shared array port."},
	"the-ceiling":          {[]string{"PowerMax"}, "Reading a PowerMax storage group's load against its normal and its settings."},
	"rebuild":              {[]string{"PowerFlex"}, "Reading PowerFlex pool protection state and background traffic."},
	"timed-out":            {[]string{"ESXi"}, "Using ESXi abort patterns (which device, which HBA) to decide which layer drops I/O."},
	"no-room":              {[]string{"ESXi"}, "Reading SCSI sense codes in the ESXi log and knowing which layer each one points to."},
	"heartbeat":            {[]string{"ESXi"}, "Reading ESXi log timing to tell what really dropped a datastore for a few seconds."},
	"taken":                {[]string{"ESXi"}, "Reading SCSI status codes in the ESXi log and what each says about the LUN."},
	"crowded-house":        {[]string{"ESXi", "VM"}, "Splitting ESXi latency into queue, kernel and device time to see where I/O waits."},
	"midnight-copy":        {[]string{"MDS", "UCS", "ESXi", "VM"}, "Reading fabric credit-wait counters and tracing back-pressure to the host that causes it."},
	"burst-at-the-door":    {[]string{"ESXi", "VM"}, "Looking past 15-minute averages to short bursts, using peaks and host log lines."},
	"one-eye-shut":         {[]string{"ESXi", "UCS"}, "Comparing a host's HBAs against each other and knowing which link segments the switch cannot see."},
	"lost-credits":         {[]string{"MDS", "UCS"}, "Reading buffer-credit counters on a link and linking them to short VM freezes."},
	"narrow-door":          {[]string{"ESXi"}, "Comparing one host's device settings with its cluster peers when only one host is slow."},
	"dropped-at-the-door":  {[]string{"MDS", "UCS", "ESXi"}, "Finding frames the switch discards and matching them to host-side retries."},
	"dinner-rush":          {[]string{"NetApp", "VM"}, "Reading aggregate disk load and finding which LUN in the volume drives it."},
	"flush-hour":           {[]string{"NetApp", "VM"}, "Reading ONTAP write-flush (CP) behaviour and sorting load by MB/s, not IOPS."},
	"chatterbox":           {[]string{"NetApp", "VM"}, "Reading ONTAP node CPU by domain and linking command count, not size, to latency."},
	"waiting-room":         {[]string{"NetApp", "MDS", "ESXi"}, "Checking array target port command slots, not just bandwidth, after zoning changes."},
	"weak-link":            {[]string{"NetApp"}, "Comparing disks inside one aggregate against each other, not just the average."},
	"night-shift-overtime": {[]string{"NetApp"}, "Reading ONTAP CPU domains and linking background work to front-end latency."},
	"static-on-the-line":   {[]string{"NetApp", "MDS"}, "Reading array-side FC port errors when the switches on the host side look clean."},
	"pm-greedy-device":     {[]string{"PowerMax", "VM"}, "Seeing how one shared PowerMax budget is split, and who uses it up."},
	"pm-loud-front":        {[]string{"PowerMax", "VM"}, "Telling a busy symptom component from the workload that makes it busy."},
	"pm-cold-reads":        {[]string{"PowerMax", "VM"}, "Reading cache hit rates and finding the job that pushes others out of cache."},
	"pm-full-cache":        {[]string{"PowerMax"}, "Reading array cache write-pending and why only writes suffer."},
	"pf-one-loud-volume":   {[]string{"PowerFlex", "VM"}, "Knowing PowerFlex volumes share every disk of a pool, and finding the loud one."},
	"pf-moving-day":        {[]string{"PowerFlex"}, "Linking PowerFlex background data movement to recent work on the estate."},
	"pf-mirror":            {[]string{"PowerFlex"}, "Using read versus write behaviour and elimination to place a PowerFlex fault."},
	"shared-limit":         {[]string{"NetApp", "VM"}, "Finding where a NetApp QoS policy is attached and who shares it."},
	"na-full-house":        {[]string{"NetApp"}, "Reading ONTAP aggregate state beyond load when only writes are slow."},
	"pm-last-track":        {[]string{"PowerMax"}, "Reading PowerMax pool state beyond load when only writes are slow."},
	"forgotten-snapshot":   {[]string{"VM", "ESXi"}, "Checking a VM's vCenter configuration before blaming storage."},
	"memory-on-disk":       {[]string{"VM", "ESXi"}, "Checking what a VM's own resources do to the disk latency its guest reports."},
	"no-room-ds":           {[]string{"ESXi", "VM"}, "Following VMFS-level state for a VM that hangs while the array looks healthy."},
	"blink":                {[]string{"MDS", "UCS", "ESXi"}, "Catching link events that last seconds and never show as a port down in monitoring."},
	"overtime":             {[]string{"MDS", "UCS", "ESXi"}, "Reading error-correction counters that rise before any CRC error shows."},
	"speed-limit":          {[]string{"MDS", "UCS", "ESXi"}, "Knowing a switch can slow a port on purpose, and where it says so."},
}
