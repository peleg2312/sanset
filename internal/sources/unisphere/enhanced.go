package unisphere

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
)

// Enhanced-API lists are paged (docs/vendor/powermax-inventory.md): an
// answer is {"<objects>": [...], "paging": {"resume_token": "...",
// "total_instances": N, "remaining_instances": M}} and the next page is the
// same URL plus &resume_token=<token> (gopowermax v2.15.0
// sloprovisioning.go GetVolumesCapacityBulk, types/v100/volume.go
// VolumePaging). SANset used to read only the first page: on a big array
// every device past it had no NAA, every storage group past it no metrics.

// maxListPages bounds one list read (a token that never ends).
const maxListPages = 2000

// listPaging is the paging block of one answer; numbers may come as text.
type listPaging struct {
	Token     string
	Total     int
	Remaining int
	// NoRemaining: the answer has a token but no readable remaining count
	// (a release that sends only total or only the token): the next page is
	// asked for while objects are missing from the total, or the token lasts.
	NoRemaining bool
}

// getList reads every page of an enhanced-API list and returns the objects
// as one bare JSON array (non-object items left out, nulls and empty
// warnings lists next to the list do not hide it). An answer with no list
// at all is returned as it came, so the caller's parser reports its shape.
func (c *Client) getList(ctx context.Context, path string, out *json.RawMessage) error {
	var raw json.RawMessage
	if err := c.http.GetJSON(ctx, path, &raw); err != nil {
		return err
	}
	key, items, pg, ok := listPage(raw)
	if !ok {
		*out = raw
		return nil
	}
	seen := map[string]bool{}
	for n := 1; pg.Token != "" && (pg.Remaining > 0 || pg.NoRemaining && (pg.Total == 0 || len(items) < pg.Total)); n++ {
		if seen[pg.Token] || n >= maxListPages {
			return fmt.Errorf("%s: paging did not end after %d pages (resume_token repeats); %d of %d objects read", stripQ(path), n, len(items), pg.Total)
		}
		seen[pg.Token] = true
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		var next json.RawMessage
		if err := c.http.GetJSON(ctx, path+sep+url.Values{"resume_token": {pg.Token}}.Encode(), &next); err != nil {
			return fmt.Errorf("%s page %d (%d of %d objects read): %w", stripQ(path), n+1, len(items), pg.Total, err)
		}
		k2, more, pg2, ok := listPage(next)
		if !ok || k2 != key && key != "" && k2 != "" {
			return fmt.Errorf("%s page %d: no %q list in the answer", stripQ(path), n+1, key)
		}
		items = append(items, more...)
		if len(more) == 0 && pg2.NoRemaining {
			break // an empty page and no count to say more: the end
		}
		pg = pg2
	}
	if pg.Total > 0 && len(items) < pg.Total {
		slog.Info("unisphere list: fewer objects than the first page announced (removed while paging)", "source", c.src.Name, "path", stripQ(path), "read", len(items), "announced", pg.Total)
	}
	b, err := json.Marshal(items)
	if err != nil {
		return err
	}
	*out = b
	return nil
}

func stripQ(p string) string { s, _, _ := strings.Cut(p, "?"); return s }

// listPage finds the object list of one answer: a bare array, or the
// longest array of objects among the top-level fields (one level deeper
// for resultList.result). ok is false when the answer holds no list.
func listPage(raw json.RawMessage) (key string, items []json.RawMessage, pg listPaging, ok bool) {
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		return "", objectsOnly(arr), pg, true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return "", nil, pg, false
	}
	pg = pagingOf(obj["paging"])
	ks := make([]string, 0, len(obj))
	for k := range obj {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	found, best := false, -1
	consider := func(k string, v json.RawMessage) {
		var l []json.RawMessage
		if json.Unmarshal(v, &l) != nil || l == nil {
			return
		}
		objs := objectsOnly(l)
		if len(objs) == 0 && len(l) > 0 { // a list of strings (warnings)
			return
		}
		found = true
		if len(objs) > best {
			key, items, best = k, objs, len(objs)
		}
	}
	for _, k := range ks {
		if k == "paging" {
			continue
		}
		consider(k, obj[k])
		var inner map[string]json.RawMessage
		if json.Unmarshal(obj[k], &inner) == nil {
			for ik, iv := range inner {
				consider(k+"."+ik, iv)
			}
		}
	}
	if items == nil && found {
		items = []json.RawMessage{}
	}
	return key, items, pg, found
}

func objectsOnly(l []json.RawMessage) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(l))
	for _, x := range l {
		if t := strings.TrimSpace(string(x)); strings.HasPrefix(t, "{") {
			out = append(out, x)
		}
	}
	return out
}

func pagingOf(raw json.RawMessage) listPaging {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return listPaging{}
	}
	num := func(k string) int {
		f, _ := numOf(m[k])
		return int(f)
	}
	_, hasRem := numOf(m["remaining_instances"])
	return listPaging{Token: strOf(m["resume_token"]), Total: num("total_instances"), Remaining: num("remaining_instances"), NoRemaining: !hasRem}
}
