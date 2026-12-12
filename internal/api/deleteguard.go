package api

// Delete checks against replication (docs/replication.md, docs/capacity.md).
// The topology snapshot answers "does anything use this device"; replication
// and snapshot state live in the metrics store. A device in an SRDF pair or
// a SnapMirror relationship is never safe to remove, and SANset says which
// replication it did not read.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// naLUN is one ONTAP LUN found by serial in Harvest's lun_labels.
type naLUN struct {
	Cluster, SVM, Volume, LUN string
	Used                      *int64 // lun_size_used
}

// delGuard is what the delete checks read from the metrics store.
type delGuard struct {
	repl    *replSet // nil: not read
	replErr string
	ontap   map[string]naLUN // serial (lower hex) -> LUN; nil: not read
	naErr   string
}

// hold is one reason not to remove an object yet.
type hold struct{ verdict, text string }

// guard reads replication state (cached a minute) and the ONTAP LUNs of the
// given serials. It never fails: what it could not read it says.
func (s *Server) guard(key string, serials []string) *delGuard {
	g := &delGuard{}
	if s.Metrics == nil {
		g.replErr, g.naErr = "metrics store not configured", "metrics store not configured"
		return g
	}
	r, err := s.replCache.get("", func() (*replSet, error) {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadReplication(c)
	})
	if err != nil {
		g.replErr = err.Error()
	} else {
		g.repl = r
	}
	if len(serials) > 0 {
		m, err := s.naLunCache.get(key, func() (map[string]naLUN, error) {
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return s.ontapLUNs(c, serials)
		})
		if err != nil {
			g.naErr = err.Error()
		} else {
			g.ontap = m
		}
	}
	return g
}

// ontapLUNs finds LUNs by serial (lun_labels) and reads their used space.
func (s *Server) ontapLUNs(ctx context.Context, serials []string) (map[string]naLUN, error) {
	out := map[string]naLUN{}
	const chunk = 200
	for i := 0; i < len(serials); i += chunk {
		part := serials[i:min(i+chunk, len(serials))]
		var err error
		lsets := lunLabelsBySerial(func(q string, key func(map[string]string) string) map[string]float64 {
			v, e := s.instant(ctx, q, key)
			if e != nil && err == nil {
				err = e
			}
			return v
		}, part, "cluster", "svm", "volume", "lun")
		if err != nil {
			return nil, err
		}
		lab := map[string]bool{}
		for _, l := range lsets {
			lab[l["serial_hex"]+"\x00"+naKeyStr(l["cluster"], l["svm"], l["volume"], l["lun"])] = true
		}
		var vols []string
		// Two clusters can hold a LUN with one serial (a SnapMirror or SVM-DR
		// copy keeps it): go in key order so the one kept is the same every time.
		keys := make([]string, 0, len(lab))
		for k := range lab {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sr, key, _ := strings.Cut(k, "\x00")
			p := strings.SplitN(key, "/", 4)
			if len(p) != 4 {
				continue
			}
			out[sr] = naLUN{Cluster: p[0], SVM: p[1], Volume: p[2], LUN: p[3]}
			vols = append(vols, p[2])
		}
		if len(vols) == 0 {
			continue
		}
		// Any template's LUN labels (lun as full path or only path, vserver): ontaplabels.go.
		used, err := s.instant(ctx, "max by ("+naLUNBy+") (last_over_time(lun_size_used{volume=~"+metricRE(uniq(vols))+"}[2h]))", naLUNKey)
		if err != nil {
			continue // the LUNs are found; only their used space is missing
		}
		for sr, l := range out {
			if v, ok := used[naKeyStr(l.Cluster, l.SVM, l.Volume, l.LUN)]; ok && v >= 0 {
				b := int64(v)
				l.Used = &b
				out[sr] = l
			}
		}
	}
	return out, nil
}

