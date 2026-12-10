package ontaprest

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// NetApp Console (formerly BlueXP; private or restricted mode, its agent on
// site) knows the on-premises clusters as "working environments" and lists
// their volumes with size and use (docs/vendor/netapp-console.md). That is
// all SANset reads from it: no LUNs, no serials, no LUN maps, no FC LIFs, no
// numbers per second, no events. So Console feeds only the inventory kind
// (volumes and their capacity), and only for clusters no better reader has
// (the query layer's choice, metrics/netappfeeds.go). Calls: the agent's
// about page and the working environment list hourly, one volume list per
// cluster hourly; the 5-minute cycle re-emits.

// consoleAuth: a token (token_file / token_env) as Bearer, else the account
// as Basic; the agent id goes in x-agent-id, as Console's API asks.
func (c *Client) consoleAuth(r *http.Request) {
	if c.src.TokenFile != "" || c.src.TokenEnv != "" {
		if t, err := c.src.Token(); err == nil {
			r.Header.Set("Authorization", "Bearer "+t)
		}
	} else if pw, err := c.src.Password(); err == nil {
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.src.Username+":"+pw)))
	}
	c.mu.Lock()
	a := c.agent
	c.mu.Unlock()
	if a != "" {
		r.Header.Set("x-agent-id", a)
	}
}

type consoleWE struct {
	ID, Cluster, Version string
	Vols                 []map[string]any
}

type consoleCollector struct {
	c      *Client
	wes    []consoleWE
	readAt time.Time
	dc     string
	excl   []UMCluster // clusters left out at the last read
	Status []UMCluster
}

func newConsole(c *Client) *consoleCollector {
	dc := c.src.Site
	if dc == "" {
		dc = "sanset"
	}
	return &consoleCollector{c: c, dc: dc}
}

// sizeBytes reads Console's {size, unit} objects (or a plain number of bytes).
func sizeBytes(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case map[string]any:
		n, ok := x["size"].(float64)
		if !ok {
			return 0, false
		}
		u, _ := x["unit"].(string)
		mult := map[string]float64{"": 1, "b": 1, "byte": 1, "bytes": 1, "kb": 1 << 10, "kib": 1 << 10, "mb": 1 << 20, "mib": 1 << 20,
			"gb": 1 << 30, "gib": 1 << 30, "tb": 1 << 40, "tib": 1 << 40, "pb": 1 << 50, "pib": 1 << 50}
		m, ok := mult[strings.ToLower(strings.TrimSpace(u))]
		if !ok {
			return 0, false
		}
		return n * m, true
	}
	return 0, false
}

// read lists the working environments and their volumes.
func (k *consoleCollector) read(ctx context.Context) error {
	c := k.c
	var about map[string]any
	if err := c.http.GetJSON(ctx, pathConsoleAbout, &about); err == nil {
		if a := anyString(about, "occmId", "agentId", "clientId", "connectorId", "id"); a != "" {
			c.mu.Lock()
			c.agent = a
			c.mu.Unlock()
		}
	}
	var raw []map[string]any
	if err := c.http.GetJSON(ctx, pathConsoleWEs, &raw); err != nil {
		return err
	}
	var wes []consoleWE
	var errs []string
	var excl []UMCluster
	for _, w := range raw {
		we := consoleWE{ID: anyString(w, "publicId", "id")}
		for _, sub := range []string{"ontapClusterProperties", "clusterProperties"} {
			if m, ok := w[sub].(map[string]any); ok {
				if we.Cluster == "" {
					we.Cluster = anyString(m, "clusterName", "name")
				}
				if we.Version == "" {
					we.Version = anyString(m, "ontapVersion", "version")
				}
			}
		}
		if we.Cluster == "" {
			we.Cluster = anyString(w, "name")
		}
		if we.ID == "" || we.Cluster == "" || metrics.NetAppExcluded(we.Cluster, "") {
			if we.Cluster != "" {
				excl = append(excl, UMCluster{Name: we.Cluster, State: "excluded", Why: "left out on Settings > NetApp: not polled"})
			}
			continue
		}
		if ReadDirectly(we.Cluster, time.Now()) {
			continue // a direct read has all of it and more
		}
		var vols []map[string]any
		if err := c.http.GetJSON(ctx, pathConsoleVols+"?workingEnvironmentId="+url.QueryEscape(we.ID), &vols); err != nil {
			errs = append(errs, we.Cluster+": "+httpx.ErrDetail(err))
			continue
		}
		we.Vols = vols
		wes = append(wes, we)
	}
	sort.Slice(wes, func(i, j int) bool { return wes[i].Cluster < wes[j].Cluster })
	k.wes, k.excl = wes, excl
	if len(errs) > 0 {
		return fmt.Errorf("volume lists: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Cycle reads the lists hourly and re-emits them every cycle.
func (k *consoleCollector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := k.c.src
	c0, t0 := k.c.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: Source, Instance: src.Name, Interval: src.Interval.Duration}}
	var err error
	if k.wes == nil || now.Sub(k.readAt) >= src.ONTAP.InventoryEvery.Duration {
		err = k.read(ctx)
		if err == nil || k.wes != nil {
			k.readAt = now
		}
	}
	r.State = consoleSamples(k.wes, k.dc, src.Name, now)
	k.Status = append([]UMCluster(nil), k.excl...)
	for _, we := range k.wes {
		k.Status = append(k.Status, UMCluster{Name: we.Cluster, Version: we.Version, State: "read",
			Why: "volumes and their space only: Console has no LUNs, LUN maps, FC LIFs, numbers per second or events"})
		r.Pull.Objects += len(we.Vols)
	}
	r.State = retag(r.State, ViaConsole)
	r.Newest = now
	r.Pull.Progress = 1
	c1 := k.c.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes
	if err != nil && len(r.State) > 0 {
		r.Pull.Warn, err = err.Error(), nil
	}
	r.Pull.OK = err == nil
	return r, err
}

// consoleSamples are the Harvest-shaped volume series of Console's lists.
func consoleSamples(wes []consoleWE, dc, instance string, at time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, we := range wes {
		e := &emitter{cluster: we.Cluster, dc: dc, instance: instance, at: at}
		e.add("sanset_ontap_direct_info", 1, "version", we.Version, "prefer", "direct", "kinds", KindsConsole)
		for _, v := range we.Vols {
			name, svm := anyString(v, "name"), anyString(v, "svmName", "svm")
			if name == "" || svm == "" || metrics.NetAppExcluded(we.Cluster, svm) {
				continue
			}
			style := "flexvol"
			if b, _ := v["isFlexGroupVolume"].(bool); b {
				style = "flexgroup"
			}
			lb := []string{"svm", svm, "volume", name, "aggr", anyString(v, "aggregateName"), "node", "", "style", style}
			e.add("volume_labels", 1, append(append([]string{}, lb...), "state", anyString(v, "state"),
				"type", strings.ToLower(anyString(v, "volumeType")), "autosize_mode", anyString(v, "autoSizeMode"),
				"snapshot_policy", anyString(v, "snapshotPolicy"))...)
			if s, ok := sizeBytes(v["size"]); ok {
				e.add("volume_size", s, lb...)
			}
			if s, ok := sizeBytes(v["usedSize"]); ok {
				e.add("volume_size_used", s, lb...)
			}
			if s, ok := sizeBytes(v["snapshotsUsedSize"]); ok {
				e.add("volume_snapshots_size_used", s, lb...)
			}
			if s, ok := sizeBytes(v["maxGrowSize"]); ok {
				e.add("volume_autosize_maximum_size", s, lb...)
			}
		}
		out = append(out, e.out...)
	}
	return out
}
