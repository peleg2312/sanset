package topology

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// emsChanges turns the saved ONTAP EMS events (docs/ems.md) into change
// rows at the events' own times: one row when an event was raised, one
// when its bookend cleared it. Rows already in the copied history (same
// time, action, object and event name) are skipped, so each build adds only
// what is new; events after the build's time wait for a later build. An event first read as already active (Before) has no true
// raise time: only its clear is recorded. At most changeMaxPerKind rows a
// build, newest first.
func emsChanges(ctx context.Context, db *sql.DB, es []ontap.Event, cutoff, now string) ([]changeRow, error) {
	if len(es) == 0 {
		return nil, nil
	}
	have := map[string]bool{}
	rows, err := db.QueryContext(ctx, "SELECT at, action, object, detail FROM changes WHERE kind = ? AND at >= ?", ChangeEMS, cutoff)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var at, act, obj, det string
		if err := rows.Scan(&at, &act, &obj, &det); err != nil {
			rows.Close()
			return nil, err
		}
		name, _, _ := strings.Cut(det, " ")
		have[at+"\x00"+act+"\x00"+obj+"\x00"+name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []changeRow
	add := func(at time.Time, act string, e ontap.Event, det string) {
		s := at.UTC().Format(time.RFC3339)
		if s < cutoff || s > now || have[s+"\x00"+act+"\x00"+e.Object()+"\x00"+e.Name] {
			return
		}
		have[s+"\x00"+act+"\x00"+e.Object()+"\x00"+e.Name] = true
		refs := make([]string, 0, len(e.NAAs)+1)
		for _, n := range e.NAAs {
			refs = append(refs, "lun:"+n)
		}
		refs = append(refs, "ontap:"+e.Cluster)
		out = append(out, changeRow{kind: ChangeEMS, action: act, object: e.Object(), detail: det, refs: refs, at: s})
	}
	for _, e := range es {
		sev := ""
		if e.Severity != "" {
			sev = ", " + e.Severity
		}
		if !e.Before {
			add(e.At, "raised", e, fmt.Sprintf("%s on %s%s", e.Name, e.Object(), sev))
		}
		if !e.Cleared.IsZero() {
			d := e.Text()
			if e.Before {
				d = fmt.Sprintf("%s on %s cleared (raised before SANset read it)", e.Name, e.Object())
			}
			add(e.Cleared, "cleared", e, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at > out[j].at })
	if len(out) > changeMaxPerKind {
		out = out[:changeMaxPerKind]
	}
	return out, nil
}
