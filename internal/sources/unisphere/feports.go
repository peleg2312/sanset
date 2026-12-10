package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Front-end ports on a real Unisphere (site bug 2026-12-09: "powermax not
// show frontend ports"). The enhanced /systems/{id}/ports answer is not
// published per release: a port may carry its id as "id" ("FA-1D:4") or as
// director_id + port_id, or inside a symmetrixPortKey; its WWPN as identifier,
// wwn, port_wwn, wwpn, wwn_port_name ... or an FC-NVMe address
// ("nn-0x...:pn-0x..."); the list may sit under any key, next to nulls. A
// Unisphere without the object (404) or with no WWPN in it is read once an
// hour through the classic API: one list call, then one call per front-end
// port, at most MaxPortCalls per array per hour, cached (a WWPN never changes).

// MaxPortCalls caps the classic per-port reads per array per hour.
const MaxPortCalls = 256

// portCacheTTL: a cached classic port is read again after this long.
const portCacheTTL = 24 * time.Hour

// portCache keeps classic port details between hours (array -> port id).
type portCache struct {
	mu sync.Mutex
	m  map[string]map[string]cachedPort
}

type cachedPort struct {
	at   time.Time
	wwpn string // "" when the port has no WWPN (iSCSI, NVMe/TCP)
}

// FEPorts reads an array's front-end ports with their WWPNs: the enhanced
// list first, the classic API when that has none. info says, for the probe
// and the logs, where they came from, e.g. "64 front-end ports from
// /systems/{id}/ports (keys seen: director_id,identifier,port_id,type)".
func (c *Client) FEPorts(ctx context.Context, apiVersion, array string) ([]Port, string, error) {
	ps, info, err := c.portsEnhanced(ctx, array)
	if len(ps) > 0 {
		c.setPortInfo(array, info)
		return ps, info, nil
	}
	why := info
	if err != nil {
		why = "/systems/" + array + "/ports: " + err.Error()
	}
	if apiVersion == "" {
		c.setPortInfo(array, why)
		return nil, why, err
	}
	cps, cinfo, cerr := c.portsClassic(ctx, apiVersion, array, MaxPortCalls)
	info = why + "; then " + cinfo
	c.setPortInfo(array, info)
	if len(cps) > 0 {
		slog.Warn("unisphere ports: enhanced list gave none, read through the classic API", "source", c.src.Name, "array", array, "info", info)
		return cps, info, nil
	}
	sources.Problem(config.TypeUnisphere, c.src.Name, "fe_ports_none", "array "+array+": "+info)
	if cerr != nil {
		return nil, info, errors.Join(err, cerr)
	}
	return nil, info, err
}

// PortInfo is the info of the last FEPorts read of an array ("" before one).
func (c *Client) PortInfo(array string) string {
	if v, ok := c.portInfo.Load(array); ok {
		return v.(string)
	}
	return ""
}

func (c *Client) setPortInfo(array, info string) { c.portInfo.Store(array, info) }

func (c *Client) portsEnhanced(ctx context.Context, array string) ([]Port, string, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/ports"
	var raw json.RawMessage
	err := c.getList(ctx, base+"?"+url.Values{"select": {strings.Join(portFields, ",")}}.Encode(), &raw)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		raw = nil
		err = c.getList(ctx, base, &raw)
	}
	if err != nil {
		return nil, "", err
	}
	ps, st := parsePortsStat(raw)
	from := "/systems/" + array + "/ports"
	if len(ps) == 0 && st.Items > 0 {
		// The select may have named attributes this release leaves empty
		// while the WWPN sits under another name: ask once for everything.
		var all json.RawMessage
		if err := c.getList(ctx, base, &all); err == nil {
			if ps2, st2 := parsePortsStat(all); len(ps2) > 0 || len(st2.Keys) > len(st.Keys) {
				return ps2, st2.String(from + " (no select)"), nil
			}
		}
	}
	return ps, st.String(from), nil
}

