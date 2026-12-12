package topology

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// ChangeVCEvent is a vCenter event a vcenter source read (docs/vcenter.md,
// "Events"): a VM reconfiguration that changed a resource setting (who set
// a disk's IOPS limit, a CPU limit, memory) or a vMotion / relocation, at
// the event's own time in vCenter. Like EMS rows, they are not found by
// comparing two builds: each build adds the saved events it has not
// recorded yet.
const ChangeVCEvent = "vcevent"

// vcEventChanges turns the saved vCenter events into change rows, leaving
// out the ones already in the history (same time, action, VM and text).
func vcEventChanges(ctx context.Context, db *sql.DB, files []*vcevents.File, cutoff, now string) ([]changeRow, error) {
	n := 0
	for _, f := range files {
		n += len(f.Events)
	}
	if n == 0 {
		return nil, nil
	}
	have := map[string]bool{}
	rows, err := db.QueryContext(ctx, "SELECT at, action, object, detail FROM changes WHERE kind = ? AND at >= ?", ChangeVCEvent, cutoff)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var at, act, obj, det string
		if err := rows.Scan(&at, &act, &obj, &det); err != nil {
			rows.Close()
			return nil, err
		}
		have[at+"\x00"+act+"\x00"+obj+"\x00"+det] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []changeRow
	for _, f := range files {
		vc := f.VC
		for _, e := range f.Events {
			at := e.At.UTC().Format(time.RFC3339)
			det := e.Text()
			k := at + "\x00" + e.Action() + "\x00" + e.VM + "\x00" + det
			if at < cutoff || at > now || have[k] || e.VM == "" {
				continue
			}
			have[k] = true
			refs := []string{"vm:" + vc + "/" + e.VM}
			for _, h := range []string{e.Host, e.FromHost} {
				if h != "" {
					refs = append(refs, "host:"+vc+"/"+h)
				}
			}
			for _, d := range []string{e.ToDS, e.FromDS} {
				if d != "" {
					refs = append(refs, "ds:"+vc+"/"+d)
				}
			}
			out = append(out, changeRow{kind: ChangeVCEvent, action: e.Action(), object: e.VM, detail: det, refs: uniqStr(refs), at: at})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at > out[j].at })
	if len(out) > changeMaxPerKind {
		out = out[:changeMaxPerKind] // the newest; the rest stay in the file for the next build
	}
	return out, nil
}

func uniqStr(s []string) []string {
	seen := map[string]bool{}
	out := s[:0]
	for _, x := range s {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