// holds lists what stops removing an object on array (PowerMax storage
// groups) or the ONTAP LUN with serial. Pure, for tests.
func (g *delGuard) holds(array string, sgs []string, serial string) []hold {
	var out []hold
	if g.repl != nil && array != "" {
		for _, it := range g.repl.Items {
			if it.Kind != "srdf" || it.System != array || !slices.Contains(sgs, it.Object) {
				continue
			}
			var st []string
			if it.Group != "" {
				st = append(st, "RDF group "+it.Group)
			}
			if it.State != "" {
				st = append(st, it.State)
			}
			if it.Tracks != nil && *it.Tracks > 0 {
				st = append(st, fmtCount(*it.Tracks)+" tracks owed")
			}
			t := fmt.Sprintf("In SRDF: storage group %s pairs with %s", it.Object, arrayName(it.Remote))
			tail := ". Remove the SRDF pair first; the remote copy goes with it."
			if strings.Contains(strings.ToUpper(it.Role), "R2") { // the target side: this is the protection copy
				t = fmt.Sprintf("In SRDF: storage group %s is the R2 (target) of %s", it.Object, arrayName(it.Remote))
				tail = ". Removing it breaks protection of the R1 side; remove the SRDF pair first."
			}
			if len(st) > 0 {
				t += " (" + strings.Join(st, ", ") + ")"
			}
			out = append(out, hold{"replicated", t + tail})
		}
		for _, sg := range sgs {
			if n := g.repl.pmSnaps[array+"/"+sg]; n > 0 {
				out = append(out, hold{"check_first", fmt.Sprintf("Storage group %s has %s SnapVX snapshots (restore points). Check them first.", sg, fmtCount(n))})
			}
		}
	}
	if l, ok := g.ontap[serial]; ok && serial != "" && g.repl != nil {
		vol := l.SVM + ":" + l.Volume
		for _, it := range g.repl.Items {
			if it.Kind != "snapmirror" {
				continue
			}
			role, whole := smRole(it, l)
			if role == "" {
				continue
			}
			t := fmt.Sprintf("In SnapMirror: volume %s is %s of %s → %s", vol, role, it.Source, it.Object)
			if whole {
				t = fmt.Sprintf("In SnapMirror SVM DR: volume %s is in SVM %s, %s of %s → %s (every volume)", vol, l.SVM, role, strings.TrimSuffix(it.Source, ":"), strings.TrimSuffix(it.Object, ":"))
			}
			if it.State != "" {
				t += " (" + it.State + ")"
			}
			tail := ". Break and delete the relationship first."
			if role == "the destination" {
				tail = ". Removing the destination breaks protection of the source; break and delete the relationship first."
			}
			out = append(out, hold{"replicated", t + tail})
		}
		// Snapshots of the volume keep the LUN's blocks: deleting the LUN
		// frees nothing until they expire, and they may be someone's restore point.
		if n := g.repl.naSnaps[naKeyStr(l.Cluster, l.SVM, l.Volume)]; n > 0 {
			out = append(out, hold{"check_first", fmt.Sprintf("Volume %s has %s ONTAP snapshots (restore points) holding this LUN's data. Check them first.", vol, fmtCount(n))})
		}
	}
	return out
}