// portsClassic lists the ports (GET .../sloprovisioning/symmetrix/{id}/port)
// and reads the front-end ones one by one
// (GET .../system/symmetrix/{id}/director/{dir}/port/{port}, the 10.x path;
// on 404 the 9.x .../sloprovisioning/symmetrix/{id}/director/{dir}/port/{port}),
// at most maxCalls this hour; the rest come from the cache.
func (c *Client) portsClassic(ctx context.Context, apiVersion, array string, maxCalls int) ([]Port, string, error) {
	base := "/univmax/restapi/" + url.PathEscape(apiVersion) + "/sloprovisioning/symmetrix/" + url.PathEscape(array)
	var raw json.RawMessage
	if err := c.http.GetJSON(ctx, base+"/port", &raw); err != nil {
		return nil, "classic " + base + "/port: " + err.Error(), err
	}
	keys := classicPortKeys(raw)
	c.ports.mu.Lock()
	if c.ports.m == nil {
		c.ports.m = map[string]map[string]cachedPort{}
	}
	cc := c.ports.m[array]
	if cc == nil {
		cc = map[string]cachedPort{}
		c.ports.m[array] = cc
	}
	c.ports.mu.Unlock()
	// Not yet read first, then the oldest.
	var fe []string
	skipped := 0
	for _, k := range keys {
		if !frontEndDirector(k) {
			skipped++
			continue
		}
		fe = append(fe, k)
	}
	c.ports.mu.Lock()
	sort.SliceStable(fe, func(i, j int) bool { return cc[fe[i]].at.Before(cc[fe[j]].at) })
	c.ports.mu.Unlock()
	sysBase := "/univmax/restapi/" + url.PathEscape(apiVersion) + "/system/symmetrix/" + url.PathEscape(array)
	sysOK := false
	calls, failed := 0, 0
	var firstErr error
	now := time.Now()
	for _, k := range fe {
		c.ports.mu.Lock()
		o, ok := cc[k]
		c.ports.mu.Unlock()
		if ok && now.Sub(o.at) < portCacheTTL || calls >= maxCalls {
			continue
		}
		dir, port, _ := strings.Cut(k, ":")
		calls++
		var d json.RawMessage
		// Unisphere 10.x has the port details only under /system (PyU4V
		// 10.5 get_director_port; site 2026-12-10: every OR port without a
		// WWPN); 9.x also under sloprovisioning.
		sysPath := sysBase + "/director/" + url.PathEscape(dir) + "/port/" + url.PathEscape(port)
		err := c.http.GetJSON(ctx, sysPath, &d)
		var se *httpx.StatusError
		if err == nil && !sysOK {
			sysOK = true
		}
		if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusBadRequest) {
			d = nil
			err = c.http.GetJSON(ctx, base+"/director/"+url.PathEscape(dir)+"/port/"+url.PathEscape(port), &d)
		}
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		w := ""
		if obj := detailObj(d); obj != nil {
			_, w = portOf(obj)
		}
		c.ports.mu.Lock()
		cc[k] = cachedPort{at: now, wwpn: w}
		c.ports.mu.Unlock()
	}
	var out []Port
	noWWPN := 0
	c.ports.mu.Lock()
	keep := map[string]bool{}
	for _, k := range fe {
		keep[k] = true
		o, ok := cc[k]
		switch {
		case ok && o.wwpn != "":
			out = append(out, Port{ID: k, WWPN: o.wwpn})
		case ok:
			noWWPN++
		}
	}
	for k := range cc {
		if !keep[k] {
			delete(cc, k)
		}
	}
	c.ports.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	detail := "sloprovisioning"
	if sysOK {
		detail = "system"
	}
	info := fmt.Sprintf("%d front-end ports from classic %s/port + %s/director/{dir}/port/{port} (%d listed, %d not front-end, %d read this hour, %d without a WWPN, %d failed)",
		len(out), base, detail, len(keys), skipped, calls, noWWPN, failed)
	if len(out) == 0 && firstErr != nil {
		return nil, info + ": " + firstErr.Error(), firstErr
	}
	return out, info, nil
}

// classicPortKeys reads {"symmetrixPortKey":[{"directorId":"FA-1D","portId":"4"}]}
// (or any list of port keys or "FA-1D:4" strings) as "FA-1D:4".
func classicPortKeys(raw json.RawMessage) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	list := longestList(v, 0)
	seen := map[string]bool{}
	var out []string
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			if inner, ok := m["symmetrixPortKey"].(map[string]any); ok {
				x = inner
			}
		}
		if k := portKey(x); strings.Contains(k, ":") && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// frontEndDirector: the port's director emulation can face hosts over FC.
// FA (FC), FN (FC-NVMe), OR (PowerMax 2500/8500 open systems) and unknown
// emulations are read; back end, SRDF, iSCSI/NVMe-TCP (SE), FICON,
// management and eNAS ones are not.
func frontEndDirector(id string) bool {
	em, _, ok := strings.Cut(strings.ToUpper(id), "-")
	if !ok {
		return true
	}
	switch em {
	case "DF", "DX", "DS", "DN", "DI", "RF", "RE", "RX", "SE", "EF", "ED", "EM", "IM", "NE", "ND":
		return false
	}
	return true
}

// longestList finds the longest list in an answer: the answer itself, a field
// of it, or nested (resultList.result). Nulls, counts and empty warnings
// lists next to it do not hide it.
func longestList(v any, depth int) []any {
	switch t := v.(type) {
	case []any:
		return t
	case map[string]any:
		if depth > 3 {
			return nil
		}
		var best []any
		ks := make([]string, 0, len(t))
		for k := range t {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			if l := longestList(t[k], depth+1); len(l) > len(best) {
				best = l
			}
		}
		return best
	}
	return nil
}

