package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Masking is what decides which array ports serve a device to a host: the
// masking views (storage group + port group + initiator group), the front-end
// ports of each port group and the WWPNs of each initiator group (hosts and
// host groups, flattened). A host zoned to four array ports reaches a device
// only over the ports of its masking view's port group.
type Masking struct {
	Views      []MaskingView    `json:"views,omitempty"`
	PortGroups []PortGroup      `json:"port_groups,omitempty"`
	Initiators []InitiatorGroup `json:"initiator_groups,omitempty"`
}

// MaskingView ties a storage group to a port group and an initiator group
// (a host or a host group).
type MaskingView struct {
	ID string `json:"id"`
	SG string `json:"sg"`
	PG string `json:"pg"`
	IG string `json:"ig,omitempty"`
}

// PortGroup is the front-end ports ("FA-1D:4") of one port group.
type PortGroup struct {
	ID    string   `json:"id"`
	Ports []string `json:"ports"`
}

// InitiatorGroup is a host or host group with its initiator WWPNs.
type InitiatorGroup struct {
	ID    string   `json:"id"`
	WWPNs []string `json:"wwpns"`
}

// MaxMaskingCalls caps the classic-API fallback per array per hour (one call
// per masking view, port group, host and host group). Details are cached and
// the oldest refreshed first, so a large array is fully read over a few hours.
const MaxMaskingCalls = 400

// maskCache keeps classic-API details between hours (array -> kind/id).
type maskCache map[string]map[string]cachedObj

type cachedObj struct {
	at  time.Time
	obj map[string]any
}

// Masking reads one array's masking views, port groups and initiator groups.
// Enhanced API first (four list calls with select, hourly):
//
//	GET /univmax/rest/v1/systems/{id}/masking-views?select=id,storage_group_id,port_group_id,host_id,host_group_id
//	GET /univmax/rest/v1/systems/{id}/port-groups?select=id,ports
//	GET /univmax/rest/v1/systems/{id}/hosts?select=id,initiators
//	GET /univmax/rest/v1/systems/{id}/host-groups?select=id,hosts
//
// A refused select (400) is asked once more without it, and fields are
// picked by name. A Unisphere without these objects (404) is read through
// the classic sloprovisioning API instead, at most MaxMaskingCalls a hour.
func (c *Client) Masking(ctx context.Context, apiVersion, array string, cache maskCache) (Masking, error) {
	key := c.src.Name + "|" + array + "|masking-enhanced-missing"
	if !c.learn.has(key) {
		m, err := c.maskingEnhanced(ctx, array)
		if err == nil {
			c.classicMasking.Store(false)
			return m, nil
		}
		// 404, 405, 501, 303 and a page: not on this version, classic for an
		// hour. A 400 or a 500 on the lists is tried classic once, not learned.
		_, bad := isBadRequest(err)
		var se *httpx.StatusError
		fiveHundred := errors.As(err, &se) && se.Code == http.StatusInternalServerError
		switch {
		case isMissingPath(err):
			c.learn.set(key, nil)
			c.classicMasking.Store(true)
		case !bad && !fiveHundred:
			return m, err
		}
	}
	return c.maskingClassic(ctx, apiVersion, array, cache, MaxMaskingCalls)
}

func (c *Client) enhancedList(ctx context.Context, array, object string, fields []string) ([]map[string]any, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/" + object
	var raw json.RawMessage
	// The select is optional (fields are picked by name): a refused one is
	// asked again without the refused fields, remembered for an hour.
	_, err := c.selectList(ctx, base, c.src.Name+"|"+array+"|"+object, fields[:1], fields[1:], &raw)
	if _, bad := isBadRequest(err); bad {
		raw = nil
		err = c.getList(ctx, base, &raw)
	}
	if err != nil {
		return nil, err
	}
	return listItems(raw)
}

