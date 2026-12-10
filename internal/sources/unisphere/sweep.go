package unisphere

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources"
)

// Sweep of 2026-12-10 (docs/vendor/powermax-endpoints.md): every read has an
// alternative for a Unisphere (9.2, 10.0 to 10.3) that lacks the first way.
// A path that answers "not on this version" (isMissingPath) is not asked
// again for an hour (c.learn); a refused optional read never fails the source.

// DefaultAPIVersion is used when the version call names none.
const DefaultAPIVersion = "101"

// MaxClassicVolumeCalls bounds the per-device detail reads of one array in
// one pass when the enhanced volume list is missing (classic API: one GET per
// device). Devices not read keep last hour's detail, else a derived NAA.
const MaxClassicVolumeCalls = 4000

// classicVolTTL: a device's classic detail is read again after this long.
const classicVolTTL = 6 * time.Hour

// APIVer is the REST version to put in classic paths: api_version, else the
// highest supported one, else the one the version text names (T10.1 -> 101),
// else DefaultAPIVersion.
func (v Version) APIVer() string {
	if s := strings.TrimSpace(v.APIVersion); s != "" {
		return s
	}
	if len(v.Supported) > 0 {
		l := slices.Clone(v.Supported)
		sort.Slice(l, func(i, j int) bool { return l[i] > l[j] })
		return l[0]
	}
	if m := verRe.FindStringSubmatch(v.Version); m != nil {
		return m[1] + m[2]
	}
	return DefaultAPIVersion
}

// maybeEnhanced: a version the text does not parse is tried as enhanced.
// Nothing is refused by version any more: each read falls back on its own.
func (v Version) maybeEnhanced() bool { return v.Enhanced() || verRe.FindString(v.Version) == "" }

func (c *Client) setAPI(api string) { c.api.Store(&api) }

func (c *Client) apiVer() string {
	if p := c.api.Load(); p != nil && *p != "" {
		return *p
	}
	return DefaultAPIVersion
}

// ArraysAny reads the array list: sloprovisioning/symmetrix (all versions),
// else system/symmetrix (PyU4V get_array_list), each under the version the
// server names, then under the other versions it supports. Returns the
// REST version that worked.
func (c *Client) ArraysAny(ctx context.Context, ver Version) ([]string, string, error) {
	if len(c.src.Unisphere.Arrays) > 0 {
		api := ver.APIVer()
		c.setAPI(api)
		return c.src.Unisphere.Arrays, api, nil
	}
	apis := []string{ver.APIVer()}
	for _, s := range ver.Supported {
		if !slices.Contains(apis, s) {
			apis = append(apis, s)
		}
	}
	var last error
	for _, api := range apis {
		for _, fam := range []string{"sloprovisioning", "system"} {
			key := c.src.Name + "|arrays-" + fam + "|" + api
			if c.learn.has(key) {
				continue
			}
			var out struct {
				SymmetrixID []json.RawMessage `json:"symmetrixId"`
			}
			err := c.http.GetJSON(ctx, "/univmax/restapi/"+api+"/"+fam+"/symmetrix", &out)
			if err == nil {
				c.setAPI(api)
				return arrayIDs(out.SymmetrixID), api, nil
			}
			last = err
			if !isMissingPath(err) {
				return nil, api, err
			}
			c.learn.set(key, nil)
		}
	}
	if last == nil {
		last = errNotHere
	}
	return nil, ver.APIVer(), last
}

// arrayDetail reads one array's details (local, model, ucode): sloprovisioning
// first, system/symmetrix/{id} (PyU4V common.get_array) when that path is not
// on this version.
func (c *Client) arrayDetail(ctx context.Context, api, array string, out any) error {
	key := c.src.Name + "|array-detail-slo"
	fams := []string{"sloprovisioning", "system"}
	if c.learn.has(key) {
		fams = []string{"system", "sloprovisioning"}
	}
	var err error
	for i, fam := range fams {
		err = c.http.GetJSON(ctx, "/univmax/restapi/"+url.PathEscape(api)+"/"+fam+"/symmetrix/"+url.PathEscape(array), out)
		if err == nil {
			if i == 1 && fam == "system" {
				c.learn.set(key, nil)
			}
			return nil
		}
		if !isMissingPath(err) {
			return err
		}
	}
	return err
}

// storageGroupsClassic lists the group ids through sloprovisioning (no data
// reduction numbers).
func (c *Client) storageGroupsClassic(ctx context.Context, array string) ([]string, error) {
	var out struct {
		IDs []string `json:"storageGroupId"`
	}
	if err := c.http.GetJSON(ctx, "/univmax/restapi/"+url.PathEscape(c.apiVer())+"/sloprovisioning/symmetrix/"+url.PathEscape(array)+"/storagegroup", &out); err != nil {
		return nil, err
	}
	return out.IDs, nil
}

type classicVol struct {
	at   time.Time
	item map[string]any
}

type classicVolCache struct {
	mu sync.Mutex
	m  map[string]map[string]classicVol // array -> device -> detail
}

