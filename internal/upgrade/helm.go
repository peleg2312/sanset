package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type helm struct {
	run     Runner
	bin     string
	release string
	ns      string
}

type helmRevision struct {
	Revision   int    `json:"revision"`
	Status     string `json:"status"`
	Chart      string `json:"chart"`
	AppVersion string `json:"app_version"`
	Updated    string `json:"updated,omitempty"`
}

func (h *helm) history(ctx context.Context) ([]helmRevision, error) {
	out, err := h.run.Run(ctx, nil, h.bin, "history", h.release, "-n", h.ns, "-o", "json", "--max", "50")
	if err != nil {
		return nil, err
	}
	var revs []helmRevision
	if err := json.Unmarshal(out, &revs); err != nil {
		return nil, fmt.Errorf("helm history: %w", err)
	}
	return revs, nil
}

// deployed returns the revision Helm serves now.
func (h *helm) deployed(ctx context.Context) (helmRevision, error) {
	revs, err := h.history(ctx)
	if err != nil {
		return helmRevision{}, err
	}
	for i := len(revs) - 1; i >= 0; i-- {
		if revs[i].Status == "deployed" {
			return revs[i], nil
		}
	}
	return helmRevision{}, errors.New("helm has no deployed SANset release")
}

// current is the deployed revision, else the newest one of any state: after a
// failed rollback or upgrade Helm has no deployed revision, and an upgrade
// must still be able to go over it (found in the offline rig: it stopped every
// later upgrade with "helm has no deployed SANset release").
func (h *helm) current(ctx context.Context) (helmRevision, bool, error) {
	if rev, err := h.deployed(ctx); err == nil {
		return rev, true, nil
	}
	revs, err := h.history(ctx)
	if err != nil {
		return helmRevision{}, false, err
	}
	if len(revs) == 0 {
		return helmRevision{}, false, errors.New("helm has no SANset release")
	}
	newest := revs[0]
	for _, r := range revs {
		if r.Revision > newest.Revision {
			newest = r
		}
	}
	return newest, false, nil
}

// revisionOf returns the newest revision that ran version v.
func (h *helm) revisionOf(ctx context.Context, v string) (int, error) {
	revs, err := h.history(ctx)
	if err != nil {
		return 0, err
	}
	for i := len(revs) - 1; i >= 0; i-- {
		if revs[i].Status != "deployed" && revs[i].Status != "failed" && sameVersion(revs[i].AppVersion, v) {
			return revs[i].Revision, nil
		}
	}
	return 0, fmt.Errorf("helm keeps no revision of %s", v)
}

func (h *helm) values(ctx context.Context) ([]byte, error) {
	return h.run.Run(ctx, nil, h.bin, "get", "values", h.release, "-n", h.ns, "-o", "yaml")
}

func (h *helm) upgrade(ctx context.Context, chart, tag string, timeout time.Duration) error {
	_, err := h.run.Run(ctx, nil, h.bin, "upgrade", h.release, chart, "-n", h.ns,
		"--reset-then-reuse-values", "--set-string", "images.sanset.tag="+tag,
		// --force-conflicts: a hand edit on a SANset object (kubectl set env,
		// kubectl patch while debugging on site) made every upgrade fail
		// "apply failed with 2 conflicts" (v1.1.3 at a site). The chart is the
		// truth for its fields; Helm takes them back.
		"--force-conflicts", "--rollback-on-failure", "--wait", "--timeout", timeout.String())
	return err
}

func (h *helm) rollback(ctx context.Context, rev int, timeout time.Duration) error {
	// --force-conflicts: Helm 4 rolls back with server-side apply, and the
	// ConfigMaps the api writes itself (incidents, memory, plans) are owned by
	// it; without it every rollback after the first write fails "conflict with
	// Go-http-client" (found in the offline rig). Their newest data is put back
	// after the rollback (keepAppData).
	_, err := h.run.Run(ctx, nil, h.bin, "rollback", h.release, strconv.Itoa(rev), "-n", h.ns,
		"--force-conflicts", "--wait", "--timeout", timeout.String())
	return err
}

// sameVersion compares versions with or without the leading v
// (Chart appVersion is usually written without it).
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v") && a != ""
}

// compareK3s compares k3s versions like v1.36.7+k3s1: the Kubernetes
// version first, then the k3s build number.
func compareK3s(a, b string) (int, error) {
	va, err := ParseVersion(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseVersion(b)
	if err != nil {
		return 0, err
	}
	if c := va.Compare(vb); c != 0 {
		return c, nil
	}
	na, nb := k3sBuild(a), k3sBuild(b)
	switch {
	case na < nb:
		return -1, nil
	case na > nb:
		return 1, nil
	}
	return 0, nil
}

func k3sBuild(v string) int {
	i := strings.Index(v, "+k3s")
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(v[i+4:])
	return n
}

// parseK3sVersion reads `k3s --version`: "k3s version v1.36.7+k3s1 (abc)".
func parseK3sVersion(out string) string {
	f := strings.Fields(out)
	for i, w := range f {
		if w == "version" && i+1 < len(f) {
			return f[i+1]
		}
	}
	return ""
}