func (c *Client) maskingEnhanced(ctx context.Context, array string) (Masking, error) {
	var m Masking
	mvs, err := c.enhancedList(ctx, array, "masking-views", []string{"id", "storage_group_id", "port_group_id", "host_id", "host_group_id"})
	if err != nil {
		return m, err
	}
	for _, it := range mvs {
		if v, ok := parseView(it); ok {
			m.Views = append(m.Views, v)
		}
	}
	pgs, err := c.enhancedList(ctx, array, "port-groups", []string{"id", "ports"})
	if err != nil {
		return m, err
	}
	for _, it := range pgs {
		if pg, ok := parsePortGroup(it); ok {
			m.PortGroups = append(m.PortGroups, pg)
		}
	}
	// Initiators are best effort: without them a view counts for every host
	// that sees the device (the union of its port groups).
	hosts, err := c.enhancedList(ctx, array, "hosts", []string{"id", "initiators"})
	if err != nil {
		m.sort()
		return m, nil
	}
	byHost := map[string][]string{}
	for _, it := range hosts {
		if ig, ok := parseHost(it); ok {
			m.Initiators = append(m.Initiators, ig)
			byHost[ig.ID] = ig.WWPNs
		}
	}
	if hgs, err := c.enhancedList(ctx, array, "host-groups", []string{"id", "hosts"}); err == nil {
		for _, it := range hgs {
			if ig, ok := parseHostGroup(it, byHost); ok {
				m.Initiators = append(m.Initiators, ig)
			}
		}
	}
	// Keep only the groups a view names (a host inside a host group is
	// already flattened into it).
	used := map[string]bool{}
	for _, v := range m.Views {
		used[v.IG] = true
	}
	m.Initiators = slices.DeleteFunc(m.Initiators, func(ig InitiatorGroup) bool { return !used[ig.ID] })
	m.sort()
	return m, nil
}

// maskingClassic reads the same through /sloprovisioning (list + one GET per
// object). Objects not read this hour come from the cache.
func (c *Client) maskingClassic(ctx context.Context, apiVersion, array string, cache maskCache, maxCalls int) (Masking, error) {
	base := "/univmax/restapi/" + url.PathEscape(apiVersion) + "/sloprovisioning/symmetrix/" + url.PathEscape(array)
	var ids map[string]json.RawMessage
	if err := c.http.GetJSON(ctx, base+"/maskingview", &ids); err != nil {
		return Masking{}, err
	}
	mvIDs := stringList(ids, "maskingViewId")
	if cache[array] == nil {
		cache[array] = map[string]cachedObj{}
	}
	cc := cache[array]
	calls := 0
	var firstErr error
	get := func(kind, path, id string, fresh bool) map[string]any {
		key := kind + "/" + id
		o, ok := cc[key]
		if ok && !fresh || calls >= maxCalls {
			if len(o.obj) == 0 { // never read, or not this kind (a 404 is cached as empty)
				return nil
			}
			return o.obj
		}
		calls++
		var raw json.RawMessage
		if err := c.http.GetJSON(ctx, base+"/"+path+"/"+url.PathEscape(id), &raw); err != nil {
			if isMissingPath(err) { // a host id is no host group: 404, or 303 on some releases
				cc[key] = cachedObj{at: time.Now(), obj: map[string]any{}}
				return nil
			}
			if firstErr == nil {
				firstErr = err
			}
			if len(o.obj) == 0 {
				return nil
			}
			return o.obj
		}
		obj := detailObj(raw)
		cc[key] = cachedObj{at: time.Now(), obj: obj}
		return obj
	}
	// Missing views first, then the oldest refreshed.
	sort.SliceStable(mvIDs, func(i, j int) bool { return cc["mv/"+mvIDs[i]].at.Before(cc["mv/"+mvIDs[j]].at) })
	var m Masking
	pgSeen, igSeen := map[string]bool{}, map[string]bool{}
	byHost := map[string][]string{}
	keep := map[string]bool{}
	for _, id := range mvIDs {
		keep["mv/"+id] = true
		o := get("mv", "maskingview", id, true)
		if o == nil {
			continue
		}
		v, ok := parseView(o)
		if !ok {
			continue
		}
		if v.ID == "" {
			v.ID = id
		}
		m.Views = append(m.Views, v)
		if !pgSeen[v.PG] {
			pgSeen[v.PG] = true
			keep["pg/"+v.PG] = true
			if p := get("pg", "portgroup", v.PG, false); p != nil {
				if pg, ok := parsePortGroup(p); ok {
					pg.ID = v.PG
					m.PortGroups = append(m.PortGroups, pg)
				}
			}
		}
		if v.IG != "" && !igSeen[v.IG] {
			igSeen[v.IG] = true
			// A view names a host or a host group; the classic API keeps them apart.
			keep["host/"+v.IG], keep["hg/"+v.IG] = true, true
			if h := get("host", "host", v.IG, false); h != nil {
				if ig, ok := parseHost(h); ok {
					ig.ID = v.IG
					byHost[ig.ID] = ig.WWPNs
					m.Initiators = append(m.Initiators, ig)
				}
			} else if hg := get("hg", "hostgroup", v.IG, false); hg != nil {
				if ig, ok := parseHostGroup(hg, byHost); ok {
					ig.ID = v.IG
					m.Initiators = append(m.Initiators, ig)
				}
			}
		}
	}
	for k := range cc {
		if !keep[k] {
			delete(cc, k)
		}
	}
	m.sort()
	if len(m.Views) == 0 && firstErr != nil {
		return m, firstErr
	}
	return m, nil
}