// iteratorIDs reads a classic list that Unisphere answers through an
// iterator ({"resultList":{"result":[{key:..}]},"id","count","maxPageSize"}),
// every page, returning the values of key.
func (c *Client) iteratorIDs(ctx context.Context, path, key string) ([]string, error) {
	var first struct {
		ID          string `json:"id"`
		Count       int    `json:"count"`
		MaxPageSize int    `json:"maxPageSize"`
		ResultList  struct {
			Result []map[string]any `json:"result"`
		} `json:"resultList"`
	}
	if err := c.http.GetJSON(ctx, path, &first); err != nil {
		return nil, err
	}
	res := first.ResultList.Result
	for page := 0; first.ID != "" && first.Count > len(res) && page < 2000; page++ {
		size := max(first.MaxPageSize, 1)
		from, to := len(res)+1, min(len(res)+size, first.Count)
		var next struct {
			Result []map[string]any `json:"result"`
		}
		p := "/univmax/restapi/common/Iterator/" + url.PathEscape(first.ID) + "/page?from=" + strconv.Itoa(from) + "&to=" + strconv.Itoa(to)
		if err := c.http.GetJSON(ctx, p, &next); err != nil {
			return nil, fmt.Errorf("%s page %d (%d of %d read): %w", stripQ(path), page+2, len(res), first.Count, err)
		}
		if len(next.Result) == 0 {
			break
		}
		res = append(res, next.Result...)
	}
	ids := make([]string, 0, len(res))
	for _, r := range res {
		if s := strOf(r[key]); s != "" {
			ids = append(ids, s)
		}
	}
	return ids, nil
}

// volumesClassic reads the devices of an array through sloprovisioning: the
// id list (iterator), then one GET per device for its WWN, size and groups,
// at most MaxClassicVolumeCalls per call, the oldest details first. A device
// whose detail is not read keeps its last detail, else it has an id only and
// parseVolumesBad gives it the NAA PowerMax derives from the id.
func (c *Client) volumesClassic(ctx context.Context, array string) ([]Volume, error) {
	base := "/univmax/restapi/" + url.PathEscape(c.apiVer()) + "/sloprovisioning/symmetrix/" + url.PathEscape(array) + "/volume"
	ids, err := c.iteratorIDs(ctx, base, "volumeId")
	if err != nil {
		return nil, err
	}
	c.cvol.mu.Lock()
	if c.cvol.m == nil {
		c.cvol.m = map[string]map[string]classicVol{}
	}
	cache := c.cvol.m[array]
	if cache == nil {
		cache = map[string]classicVol{}
		c.cvol.m[array] = cache
	}
	c.cvol.mu.Unlock()
	order := slices.Clone(ids)
	sort.SliceStable(order, func(i, j int) bool { return cache[order[i]].at.Before(cache[order[j]].at) })
	calls, failed := 0, 0
	var firstErr error
	for _, id := range order {
		if e, ok := cache[id]; ok && time.Since(e.at) < classicVolTTL {
			continue
		}
		if calls >= MaxClassicVolumeCalls || ctx.Err() != nil {
			break
		}
		calls++
		var it map[string]any
		if err := c.http.GetJSON(ctx, base+"/"+url.PathEscape(id), &it); err != nil {
			if httpx.IsUnavailable(err) {
				firstErr = err
				break
			}
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		cache[id] = classicVol{at: time.Now(), item: it}
	}
	have := make(map[string]bool, len(ids))
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		have[id] = true
		it := map[string]any{"id": id}
		if e, ok := cache[id]; ok {
			for k, v := range e.item {
				it[k] = v
			}
			it["id"] = id
			if sgs := it["storageGroupId"]; sgs != nil && it["storage_groups"] == nil {
				it["storage_groups"] = sgs
			}
			if n := strOf(it["volume_identifier"]); n != "" && it["identifier"] == nil {
				it["identifier"] = n
			}
		}
		items = append(items, it)
	}
	for id := range cache {
		if !have[id] {
			delete(cache, id)
		}
	}
	if len(ids) > 0 && calls > 0 && failed == calls && firstErr != nil {
		return nil, firstErr
	}
	if firstErr != nil || calls >= MaxClassicVolumeCalls {
		sources.Problem(config.TypeUnisphere, c.src.Name, "volumes_classic_partial",
			fmt.Sprintf("array %s: this Unisphere has no enhanced volume list; devices are read one by one through the classic API (%d of %d details read this hour, the rest keep last hour's or get the NAA derived from the device id)", array, calls-failed, len(ids)))
	}
	slog.Info("unisphere volumes: classic API", "source", c.src.Name, "array", array, "devices", len(ids), "detail_calls", calls, "failed", failed)
	b, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	vs, bad, perr := parseVolumesBad(b, array)
	if perr == nil {
		info := "classic API; " + VolumeFieldInfo(b, vs)
		c.volInfo.Store(&info)
		msg := bad.String()
		c.volBad.Store(&msg)
	}
	return vs, perr
}
