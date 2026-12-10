package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Site 2026-12-10 (v1.0.9): "FE ports none: not on this Unisphere version
// (learned earlier this hour), then classic director HTTP 404". One 404 had
// taught "no enhanced ports" for the whole server for an hour, and the classic
// director list under one REST version was the only other way. Now:
//   - a path is learned "not here" per array, and only after it answered so
//     twice in a row (missTTL apart at most); one answer that works forgets it;
//   - the port keys are tried under every REST version the server names, from
//     the flat sloprovisioning port list, the /system director list, the 9.x
//     sloprovisioning director list, then the port groups (the ports hosts use);
//   - each port's details are tried under /system and /sloprovisioning and the
//     other versions, the way that worked first is used for the rest;
//   - every address tried is listed with its answer (portTrail) in the info.

// missTTL: two "not here" answers this far apart at most make it learned.
const missTTL = 2 * time.Hour

// maxPortGroups caps the port-group reads of the last way to list ports.
const maxPortGroups = 64

func (c *Client) setVersions(v Version) {
	l := []string{v.APIVer()}
	for _, s := range v.Supported {
		if s != "" && !slices.Contains(l, s) {
			l = append(l, s)
		}
	}
	c.vers.Store(&l)
}

// apiVersions: api first, then the other versions the server named.
func (c *Client) apiVersions(api string) []string {
	l := []string{api}
	if p := c.vers.Load(); p != nil {
		for _, s := range *p {
			if !slices.Contains(l, s) {
				l = append(l, s)
			}
		}
	}
	return l
}

// missed records a "not here" answer of key; true once it answered so twice
// (then has(key) holds for learnTTL).
func (l *learned) missed(key string) bool {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]learnEntry{}
	}
	mk := key + "|miss"
	e, ok := l.m[mk]
	now := time.Now()
	if !ok || now.Sub(e.at) > missTTL {
		l.m[mk] = learnEntry{at: now}
		l.mu.Unlock()
		return false
	}
	delete(l.m, mk)
	l.m[key] = learnEntry{at: now}
	l.mu.Unlock()
	return true
}

// forget drops what was learned of key (an answer that worked).
func (l *learned) forget(key string) {
	l.mu.Lock()
	delete(l.m, key)
	delete(l.m, key+"|miss")
	l.mu.Unlock()
}

// portTrail lists the addresses tried and their answers, for the info line.
type portTrail []string

func (t *portTrail) add(path string, err error) {
	ans := "ok"
	if err != nil {
		ans = shortErr(err)
	}
	*t = append(*t, strings.TrimPrefix(path, "/univmax/restapi/")+" "+ans)
}

func (t portTrail) String() string {
	if len(t) == 0 {
		return ""
	}
	l := t
	if len(l) > 8 {
		l = append(append(portTrail{}, l[:7]...), fmt.Sprintf("... %d more", len(t)-7))
	}
	return "tried: " + strings.Join(l, "; ")
}

func shortErr(err error) string {
	var se *httpx.StatusError
	if errors.As(err, &se) {
		return fmt.Sprintf("HTTP %d", se.Code)
	}
	if errors.Is(err, errNotHere) {
		return "skipped (not here earlier this hour)"
	}
	s := err.Error()
	if len(s) > 60 {
		s = s[:60] + "..."
	}
	return s
}

// classicPortKeysRead lists "dir:port" keys, trying under each REST version
// the server names (the first that gives keys wins):
//  1. GET .../{v}/sloprovisioning/symmetrix/{id}/port (9.x, 10.0 to 10.3);
//  2. GET .../{v}/system/symmetrix/{id}/director, then .../director/{dir}/port
//     per front-end director (PyU4V 10.5 get_director_list, get_director_port_list);
//  3. GET .../{v}/sloprovisioning/symmetrix/{id}/director (9.x PyU4V), same;
//  4. GET .../{v}/sloprovisioning/symmetrix/{id}/portgroup, then each port group
//     (the ports in masking views: the ones hosts log in to).
//
// ver is the version that worked. A way that answers "not here" twice is
// skipped for an hour on this array; an error other than "not here" (500,
// timeout) stops the search (the next pass tries again).
func (c *Client) classicPortKeysRead(ctx context.Context, apiVersion, array string, trail *portTrail) (keys []string, from, ver string, err error) {
	var last error
	for _, v := range c.apiVersions(apiVersion) {
		slo := "/univmax/restapi/" + url.PathEscape(v) + "/sloprovisioning/symmetrix/" + url.PathEscape(array)
		sys := "/univmax/restapi/" + url.PathEscape(v) + "/system/symmetrix/" + url.PathEscape(array)
		ways := []struct {
			name, path string
			read       func(path string) ([]string, error)
		}{
			{"flat", slo + "/port", func(p string) ([]string, error) {
				var raw json.RawMessage
				err := c.http.GetJSON(ctx, p, &raw)
				return classicPortKeys(raw), err
			}},
			{"sysdir", sys + "/director", func(p string) ([]string, error) { return c.portsByDirector(ctx, p, trail) }},
			{"slodir", slo + "/director", func(p string) ([]string, error) { return c.portsByDirector(ctx, p, trail) }},
			{"portgroup", slo + "/portgroup", func(p string) ([]string, error) { return c.portsByPortGroup(ctx, p, trail) }},
		}
		for _, w := range ways {
			key := c.src.Name + "|" + array + "|ports-" + w.name + "|" + v
			if c.learn.has(key) {
				trail.add(w.path, errNotHere)
				continue
			}
			ks, err := w.read(w.path)
			if w.name == "flat" {
				trail.add(w.path, err)
			}
			if err == nil && len(ks) > 0 {
				c.learn.forget(key)
				from := w.path
				switch w.name {
				case "sysdir", "slodir":
					from += " + /director/{dir}/port"
				case "portgroup":
					from += " + /portgroup/{pg}"
				}
				return ks, from, v, nil
			}
			if err == nil {
				continue // answered, no front-end ports: the next way may list them
			}
			last = err
			if ctx.Err() != nil {
				return nil, w.path, v, err
			}
			if !isMissingOrRefused(err) {
				return nil, w.path, v, err
			}
			c.learn.missed(key)
		}
	}
	if last == nil {
		last = errors.New("no front-end port listed by any way")
	}
	return nil, "every port list", apiVersion, last
}