// checkDelete adds the replication holds to a LUN page's delete check and
// says what was and was not read.
func (g *delGuard) checkDelete(d *topology.LUNDetail) {
	c := &d.Delete
	c.Missing = slices.DeleteFunc(c.Missing, func(m string) bool { return m == topology.MissingReplication })
	var array string
	var sgs []string
	if d.PowerMax != nil {
		array, sgs = d.PowerMax.Array, d.PowerMax.StorageGroups
	}
	serial := netappSerial(d.NAA)
	switch {
	case d.PowerMax != nil && g.repl == nil:
		c.Missing = append(c.Missing, "SRDF and SnapVX (replication not read: "+g.replErr+")")
	case d.PowerMax != nil && g.repl.pmUnread[array]:
		c.Missing = append(c.Missing, "SRDF and SnapVX (Unisphere did not answer the replication read of array "+array+")")
	case d.PowerMax != nil && g.repl.sgUnreadIn(array, sgs) != "":
		c.Missing = append(c.Missing, "SRDF and SnapVX (Unisphere could not read storage group "+g.repl.sgUnreadIn(array, sgs)+" of array "+array+")")
	case d.PowerMax != nil:
		if g.repl.srdfRead {
			c.Checked = append(c.Checked, "SRDF per storage group (Unisphere)")
		} else {
			c.Missing = append(c.Missing, "SRDF (the read failed)")
		}
		if g.repl.snapRead {
			c.Checked = append(c.Checked, "SnapVX snapshots per storage group")
		} else {
			c.Missing = append(c.Missing, "SnapVX snapshots (the read failed)")
		}
		if len(sgs) == 0 {
			c.Missing = append(c.Missing, "SRDF and SnapVX of a device in no storage group")
		}
	case serial != "" && (g.repl == nil || g.ontap == nil):
		why := g.replErr
		if why == "" {
			why = g.naErr
		}
		c.Missing = append(c.Missing, "SnapMirror (not read: "+why+")")
	case serial != "":
		if _, ok := g.ontap[serial]; !ok {
			c.Missing = append(c.Missing, "SnapMirror (Harvest has no LUN with this serial)")
		} else if !g.repl.smRead {
			c.Missing = append(c.Missing, "SnapMirror (the read failed)")
		} else {
			c.Checked = append(c.Checked, "SnapMirror (Harvest)")
			l := g.ontap[serial]
			if _, ok := g.repl.naSnaps[naKeyStr(l.Cluster, l.SVM, l.Volume)]; ok {
				c.Checked = append(c.Checked, "ONTAP snapshots of its volume (Harvest)")
			} else {
				c.Missing = append(c.Missing, "ONTAP snapshots (Harvest reports no volume_snapshot_count for its volume)")
			}
		}
	case d.PowerFlex == nil:
		c.Missing = append(c.Missing, "replication (array not polled)")
	}
	for _, h := range g.holds(array, sgs, serial) {
		c.AddHold(h.verdict, h.text)
	}
	// Replication that could not be read is not "nothing": a green "Yes"
	// next to "Not checked: SRDF (the read failed)" was read as safe. The
	// Reclaim list already takes "safe" off these (guardReclaim).
	if what := g.unread(d.PowerMax != nil, array, serial, sgs); what != "" && weakVerdict(c.Verdict) {
		c.AddHold("check_first", "SANset could not read "+what+" for it, so it cannot tell whether a remote copy or a snapshot still needs it. Check first.")
	}
	// The other side of a Metro pair (or a migration target): its own
	// storage groups' SRDF and SnapVX hold the removal too.
	if d.PowerMax != nil {
		for _, tw := range d.PowerMax.Twins {
			array, _, _ := strings.Cut(tw, "/")
			for _, h := range g.holds(array, d.PowerMax.TwinGroups[tw], "") {
				if !slices.Contains(c.Hold, h.text) {
					c.AddHold(h.verdict, h.text)
				}
			}
		}
	}
}

// unread names the replication of a PowerMax device (pmax) or an ONTAP LUN
// (serial) that the metrics store did not answer for, or that the collector
// could not read on the device's array; "" when it was read.
func (g *delGuard) unread(pmax bool, array, serial string, sgs []string) string {
	switch {
	case pmax && g.repl == nil:
		return "SRDF and SnapVX"
	case pmax && g.repl.pmUnread[array]:
		return "SRDF and SnapVX"
	case pmax && g.repl.sgUnreadIn(array, sgs) != "":
		return "SRDF and SnapVX of storage group " + g.repl.sgUnreadIn(array, sgs)
	case pmax && !g.repl.srdfRead && !g.repl.snapRead:
		return "SRDF and SnapVX"
	case pmax && !g.repl.srdfRead:
		return "SRDF"
	case pmax && !g.repl.snapRead:
		return "SnapVX snapshots"
	case pmax:
		return ""
	case serial != "" && (g.repl == nil || g.ontap == nil):
		return "SnapMirror"
	case serial != "" && !g.repl.smRead:
		if _, ok := g.ontap[serial]; ok {
			return "SnapMirror"
		}
	}
	return ""
}

// weakVerdict: a removal verdict that a "check first" outranks (safe, or
// advice on what to do before removing).
func weakVerdict(v string) bool {
	return v == "safe_to_unmask" || v == "unmask_first" || v == "remove_mapping_first"
}