func (m *Masking) sort() {
	sort.Slice(m.Views, func(i, j int) bool { return m.Views[i].ID < m.Views[j].ID })
	sort.Slice(m.PortGroups, func(i, j int) bool { return m.PortGroups[i].ID < m.PortGroups[j].ID })
	sort.Slice(m.Initiators, func(i, j int) bool { return m.Initiators[i].ID < m.Initiators[j].ID })
}

// detailObj reads a classic detail answer: the object itself, or wrapped in
// a one-element list under its kind ({"maskingView": [{...}]}).
func detailObj(raw json.RawMessage) map[string]any {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	if len(obj) == 1 {
		for _, v := range obj {
			if l, ok := v.([]any); ok && len(l) == 1 {
				if o, ok := l[0].(map[string]any); ok {
					return o
				}
			}
		}
	}
	return obj
}

// listItems accepts a bare list or an object with one list field.
func listItems(raw json.RawMessage) ([]map[string]any, error) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err == nil {
		return items, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("unexpected list shape: %w", err)
	}
	for _, v := range obj {
		if json.Unmarshal(v, &items) == nil {
			return items, nil
		}
	}
	return nil, fmt.Errorf("no list in response (keys: %s)", keys(obj))
}

// pick returns the first of keys present in it.
func pick(it map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := it[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

// refID reads "X", {"id":"X"} or a one-element list of either.
func refID(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case map[string]any:
		for _, k := range []string{"id", "name", "storageGroupId", "portGroupId", "hostId", "hostGroupId"} {
			if s := strOf(t[k]); s != "" {
				return s
			}
		}
	case []any:
		if len(t) == 1 {
			return refID(t[0])
		}
	}
	return ""
}

func refIDs(v any) []string {
	list, ok := v.([]any)
	if !ok {
		if s := refID(v); s != "" {
			return []string{s}
		}
		return nil
	}
	var out []string
	for _, x := range list {
		if s := refID(x); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// pickRef is the first of keys that names something: a view on a host
// group may still carry "host_id": "" (or null) before its host_group_id.
func pickRef(it map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := refID(it[k]); s != "" {
			return s
		}
	}
	return ""
}

func parseView(it map[string]any) (MaskingView, bool) {
	v := MaskingView{
		ID: pickRef(it, "id", "maskingViewId", "masking_view_id"),
		SG: pickRef(it, "storage_group_id", "storage_group", "storageGroupId", "storage_groups"),
		PG: pickRef(it, "port_group_id", "port_group", "portGroupId", "port_groups"),
		IG: pickRef(it, "host_id", "host", "hostId", "host_group_id", "host_group", "hostGroupId", "initiator_group"),
	}
	return v, v.SG != "" && v.PG != ""
}

func parsePortGroup(it map[string]any) (PortGroup, bool) {
	pg := PortGroup{ID: refID(pick(it, "id", "portGroupId", "port_group_id"))}
	list, _ := pick(it, "ports", "port_ids", "symmetrix_port_keys", "symmetrixPortKey", "port").([]any)
	for _, x := range list {
		if p := portKey(x); p != "" {
			pg.Ports = append(pg.Ports, p)
		}
	}
	sort.Strings(pg.Ports)
	return pg, len(pg.Ports) > 0
}

// portKey reads "FA-1D:4", {"id":"FA-1D:4"} or {"directorId":"FA-1D","portId":"4"}.
func portKey(x any) string {
	norm := func(s string) string { return NormFEPort(s, nil) }
	switch t := x.(type) {
	case string:
		return norm(t)
	case map[string]any:
		dir := strOf(pick(t, "directorId", "director_id", "director"))
		port := fmt.Sprint(pick(t, "portId", "port_id", "port"))
		if f, ok := t["portId"].(float64); ok {
			port = fmt.Sprint(int(f))
		} else if f, ok := t["port_id"].(float64); ok {
			port = fmt.Sprint(int(f))
		}
		if dir != "" && port != "" && port != "<nil>" {
			if strings.Contains(port, ":") { // "FA-1D:4" already
				return norm(port)
			}
			return norm(dir + ":" + port)
		}
		return norm(strOf(pick(t, "id", "name")))
	}
	return ""
}

// initiatorWWPN reads "10000090fa123456", "10:00:00:90:fa:12:34:56" or the
// classic "FA-1D:4:10000090fa123456": the last 16 hex digits. iSCSI and
// NVMe names give "" (an NQN or IQN may end in 16 hex digits of a uuid or
// serial: that is no WWPN).
func initiatorWWPN(s string) string {
	if l := strings.ToLower(strings.TrimSpace(s)); strings.HasPrefix(l, "iqn.") || strings.HasPrefix(l, "nqn.") ||
		strings.HasPrefix(l, "eui.") || strings.HasPrefix(l, "naa.") || strings.Contains(l, "nvmexpress") {
		return ""
	}
	h := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' {
			return r
		}
		if r == ':' || r == '-' {
			return -1
		}
		return 'x'
	}, s)
	if len(h) < 16 {
		return ""
	}
	h = h[len(h)-16:]
	if strings.ContainsRune(h, 'x') {
		return ""
	}
	return kuparashit.NormWWPN(h)
}