// portStat is what a port answer held, for the probe line.
type portStat struct {
	Items, NoID, NoWWPN, Ports int
	Keys                       []string // keys of the first item
	Sample                     string
}

func (s portStat) String(from string) string {
	out := fmt.Sprintf("%d front-end ports from %s", s.Ports, from)
	var extra []string
	if s.Items != s.Ports {
		extra = append(extra, fmt.Sprintf("%d items", s.Items))
	}
	if s.NoWWPN > 0 {
		extra = append(extra, fmt.Sprintf("%d without a WWPN (iSCSI, NVMe/TCP, back end)", s.NoWWPN))
	}
	if s.NoID > 0 {
		extra = append(extra, fmt.Sprintf("%d without a port id", s.NoID))
	}
	extra = append(extra, "keys seen: "+strings.Join(s.Keys, ","))
	if s.Sample != "" {
		extra = append(extra, "sample "+s.Sample)
	}
	return out + " (" + strings.Join(extra, "; ") + ")"
}

func parsePortsStat(raw json.RawMessage) ([]Port, portStat) {
	var st portStat
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, st
	}
	list := longestList(v, 0)
	seen := map[string]bool{}
	var out []Port
	for i, x := range list {
		it, ok := x.(map[string]any)
		if !ok {
			continue
		}
		st.Items++
		if i == 0 {
			for k := range it {
				st.Keys = append(st.Keys, k)
			}
			sort.Strings(st.Keys)
		}
		id, w := portOf(it)
		switch {
		case id == "":
			st.NoID++
		case w == "":
			st.NoWWPN++
		case !seen[id+"\x00"+w]:
			seen[id+"\x00"+w] = true
			out = append(out, Port{ID: id, WWPN: w})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	st.Ports = len(out)
	if len(out) > 0 {
		st.Sample = out[0].ID + " " + out[0].WWPN
	}
	return out, st
}

// portOf reads one port item's id ("FA-1D:4") and WWPN ("" when none).
// The item may wrap the port ({"symmetrixPort": {...}}).
func portOf(it map[string]any) (id, wwpn string) {
	if len(it) == 1 {
		for _, v := range it {
			if m, ok := v.(map[string]any); ok {
				it = m
			}
		}
	}
	id = portIDOf(it)
	return id, portWWPNOf(it)
}

func portIDOf(it map[string]any) string {
	norm := func(s string) string { return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), " ", "")) }
	dir := strOf(pick(it, "director_id", "directorId", "director"))
	port := numStr(pick(it, "port_id", "portId", "port_number", "port_no"))
	if s := strOf(pick(it, "id", "port_key", "name")); strings.Contains(s, ":") {
		if dir != "" && !strings.Contains(s, "-") && strings.HasSuffix(strings.ToUpper(dir), strings.ToUpper(strings.SplitN(s, ":", 2)[0])) {
			return norm(dir + ":" + strings.SplitN(s, ":", 2)[1]) // "1D:4" with director FA-1D
		}
		return norm(s)
	}
	if dir != "" && port != "" {
		if strings.Contains(port, ":") {
			return norm(port)
		}
		return norm(dir + ":" + port)
	}
	if k, ok := pick(it, "symmetrixPortKey", "symmetrix_port_key", "port_key").(map[string]any); ok {
		return portKey(k)
	}
	return ""
}

// numStr reads "4", 4 or 4.0 as "4".
func numStr(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case json.Number:
		return t.String()
	}
	return ""
}

// portWWNKeys are the attributes a port's WWPN may be under, best first.
var portWWNKeys = []string{"identifier", "wwpn", "port_wwn", "port_wwpn", "wwn", "wwn_port_name", "port_wwn_name", "wwpn_address", "port_name", "address"}

func portWWPNOf(it map[string]any) string {
	for _, k := range portWWNKeys {
		if w := wwpnValue(strOf(it[k])); w != "" {
			return w
		}
	}
	// Any other *wwn*/*wwpn* attribute, not the node name.
	var ks []string
	for k := range it {
		l := strings.ToLower(k)
		if (strings.Contains(l, "wwn") || strings.Contains(l, "wwpn")) && !strings.Contains(l, "node") && !strings.Contains(l, "wwnn") {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	for _, k := range ks {
		if w := wwpnValue(strOf(it[k])); w != "" {
			return w
		}
	}
	return ""
}

// wwpnValue reads a WWPN in any common form: colons or not, 0x, naa.,
// FC-NVMe "nn-0x...:pn-0x...". "" when it is not one (an IQN, an NQN, an IP).
func wwpnValue(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	l := strings.ToLower(s)
	if i := strings.Index(l, "pn-"); i >= 0 {
		l = l[i+3:]
	}
	l = strings.TrimPrefix(l, "naa.")
	if w := kuparashit.NormWWPN(l); isWWPN(w) {
		return w
	}
	return ""
}