// lunDetail is the device page: the topology's answer plus replication.
func (s *Server) lunDetail(ctx context.Context, t *topology.Snapshot, naa string) (*topology.LUNDetail, error) {
	d, err := t.LUN(ctx, naa)
	if err != nil {
		return nil, err
	}
	if d.PowerMax != nil {
		// The SRP by name, for the LUN page's pool link (one SRP on the array: the usual case).
		if l := s.arraySRPs()[d.PowerMax.Array]; len(l) == 1 {
			d.PowerMax.SRP = l[0]
		}
	}
	var serials []string
	if sr := netappSerial(d.NAA); sr != "" {
		serials = []string{sr}
	}
	s.guard("lun|"+strings.Join(serials, ""), serials).checkDelete(d)
	s.checkIO(d)
	if !s.present(t).VMware {
		// No vCenter read at all: "no VMware host uses it" proves nothing.
		d.Delete.Checked = slices.DeleteFunc(d.Delete.Checked, func(c string) bool { return strings.Contains(c, "kuparashit") })
		d.Delete.Missing = append([]string{"VMware hosts, datastores and RDMs (no vCenter configured)"}, d.Delete.Missing...)
		d.Delete.AddHold("check_first", "SANset reads no vCenter (kuparashit), so it cannot tell whether an ESXi host uses this LUN. Check first.")
	}
	if u := t.UnreadVCenters(ctx); len(u) > 0 {
		line := "Export of " + strings.Join(u, ", ") + " could not be read: hosts there may still use this LUN."
		d.Delete.Missing = append(d.Delete.Missing, "hosts and VMs of "+strings.Join(u, ", ")+" (export unreadable)")
		d.Delete.AddHold("check_first", line)
	}
	var objs []string
	if d.PowerMax != nil {
		objs = append(objs, d.PowerMax.Array)
	}
	if d.PowerFlex != nil {
		objs = append(objs, d.PowerFlex.System)
	}
	// Only where it can change the answer: a LUN already "in use" or "do not
	// delete" stays so whatever an old inventory lacks, and the line only made
	// the panel long.
	blocked := d.Delete.Verdict == "in_use" || d.Delete.Verdict == "do_not_delete" || d.Delete.Verdict == "replicated"
	if h := s.inventoryAge().text(objs...); h != "" && !blocked {
		d.Delete.Missing = append(d.Delete.Missing, "current inventory (a source is stale)")
		d.Delete.AddHold("check_first", h)
	}
	return d, nil
}

// guardReclaim copies the cached candidates and adds what the metrics say:
// replication holds (never safe), and ONTAP used space. Totals and order are
// worked out again.
func (g *delGuard) guardReclaim(items []topology.ReclaimItem) []topology.ReclaimItem {
	out := slices.Clone(items)
	for i := range out {
		it := &out[i]
		serial := netappSerial(it.Ref)
		if serial != "" {
			if l, ok := g.ontap[serial]; ok && l.Used != nil && it.AllocBytes == nil {
				it.AllocBytes = l.Used
			}
		}
		if it.Array == "" && serial == "" {
			continue
		}
		if g.repl == nil || (serial != "" && g.ontap == nil) {
			it.Safe = false
			it.Reason += " Replication not checked."
			continue
		}
		if w := g.unread(it.Array != "", it.Array, serial, it.Groups); w != "" {
			it.Safe = false
			it.Reason += " " + w + " not checked (the read failed)."
		}
		hs := g.holds(it.Array, it.Groups, serial)
		if len(hs) == 0 {
			continue
		}
		it.Safe = false
		var lead []string
		for _, h := range hs {
			lead = append(lead, h.text)
		}
		it.Reason = strings.Join(lead, " ") + " " + it.Reason
		if hs[0].verdict == "replicated" {
			it.Detail = "replicated, " + it.Detail
		}
	}
	topology.SortReclaim(out)
	return out
}

