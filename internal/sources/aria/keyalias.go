package aria

import (
	"context"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
)

// Stat key aliases. Some Aria versions or policies keep a VM's virtual-disk
// stat only per instance plus an aggregate ("virtualDisk:Aggregate of all
// instances|vDiskOIO") and not under the plain key SANset asks for
// ("virtualDisk|vDiskOIO"). Site 2026-12-10: "stat key virtualDisk|vDiskOIO:
// no samples on this Aria". When a configured key comes back empty while
// others have values, the collector asks Aria once per resource list which
// keys one VM really has (GET resources/{id}/statkeys, one small call) and
// uses the aggregate form of the same stat; its samples are stored under the
// configured key's metric name, so nothing downstream changes.

// aliasState is kept in Client (aliases) behind aliasMu.
type aliasState struct {
	actual map[string]string // key Aria has -> configured key
	peak   map[string]string // peak key Aria has -> metric name (peakkeys.go)
}

// queryKeys are the configured stat keys plus the aliases found.
func (c *Client) queryKeys() []string {
	c.aliasMu.RLock()
	defer c.aliasMu.RUnlock()
	keys := append([]string(nil), c.src.Aria.StatKeys...)
	for a := range c.aliases.actual {
		keys = append(keys, a)
	}
	for p := range c.aliases.peak {
		keys = append(keys, p)
	}
	sort.Strings(keys[len(c.src.Aria.StatKeys):])
	return keys
}

// unalias renames samples of an alias key to the configured key.
func (c *Client) unalias(a *Answer) {
	c.aliasMu.RLock()
	defer c.aliasMu.RUnlock()
	if len(c.aliases.actual) == 0 && len(c.aliases.peak) == 0 {
		return
	}
	for i := range a.Samples {
		if k, ok := c.aliases.actual[a.Samples[i].Key]; ok {
			a.Samples[i].Key = k
		} else if m, ok := c.aliases.peak[a.Samples[i].Key]; ok {
			a.Samples[i].Key = m // a metric name: MetricName keeps it
		}
	}
}

func (c *Client) setAlias(actual, configured string) {
	c.aliasMu.Lock()
	defer c.aliasMu.Unlock()
	if c.aliases.actual == nil {
		c.aliases.actual = map[string]string{}
	}
	c.aliases.actual[actual] = configured
}

// Aliases returns configured key -> key Aria has, for the probe and logs.
func (c *Client) Aliases() map[string]string {
	c.aliasMu.RLock()
	defer c.aliasMu.RUnlock()
	out := map[string]string{}
	for a, k := range c.aliases.actual {
		out[k] = a
	}
	return out
}

// StatKeysOf lists the stat keys Aria holds for one resource.
func (c *Client) StatKeysOf(ctx context.Context, id string) ([]string, error) {
	var resp struct {
		StatKey []struct {
			Key string `json:"key"`
		} `json:"stat-key"`
	}
	path := pathList + "/" + url.PathEscape(id) + "/statkeys"
	if err := c.authed(ctx, func() error { return c.http.GetJSON(ctx, path, &resp) }); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(resp.StatKey))
	for _, k := range resp.StatKey {
		out = append(out, k.Key)
	}
	return out, nil
}

// pickAlias finds, among the keys a VM has, the aggregate form of the
// configured key: same group ("virtualDisk") and same stat name after the
// last "|", the group carrying an instance (":Aggregate of all instances"
// first; a single instance only when it is the only one). "" when none.
func pickAlias(configured string, have []string) string {
	gi := strings.Index(configured, "|")
	if gi < 0 {
		return ""
	}
	group, stat := configured[:gi], configured[strings.LastIndex(configured, "|")+1:]
	if strings.Contains(group, ":") {
		return ""
	}
	var agg, inst []string
	for _, k := range have {
		i := strings.Index(k, "|")
		if i < 0 || k == configured {
			continue
		}
		g, s := k[:i], k[strings.LastIndex(k, "|")+1:]
		if !strings.EqualFold(s, stat) {
			continue
		}
		base, instance, ok := strings.Cut(g, ":")
		if !ok || !strings.EqualFold(base, group) {
			continue
		}
		if strings.Contains(strings.ToLower(instance), "aggregate") {
			agg = append(agg, k)
		} else {
			inst = append(inst, k)
		}
	}
	switch {
	case len(agg) > 0:
		sort.Strings(agg)
		return agg[0]
	case len(inst) == 1:
		return inst[0]
	}
	return ""
}

// findAliases looks for aliases of the configured keys that came back empty
// this cycle (col.emptyKeys), at most once per key per resource list.
// The same statkeys answer also feeds the peak search (peakkeys.go), once
// per resource list: one call serves both.
func (col *Collector) findAliases(ctx context.Context, in []Sample, now time.Time) {
	if len(in) == 0 {
		return
	}
	needPeaks := col.peakAt.Before(col.resAt) || col.peakAt.IsZero()
	var todo []string
	for k := range col.emptyKeys {
		if t, ok := col.aliasTried[k]; ok && !t.Before(col.resAt) && now.Sub(t) < 6*time.Hour {
			continue
		}
		todo = append(todo, k)
	}
	if len(todo) == 0 && !needPeaks {
		return
	}
	if needPeaks {
		col.peakAt = now // tried once per list, also when the call fails
	}
	if col.aliasTried == nil {
		col.aliasTried = map[string]time.Time{}
	}
	for _, k := range todo {
		col.aliasTried[k] = now
	}
	id := in[0].ResourceID // a VM Aria has numbers for
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	have, err := col.c.StatKeysOf(cctx, id)
	if err != nil {
		slog.Info("aria: could not list a VM's stat keys (other names for empty keys, peak stats)",
			"instance", col.c.src.Name, "err", err)
		return
	}
	defer func() {
		if needPeaks {
			col.c.learnPeaks(have, col.c.servedBy(func(k string) bool { return !col.emptyKeys[k] }))
		}
	}()
	sort.Strings(todo)
	for _, k := range todo {
		if a := pickAlias(k, have); a != "" {
			col.c.setAlias(a, k)
			delete(col.emptyKeys, k)
			slog.Info("aria: stat key read under the name this Aria uses", "instance", col.c.src.Name, "key", k, "as", a)
			sources.Problem(config.TypeAria, col.c.src.Name, "stat_key_alias", "stat key "+k+": read as "+a+" (the name this Aria uses)")
			continue
		}
		var near []string
		stat := k[strings.LastIndex(k, "|")+1:]
		for _, h := range have {
			if strings.Contains(strings.ToLower(h), strings.ToLower(stat)) {
				near = append(near, h)
			}
		}
		if len(near) > 5 {
			near = near[:5]
		}
		slog.Info("aria: stat key not on this Aria's VMs", "instance", col.c.src.Name, "key", k,
			"vm_keys", len(have), "similar", strings.Join(near, ","))
	}
}