// portsByDirector reads a director list, then the ports of each front-end director.
func (c *Client) portsByDirector(ctx context.Context, dirPath string, trail *portTrail) ([]string, error) {
	var raw json.RawMessage
	err := c.http.GetJSON(ctx, dirPath, &raw)
	trail.add(dirPath, err)
	if err != nil {
		return nil, err
	}
	var keys []string
	seen := map[string]bool{}
	var firstErr error
	for _, d := range directorIDs(raw) {
		if !frontEndDirector(d) {
			continue
		}
		var pr json.RawMessage
		p := dirPath + "/" + url.PathEscape(d) + "/port"
		if err := c.http.GetJSON(ctx, p, &pr); err != nil {
			if firstErr == nil {
				firstErr = err
				trail.add(p, err)
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		for _, k := range classicPortKeys(pr) {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return keys, nil
}

// portsByPortGroup reads the port group list, then each group's port keys
// (at most maxPortGroups groups).
func (c *Client) portsByPortGroup(ctx context.Context, pgPath string, trail *portTrail) ([]string, error) {
	var raw json.RawMessage
	err := c.http.GetJSON(ctx, pgPath, &raw)
	trail.add(pgPath, err)
	if err != nil {
		return nil, err
	}
	var names []string
	var v any
	if json.Unmarshal(raw, &v) == nil {
		for _, x := range longestList(v, 0) {
			switch t := x.(type) {
			case string:
				names = append(names, t)
			case map[string]any:
				if s := strOf(pick(t, "portGroupId", "id", "name")); s != "" {
					names = append(names, s)
				}
			}
		}
	}
	sort.Strings(names)
	if len(names) > maxPortGroups {
		names = names[:maxPortGroups]
	}
	seen := map[string]bool{}
	var keys []string
	var firstErr error
	for _, n := range names {
		var pr json.RawMessage
		p := pgPath + "/" + url.PathEscape(n)
		if err := c.http.GetJSON(ctx, p, &pr); err != nil {
			if firstErr == nil {
				firstErr = err
				trail.add(p, err)
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		// {"portGroup":[{"portGroupId":..,"symmetrixPortKey":[..]}]}: the
		// keys sit inside the one group object.
		if obj := detailObj(pr); obj != nil && obj["symmetrixPortKey"] != nil {
			if b, err := json.Marshal(obj["symmetrixPortKey"]); err == nil {
				pr = b
			}
		}
		for _, k := range classicPortKeys(pr) {
			if frontEndDirector(k) && !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return keys, nil
}

// detailWay is one address form of a port's details: REST version + family.
type detailWay struct{ ver, fam string }

func (w detailWay) path(array, dir, port string) string {
	return "/univmax/restapi/" + url.PathEscape(w.ver) + "/" + w.fam + "/symmetrix/" + url.PathEscape(array) +
		"/director/" + url.PathEscape(dir) + "/port/" + url.PathEscape(port)
}

// detailWays: /system (10.x, PyU4V get_director_port) then /sloprovisioning
// (9.x) under ver, then the same under the other versions.
func (c *Client) detailWays(ver string) []detailWay {
	var out []detailWay
	for _, v := range c.apiVersions(ver) {
		out = append(out, detailWay{v, "system"}, detailWay{v, "sloprovisioning"})
	}
	return out
}

// portDetail reads one port's details: the way that worked before (*good)
// first, else each way in turn until one answers; a "not here" answer goes
// to the next, any other error stops. *good is set to the way that worked.
func (c *Client) portDetail(ctx context.Context, ways []detailWay, good *int, array, dir, port string, trail *portTrail) (json.RawMessage, error) {
	order := make([]int, 0, len(ways))
	if *good >= 0 {
		order = append(order, *good)
	} else {
		for i := range ways {
			order = append(order, i)
		}
	}
	var last error
	for _, i := range order {
		var d json.RawMessage
		p := ways[i].path(array, dir, port)
		err := c.http.GetJSON(ctx, p, &d)
		if *good < 0 {
			trail.add(p, err)
		}
		if err == nil {
			*good = i
			return d, nil
		}
		last = err
		if !isMissingOrRefused(err) || ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// remoteNote says, when the array is remote on this Unisphere (an SRDF
// partner seen through it), that its ports and performance are read only
// where it is local. "" when it is local or Unisphere did not say.
func (c *Client) remoteNote(ctx context.Context, apiVersion, array string) string {
	var d struct {
		Local *bool `json:"local"`
	}
	if err := c.arrayDetail(ctx, apiVersion, array, &d); err != nil || d.Local == nil || *d.Local {
		return ""
	}
	return "array " + array + " is remote on this Unisphere (seen through SRDF): Unisphere serves its ports and performance only where it is local; add the Unisphere that manages it as a source (or leave it out of this source's arrays list)"
}
