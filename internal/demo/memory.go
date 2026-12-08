package demo

import (
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/memory"
)

// demoFixes are what engineers wrote, by the incident's main cause.
var demoFixes = []struct {
	cause, fix, cause2, ticket string
}{
	{"rc:director", "Rebalanced the busiest initiators across the director ports (port group change by the PowerMax team).", "Backup proxies zoned to one director pair", "CHG-%d"},
	{"alert:PowerMaxFEDirectorBusy", "Rebalanced the busiest initiators across the director ports (port group change by the PowerMax team).", "Backup proxies zoned to one director pair", "CHG-%d"},
	{"rc:pool", "Let the rebuild finish; set rebuild/rebalance I/O priority to limit concurrency 2 during business hours.", "SDS disk failure, rebuild at full speed", "INC%d"},
	{"alert:PowerFlexRebuild", "Let the rebuild finish; set rebuild/rebalance I/O priority to limit concurrency 2 during business hours.", "SDS disk failure, rebuild at full speed", "INC%d"},
	{"alert:EsxiHBAErrors", "Replaced the SFP on the host's MDS port and reset the port counters.", "Bad optic on the switch side", "INC%d"},
	{"rc:host", "Raised the HBA queue depth to 64 and moved two busy VMs to another host.", "Queue full on the host", "INC%d"},
	{"rc:fabric:slow-drain", "Found the slow-drain host, replaced its HBA firmware; port-monitor policy now flaps it out.", "Slow-drain device on the edge", "CHG-%d"},
}

func fixFor(sig memory.Signature) (string, string, string, bool) {
	for _, f := range demoFixes {
		if slices.Contains(sig.Causes, f.cause) {
			return f.fix, f.cause2, f.ticket, true
		}
	}
	return "", "", "", false
}

// MemoryHistory is the demo's incident memory, made up around the
// incidents the demo has now: for each (open or closed), two or three
// past incidents with the same structure that engineers closed out with
// the same fix, so "Seen before" and a runbook draft show; the recent
// closed incidents closed out too; and a few notes on their objects.
func MemoryHistory(st *incidents.State, now time.Time) ([]memory.Record, []memory.Note) {
	var recs []memory.Record
	var notes []memory.Note
	people := []string{"dana.l", "gilad.p", "yossi.k"}
	done := map[string]bool{}
	for i, in := range st.Incidents {
		base := memory.FromIncident(in, time.Local)
		fix, cause, ticket, ok := fixFor(base.Sig)
		if !ok || done[base.Sig.Key()] {
			continue
		}
		done[base.Sig.Key()] = true
		h := fnv.New32a()
		h.Write([]byte(in.ID))
		n := int(h.Sum32()%1000) + 4000
		// Past ones: 12, 26 and 41 days ago, same structure, closed out.
		for k, days := range []int{12, 26, 41}[:2+i%2] {
			r := base
			r.Start = in.Start.AddDate(0, 0, -days).Add(time.Duration(k*37) * time.Minute)
			r.Minutes = base.Minutes + 15*k
			r.End = r.Start.Add(time.Duration(r.Minutes) * time.Minute)
			r.ID = fmt.Sprintf("INC-%s-%04x", r.Start.UTC().Format("20060102-1504"), (n+k)&0xffff)
			r.Confirmed, r.Cause, r.Fix = memory.ConfirmYes, cause, fix
			if k == 1 {
				r.Fix = strings.Replace(fix, "Rebalanced", "Rebalanced again:", 1)
			}
			r.Links = []string{fmt.Sprintf(ticket, n+k)}
			r.ClosedBy, r.ClosedAt = people[k%len(people)], r.End.Add(3*time.Hour)
			r.Created, r.CreatedBy, r.Updated = r.End, "sanset", r.ClosedAt
			recs = append(recs, r)
		}
		// The demo's own closed incident: closed out the same way.
		if !in.Open() {
			r := base
			r.Confirmed, r.Cause, r.Fix = memory.ConfirmYes, cause, fix
			r.Links = []string{fmt.Sprintf(ticket, n+9)}
			r.ClosedBy, r.ClosedAt = people[2], now.Add(-time.Hour)
			r.Created, r.CreatedBy, r.Updated = now.Add(-2*time.Hour), "sanset", now.Add(-time.Hour)
			recs = append(recs, r)
		}
		// A note on its element.
		obj := in.Element
		if memory.ValidObject(obj) {
			notes = append(notes, memory.Note{ID: fmt.Sprintf("N-demo%02d", len(notes)), Object: obj, By: people[len(notes)%len(people)],
				At: now.AddDate(0, 0, -(3 + len(notes)*5)), Text: noteText(obj)})
		}
	}
	return recs, notes
}

func noteText(obj string) string {
	switch incidents.Kind(obj) {
	case "array", "director":
		return "Nightly backups (22:00-02:00) run through FA-1D/FA-2D: busy directors at night are expected. Daytime is not. Owner: PowerMax team, #storage-pmax."
	case "pfpool", "pfsystem":
		return "Pool sits on the 2019 SSD batch; expect more disk failures. Rebuild priority is set lower in business hours (CHG-4410)."
	case "host":
		return "This host's HBA firmware is behind the cluster's; upgrade is planned with the next ESXi patch window."
	case "switch", "port":
		return "Edge switch for the backup VLAN hosts; slow-drain hosts usually show up here first."
	}
	return "Known noisy object: check the ticket history before escalating."
}
