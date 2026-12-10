package powerflex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Sweep of 2026-12-10: every list SANset reads has more than one way on some
// PowerFlex version (goscaleio v1.25.0: Sdc/NvmeHost through
// System::id/relationships/Sdc and /api/types/Host/instances on 4.5+; Sds and
// StoragePool through ProtectionDomain::id/relationships/..., Volume and Device
// through StoragePool::id/relationships/...). A path a version does not have
// (404, 405, 501, 303, an HTML page, or the gateway's 400 "no route handled")
// goes to the next way; what worked is remembered per server for an hour.

// learnTTL is how long a working alternative is asked first.
const learnTTL = time.Hour

type learnEntry struct {
	idx int
	at  time.Time
}

// errNotHere: every way to read a list was refused as "not on this version".
var errNotHere = errors.New("not on this PowerFlex version")

// isMissing says the answer means "this path does not exist here": 404, 405,
// 501, a redirect that was not followed (303 with no Location), the gateway's
// 400 "no route handled", or a 2xx page that is HTML instead of JSON.
func isMissing(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errNotHere) {
		return true
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented,
			http.StatusSeeOther, http.StatusMovedPermanently, http.StatusFound,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			return !IsGone(err)
		case http.StatusBadRequest:
			return strings.Contains(strings.ToLower(se.Body), "no route handled")
		}
		return false
	}
	var syn *json.SyntaxError
	return errors.As(err, &syn) || strings.Contains(err.Error(), "invalid character '<'")
}

// order is the alternatives to try: the remembered one first.
func (c *Client) learnOrder(key string, n int) []int {
	c.learnMu.Lock()
	defer c.learnMu.Unlock()
	first := -1
	if e, ok := c.learn[key]; ok {
		if c.since(e.at) > learnTTL {
			delete(c.learn, key)
		} else if e.idx < n {
			first = e.idx
		}
	}
	order := make([]int, 0, n)
	if first >= 0 {
		order = append(order, first)
	}
	for i := 0; i < n; i++ {
		if i != first {
			order = append(order, i)
		}
	}
	return order
}

func (c *Client) learnSet(key string, idx int) {
	c.learnMu.Lock()
	defer c.learnMu.Unlock()
	if c.learn == nil {
		c.learn = map[string]learnEntry{}
	}
	c.learn[key] = learnEntry{idx, c.now()}
}

func (c *Client) learnForget(key string) {
	c.learnMu.Lock()
	defer c.learnMu.Unlock()
	delete(c.learn, key)
}

// listAlt reads a list by the first way that this server has: the direct paths
// in order, then (when fan is not nil) one read per parent object. A way that
// answers "not on this version" is skipped; any other error is returned.
func listAlt[T any](ctx context.Context, c *Client, key string, direct []string, fan func() []string) ([]T, []string, error) {
	n := len(direct)
	if fan != nil {
		n++
	}
	var first error
	for _, i := range c.learnOrder(key, n) {
		var out []T
		var bad []string
		var err error
		if i < len(direct) {
			out, bad, err = getEach[T](ctx, c, direct[i])
		} else {
			paths := fan()
			if len(paths) == 0 {
				err = fmt.Errorf("powerflex: no parent objects to read %s through: %w", key, errNotHere)
			}
			for _, p := range paths {
				o, b, e := getEach[T](ctx, c, p)
				if e != nil {
					err = e
					break
				}
				out, bad = append(out, o...), append(bad, b...)
			}
		}
		if err == nil {
			c.learnSet(key, i)
			return out, bad, nil
		}
		c.learnForget(key)
		if !isMissing(err) && !errors.Is(err, errNotHere) {
			return nil, nil, err
		}
		if first == nil {
			first = err
		}
	}
	return nil, nil, fmt.Errorf("powerflex %s: %w (%w)", key, errNotHere, first)
}

func (c *Client) setIDs(sys string, pds, pools []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sys != "" {
		c.sysID = sys
	}
	if pds != nil {
		c.pdIDs = pds
	}
	if pools != nil {
		c.poolIDs = pools
	}
}

func (c *Client) ids() (sys string, pds, pools []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sysID, c.pdIDs, c.poolIDs
}

func rel(typ, id, to string) string {
	return "/api/instances/" + typ + "::" + id + "/relationships/" + to
}

func fanOf(typ string, parents func() []string, to string) func() []string {
	return func() []string {
		var out []string
		for _, id := range parents() {
			out = append(out, rel(typ, id, to))
		}
		return out
	}
}

func (c *Client) listPDs(ctx context.Context) ([]ProtectionDomain, []string, error) {
	sys, _, _ := c.ids()
	return listAlt[ProtectionDomain](ctx, c, "ProtectionDomain",
		[]string{"/api/types/ProtectionDomain/instances", rel("System", sys, "ProtectionDomain")}, nil)
}

func (c *Client) listPools(ctx context.Context) ([]gen2Pool, []string, error) {
	return listAlt[gen2Pool](ctx, c, "StoragePool", []string{"/api/types/StoragePool/instances"},
		fanOf("ProtectionDomain", func() []string { _, p, _ := c.ids(); return p }, "StoragePool"))
}

func (c *Client) listSDCs(ctx context.Context) ([]SDC, []string, error) {
	sys, _, _ := c.ids()
	return listAlt[SDC](ctx, c, "Sdc",
		[]string{"/api/types/Sdc/instances", rel("System", sys, "Sdc"), "/api/types/Host/instances"}, nil)
}

func (c *Client) listSDSs(ctx context.Context) ([]SDS, []string, error) {
	return listAlt[SDS](ctx, c, "Sds", []string{"/api/types/Sds/instances"},
		fanOf("ProtectionDomain", func() []string { _, p, _ := c.ids(); return p }, "Sds"))
}

func (c *Client) listDevices(ctx context.Context) ([]wireDevice, []string, error) {
	return listAlt[wireDevice](ctx, c, "Device", []string{"/api/types/Device/instances"},
		fanOf("StoragePool", func() []string { _, _, p := c.ids(); return p }, "Device"))
}

func (c *Client) listVolumes(ctx context.Context) ([]wireVolume, []string, error) {
	return listAlt[wireVolume](ctx, c, "Volume", []string{"/api/types/Volume/instances"},
		fanOf("StoragePool", func() []string { _, _, p := c.ids(); return p }, "Volume"))
}

// optional notes, once per inventory, an optional read that failed: the source
// keeps working without it and the Problems line says so in plain words.
func (inv *Inventory) optional(what, lost string, err error) {
	if err == nil {
		return
	}
	why := "refused: " + err.Error()
	if errors.Is(err, errNotHere) {
		why = "not on this PowerFlex version"
	}
	inv.Problems = append(inv.Problems, fmt.Sprintf("%s not read (%s): %s", what, why, lost))
}

// readVersion is the REST version (GET /api/version: a bare string such as
// "4.0"), used only when the System object names no version. Best effort.
func (c *Client) readVersion(ctx context.Context) string {
	var v string
	if c.get(ctx, "/api/version", &v) != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

// dtapiMissing: this 5.x server answered "not on this version" for /dtapi
// within the hour; the Gen1 statistics query is used.
func (c *Client) dtapiMissing() bool {
	c.learnMu.Lock()
	defer c.learnMu.Unlock()
	e, ok := c.learn["dtapi"]
	return ok && c.since(e.at) <= learnTTL
}
