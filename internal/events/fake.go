package events

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// FakeLogsQL serves VictoriaLogs' query API (/select/logsql/query, JSON
// lines) over a Store, for sansim and sanset-demo. It understands the two
// queries SANset sends: a stats query (Templates) and the events filter.
type FakeLogsQL struct{ Store Store }

func (f *FakeLogsQL) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/select/logsql/query") {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := r.Form.Get("query")
	end, err := parseTime(r.Form.Get("end"), time.Now())
	if err != nil {
		http.Error(w, "end: "+err.Error(), http.StatusBadRequest)
		return
	}
	start, err := parseTime(r.Form.Get("start"), end.Add(-24*time.Hour))
	if err != nil {
		http.Error(w, "start: "+err.Error(), http.StatusBadRequest)
		return
	}
	limit, _ := strconv.Atoi(r.Form.Get("limit"))
	if limit <= 0 {
		limit = 1000
	}
	var lines []Line
	if strings.Contains(q, "| stats ") {
		lines, err = f.Store.Templates(r.Context(), start, end, limit)
	} else {
		lines, err = f.Store.Events(r.Context(), start, end, limit)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/stream+json")
	enc := json.NewEncoder(w)
	for _, l := range lines {
		row := map[string]string{"_msg": l.Msg, "hostname": l.Host, "app_name": l.App}
		if l.Src != "" {
			row["sanset_src"] = l.Src
		}
		if l.Hits > 0 {
			row["hits"], row["sample"] = strconv.Itoa(l.Hits), l.Sample
			delete(row, "hostname")
		} else {
			row["_time"] = l.Time.UTC().Format(time.RFC3339Nano)
		}
		enc.Encode(row)
	}
}

func parseTime(v string, def time.Time) (time.Time, error) {
	if v == "" {
		return def, nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Unix(n, 0), nil
	}
	return time.Parse(time.RFC3339, v)
}

// RFC3164 is a line as an ESXi host or switch sends it over syslog
// (<PRI>Mmm dd hh:mm:ss host app: msg), facility local0, severity by kind.
func RFC3164(l Line) []byte {
	sev := 6
	if e, ok := Parse(l); ok {
		sev = 4
		if e.Kind == KAPD || e.Kind == KPDL || e.Kind == KPathDead {
			sev = 3
		}
	}
	app := l.App
	if app == "" {
		app = "-"
	}
	return []byte("<" + strconv.Itoa(16*8+sev) + ">" + l.Time.UTC().Format(time.Stamp) + " " + l.Host + " " + app + ": " + l.Msg)
}