// reclaimSerials are the ONTAP serials of the candidates, sorted.
func reclaimSerials(items []topology.ReclaimItem) []string {
	var out []string
	for _, it := range items {
		if sr := netappSerial(it.Ref); sr != "" {
			out = append(out, sr)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// pflexIO reads every PowerFlex volume's busiest read or write IOPS over the
// last day, keyed "system/volume" (cached a minute). A volume mapped to no
// SDC is called safe to remove; if PowerFlex still sees I/O on it, something
// SANset does not list uses it (a mapping the read missed, a nightly job).
// fresh holds the volumes with a sample in the last 30 minutes: a volume
// with no numbers, or none lately, is not proven idle.
func (s *Server) pflexIO() (io, fresh map[string]float64, err error) {
	if s.Metrics == nil {
		return nil, nil, errMetricsOff
	}
	key := func(l map[string]string) string { return l["system"] + "/" + l["volume"] }
	io, err = s.vmMetricCache.get("pflexio:1d", func() (map[string]float64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.instant(ctx, `max by (system, volume) (max_over_time({__name__=~"sanset_powerflex_volume_(read|write)_iops"}[1d]))`, key)
	})
	if err != nil {
		return nil, nil, err
	}
	fresh, err = s.vmMetricCache.get("pflexio:30m", func() (map[string]float64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.instant(ctx, `max by (system, volume) (last_over_time({__name__=~"sanset_powerflex_volume_(read|write)_iops"}[30m]))`, key)
	})
	return io, fresh, err
}

// ioHold is the hold line for a PowerFlex volume that did I/O in the last
// day (at or over the idle floor, as in the idle check), or whose I/O is not
// known: no numbers for it, or none in the last 30 minutes (PowerFlex
// metrics down, a volume renamed). "" when it is known to be idle. Pure, for tests.
func ioHold(io, fresh map[string]float64, system, volume string) string {
	k := system + "/" + volume
	v, ok := io[k]
	switch {
	case ok && v >= idleFloor:
		return fmt.Sprintf("PowerFlex reports up to %s IOPS on it in the last day: something still uses it. Find out what first.", fmtCount(v))
	case !ok:
		return "PowerFlex reports no I/O numbers for it, so SANset cannot tell whether something still uses it. Check first."
	}
	if _, ok := fresh[k]; !ok {
		return "PowerFlex has sent no I/O numbers for it in the last 30 minutes, so SANset cannot tell whether something uses it now. Check first."
	}
	return ""
}

// naLUNIO reads each NetApp LUN's busiest IOPS in the last hour, keyed by
// naLUNKey (cached a minute). Harvest before 25.11 has no lun_total_ops:
// naOps adds read and write.
func (s *Server) naLUNIO() (map[string]float64, error) {
	if s.Metrics == nil {
		return nil, errMetricsOff
	}
	return s.vmMetricCache.get("naluio:1h", func() (map[string]float64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.instantMax(ctx, "max by ("+naLUNBy+") "+naOps(func(m string) string { return "max_over_time(" + m + "[1h])" }), naLUNKey)
	})
}

// naIOHold is the hold line for a NetApp LUN that did I/O in the last hour
// (at or over the idle floor); "" otherwise. Pure, for tests.
func naIOHold(io map[string]float64, cluster, svm, volume, lun string) string {
	if v := io[naKeyStr(cluster, svm, volume, lun)]; v >= idleFloor {
		return fmt.Sprintf("It still does %s IOPS (last hour): something uses it. Find out what first.", fmtCount(v))
	}
	return ""
}

// checkIO adds the I/O hold to a PowerFlex volume's or a NetApp LUN's
// delete check.
func (s *Server) checkIO(d *topology.LUNDetail) {
	if n := d.NetApp; n != nil && d.PowerFlex == nil {
		io, err := s.naLUNIO()
		if err != nil {
			d.Delete.Missing = append(d.Delete.Missing, "I/O on the LUN (metrics not read)")
			return
		}
		if h := naIOHold(io, n.Cluster, n.SVM, n.Volume, n.LUN); h != "" {
			d.Delete.AddHold("check_first", h)
		}
		return
	}
	if d.PowerFlex == nil {
		return
	}
	io, fresh, err := s.pflexIO()
	if err != nil {
		d.Delete.Missing = append(d.Delete.Missing, "I/O on the volume (metrics not read)")
		if d.Delete.Verdict == "safe_to_unmask" {
			d.Delete.AddHold("check_first", "SANset could not read PowerFlex I/O, so it cannot tell whether something still uses it. Check first.")
		}
		return
	}
	if h := ioHold(io, fresh, d.PowerFlex.System, d.PowerFlex.Name); h != "" {
		d.Delete.AddHold("check_first", h)
	}
}

// ioReclaim takes "safe" off PowerFlex candidates that still do I/O, or
// whose I/O could not be read. items is the caller's copy.
func ioReclaim(items []topology.ReclaimItem, io, fresh map[string]float64, ioErr error) {
	for i := range items {
		it := &items[i]
		if !it.Safe || it.Kind != "powerflex" {
			continue
		}
		switch h := ioHold(io, fresh, it.Where, it.Name); {
		case ioErr != nil:
			it.Safe = false
			it.Reason += " I/O not checked (metrics not read)."
		case h != "":
			it.Safe = false
			it.Reason = h + " " + it.Reason
			if strings.HasPrefix(h, "PowerFlex reports up to") {
				it.Detail += ", still does I/O"
			}
		}
	}
}

// smRole says whether a SnapMirror relationship holds the LUN's volume: as
// "the destination" (on the relationship's own cluster, where Harvest reads
// it) or "the source" (on the source cluster when Harvest names it; by SVM
// and volume alone when it does not, which errs on the safe side). whole: an
// SVM DR relationship (no volume named), which holds every volume of the SVM.
func smRole(it ReplItem, l naLUN) (role string, whole bool) {
	match := func(svmVol string) (bool, bool) {
		svm, v, _ := strings.Cut(svmVol, ":")
		if svm != l.SVM {
			return false, false
		}
		return v == l.Volume || v == "", v == ""
	}
	if ok, w := match(it.Object); ok && it.System == l.Cluster {
		return "the destination", w
	}
	if ok, w := match(it.Source); ok && (it.SourceCluster == "" || it.SourceCluster == l.Cluster) {
		return "the source", w
	}
	return "", false
}

// sgUnreadIn returns the first of sgs whose replication read failed on array.
func (r *replSet) sgUnreadIn(array string, sgs []string) string {
	if r == nil {
		return ""
	}
	for _, sg := range sgs {
		if r.pmUnreadSG[array+"/"+sg] {
			return sg
		}
	}
	return ""
}

// arrayReplLine is the one line on the impact page of an array taken down
// (a reboot, a window): the replication it carries. "" for other kinds.
// repl nil is "not read", said as such, never as "none". Pure, for tests.
func arrayReplLine(repl *replSet, replErr, kind, value string) string {
	switch kind {
	case "array":
	case "director", "node": // "array/director", "cluster/node": the array or cluster is the part before "/"
		if !strings.Contains(value, "/") {
			return ""
		}
		value, _, _ = strings.Cut(value, "/")
	default:
		return ""
	}
	if repl == nil {
		return "Replication: not known (" + cmp.Or(replErr, "not read") + ")."
	}
	arr := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "PowerMax "))
	var r1, r2, in int // SRDF groups with this array as R1, as R2, and groups where it is only the remote
	var sm, smSrc int  // SnapMirror destinations here, sources here
	peers := map[string]bool{}
	for _, it := range repl.Items {
		switch {
		case it.Kind == "srdf" && it.System == arr:
			if strings.Contains(strings.ToUpper(it.Role), "R2") {
				r2++
			} else {
				r1++
			}
			peers[arrayName(it.Remote)] = true
		case it.Kind == "srdf" && it.Remote == arr:
			in++
			peers[arrayName(it.System)] = true
		case it.Kind == "snapmirror" && strings.EqualFold(it.System, arr):
			sm++
		case it.Kind == "snapmirror" && it.SourceCluster != "" && strings.EqualFold(it.SourceCluster, arr):
			smSrc++
		}
	}
	if r1+r2 > 0 { // the array reports its own groups: the partner's rows are the same pairs
		in = 0
	}
	var parts []string
	if r1+r2+in > 0 {
		var ps []string
		for p := range peers {
			ps = append(ps, p)
		}
		slices.Sort(ps)
		what := fmt.Sprintf("SRDF %d storage groups (R1 %d, R2 %d)", r1+r2, r1, r2)
		if in > 0 && r1+r2 == 0 { // the array is seen only as the remote of its partner's groups
			what = fmt.Sprintf("SRDF R2 side of %d storage groups", in)
		}
		tail := ": the link stops while it is down, the remote copy falls behind"
		if kind == "director" { // only a director with RDF ports (RA/RF) carries the link
			tail = ": if this director has RDF ports their link stops, the remote copy falls behind"
		}
		if kind != "node" {
			parts = append(parts, what+" with "+strings.Join(ps, ", ")+tail)
		}
	}
	if sm+smSrc > 0 && kind != "director" {
		tail := ": transfers pause"
		if kind == "node" { // Harvest's snapmirror_* has no node: the cluster's counts, the transfers of this node's volumes
			tail = " in the cluster: those on this node pause until it is back"
		}
		parts = append(parts, fmt.Sprintf("SnapMirror %d destination and %d source volumes%s", sm, smSrc, tail))
	}
	switch {
	case len(parts) > 0:
		return "Replication: " + strings.Join(parts, "; ") + "."
	case kind == "node" && !repl.smRead, kind == "director" && !repl.srdfRead, kind != "node" && kind != "director" && (!repl.srdfRead || !repl.smRead):
		return "Replication: not known (the read failed)."
	case kind != "node" && repl.pmUnread[arr]:
		return "Replication: not known (Unisphere did not answer for this array)."
	}
	return ""
}

// nodeTakeoverLine is the one line on the impact page of an ONTAP node: a
// reboot or takeover moves its LUNs to the HA partner, it does not take them
// away. What drops is the paths through this node's LIFs (what the lanes count).
const nodeTakeoverLine = "ONTAP moves the LUNs on this node to its HA partner: paths through this node's LIFs drop and the optimized paths change; the LUNs stay served."