func parseHost(it map[string]any) (InitiatorGroup, bool) {
	ig := InitiatorGroup{ID: refID(pick(it, "id", "hostId", "host_id"))}
	for _, s := range refIDs(pick(it, "initiators", "initiator_ids", "initiator", "initiatorId")) {
		if w := initiatorWWPN(s); w != "" {
			ig.WWPNs = append(ig.WWPNs, w)
		}
	}
	sort.Strings(ig.WWPNs)
	return ig, ig.ID != "" && len(ig.WWPNs) > 0
}

// parseHostGroup flattens a host group to the WWPNs of its hosts: inline
// ({"host":[{"hostId":..,"initiator":[..]}]}) or from byHost.
func parseHostGroup(it map[string]any, byHost map[string][]string) (InitiatorGroup, bool) {
	ig := InitiatorGroup{ID: refID(pick(it, "id", "hostGroupId", "host_group_id"))}
	seen := map[string]bool{}
	add := func(w string) {
		if w != "" && !seen[w] {
			seen[w] = true
			ig.WWPNs = append(ig.WWPNs, w)
		}
	}
	list, _ := pick(it, "hosts", "host", "host_ids").([]any)
	for _, x := range list {
		if o, ok := x.(map[string]any); ok {
			if h, ok := parseHost(o); ok {
				for _, w := range h.WWPNs {
					add(w)
				}
				continue
			}
		}
		for _, w := range byHost[refID(x)] {
			add(w)
		}
	}
	sort.Strings(ig.WWPNs)
	return ig, ig.ID != "" && len(ig.WWPNs) > 0
}
