package ontaprest

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// EMS events, read the way Harvest's EMS collector exports them: one
// ems_events series per event with value 1 while it stands; an event with a
// bookend (LUN.offline cleared by LUN.online) turns 0 when the clearing event
// comes. Only storage events are asked (the name prefixes SANset shows,
// internal/sources/ontap/ems.go), from the last read on, at most one page.

const pathEMS = "/api/support/ems/events"

// emsNames: ONTAP query on message.name (wildcards, | for or). Both cases:
// EMS names are mixed case (LUN.offline, wafl.vol.full).
var emsNames = "LUN.*|lun.*|NVMeNS.*|wafl.*|monitor.vol*|monitor.aggr*|aggr.*|raid.*|disk.*|diskshelf.*|shelf.*|callhome.dsk*|callhome.arw*|callhome.fcp*|" +
	"arw.*|fcp.*|scsitarget.*|scsiblade.*|vifmgr.*|lif.*|netif.*|snapmirror*|smc.snapmir*|sms.*|nvmf.*|nvme*|vol.*|volume.*"

// bookends: event -> the event that clears it (Harvest's ems.yaml resolve_when_ems).
var bookends = map[string]string{
	"LUN.offline": "LUN.online", "NVMeNS.offline": "NVMeNS.online", "sms.status.out.of.sync": "sms.status.in.sync",
	"smc.snapmir.init.fail": "sms.status.in.sync", "wafl.vvol.offline": "wafl.vvol.online", "wafl.vvol.restrict": "wafl.vvol.online",
}

// emsHold: how long an event without a bookend stays at 1; emsResolveAfter
// how long one with a bookend waits for it (Harvest: resolve_after 672h).
const (
	emsHold         = time.Hour
	emsResolveAfter = 28 * 24 * time.Hour
	emsFirstLook    = time.Hour
)

// paramLabel maps EMS parameter names to the labels SANset reads.
var paramLabel = map[string]string{
	"vserver_name": "svm", "vserverName": "svm", "vserver": "svm", "svm": "svm", "svm_name": "svm",
	"volume_name": "volume", "volumeName": "volume", "vol": "volume", "volume": "volume", "volname": "volume",
	"lun_path": "lun_path", "lunPath": "lun_path", "path": "lun_path", "object_path": "lun_path",
	"aggr": "aggr", "aggr_name": "aggr", "aggregate": "aggr", "aggregate_name": "aggr",
	"port": "port", "portName": "port", "port_name": "port", "adapter": "port", "lif": "port", "lif_name": "port", "lifName": "port",
	"object_type": "object_type", "op": "op", "relationship_id": "relationship_id", "dstpath": "dst_path", "srcpath": "src_path",
	"disk": "disk", "diskName": "disk", "shelf": "shelf", "nsPath": "lun_path", "namespace_path": "lun_path",
}

type emsRec struct {
	Time    string `json:"time"`
	Node    named  `json:"node"`
	Message struct {
		Name     string `json:"name"`
		Severity string `json:"severity"`
	} `json:"message"`
	Parameters []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"parameters"`
}

type emsEvent struct {
	labels  []string // name, value pairs
	object  string   // the object key a bookend matches
	at      time.Time
	cleared time.Time
	bookend string
}

type emsState struct {
	from   time.Time
	active map[string]*emsEvent
}

func (ev *emsEvent) key(name string) string { return name + "|" + ev.object }

// readEMS reads the events since the last read and updates the state.
func (c *Client) readEMS(ctx context.Context, st *emsState, now time.Time) error {
	if st.active == nil {
		st.active = map[string]*emsEvent{}
	}
	from := st.from
	if from.IsZero() {
		from = now.Add(-emsFirstLook)
	}
	q := url.Values{}
	q.Set("time", ">"+from.UTC().Format(time.RFC3339))
	q.Set("message.name", emsNames)
	q.Set("order_by", "time asc")
	recs, _, at, err := list[emsRec](ctx, c, pathEMS, []string{"time", "message.name", "message.severity", "node.name", "parameters"}, nil, q)
	if err != nil {
		return err
	}
	newest := from
	for _, r := range recs {
		t, err := time.Parse(time.RFC3339, r.Time)
		if err != nil {
			continue
		}
		if t.After(newest) {
			newest = t
		}
		ev := &emsEvent{at: t}
		ev.labels = []string{"message", r.Message.Name, "severity", strings.ToLower(r.Message.Severity), "node", r.Node.Name}
		var obj []string
		seen := map[string]bool{}
		for _, p := range r.Parameters {
			l, ok := paramLabel[p.Name]
			if !ok || seen[l] || p.Value == "" {
				continue
			}
			seen[l] = true
			ev.labels = append(ev.labels, l, p.Value)
			if l != "op" {
				obj = append(obj, l+"="+p.Value)
			}
		}
		sort.Strings(obj)
		ev.object = strings.Join(obj, ",")
		name := r.Message.Name
		// A clearing event closes the events it is the bookend of.
		cleared := false
		for raise, clear := range bookends {
			if clear != name {
				continue
			}
			if old, ok := st.active[(&emsEvent{object: ev.object}).key(raise)]; ok && old.cleared.IsZero() {
				old.cleared = t
				cleared = true
			}
		}
		if cleared {
			continue
		}
		if b, ok := bookends[name]; ok {
			ev.bookend = b
		}
		st.active[ev.key(name)] = ev
	}
	if !at.IsZero() && at.Before(newest) {
		newest = at
	}
	st.from = newest
	return nil
}

// emsSamples: 1 for standing events, 0 once for cleared ones (then dropped).
func emsSamples(st *emsState, cluster, dc, instance string, now time.Time) []metrics.Sample {
	e := &emitter{cluster: cluster, dc: dc, instance: instance, at: now}
	for _, k := range sortedKeys(st.active) {
		ev := st.active[k]
		switch {
		case !ev.cleared.IsZero():
			e.add("ems_events", 0, ev.labels...)
			delete(st.active, k)
		case ev.bookend == "" && now.Sub(ev.at) > emsHold, ev.bookend != "" && now.Sub(ev.at) > emsResolveAfter:
			delete(st.active, k)
		default:
			e.add("ems_events", 1, ev.labels...)
		}
	}
	return e.out
}
