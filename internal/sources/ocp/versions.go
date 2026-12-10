package ocp

// Version tolerance (docs/vendor/openshift.md): SANset reads four things from
// the cluster, all of them in the v1 API groups every Kubernetes 1.23+ (OpenShift
// 4.10 to 4.17) serves: /api/v1/persistentvolumes, /api/v1/pods,
// /apis/storage.k8s.io/v1/storageclasses and /version. A cluster, a proxy in
// front of it, or an aggregated API may still answer "not here" in its own way.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// podSelectorMemory is how long a refused pod field selector is remembered.
const podSelectorMemory = time.Hour

// missingOrRefused: the answer means "this server does not take this call as
// asked": 400 (a selector it refuses), 404, 405, 501, a redirect that was not
// followed (303 without Location), or a 2xx page that is not JSON.
func missingOrRefused(err error) bool {
	if err == nil {
		return false
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented,
			http.StatusSeeOther, http.StatusMovedPermanently, http.StatusFound,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			return true
		}
		return false
	}
	var syn *json.SyntaxError
	return errors.As(err, &syn) || errors.Is(err, httpx.ErrHTMLAnswer) || strings.Contains(err.Error(), "invalid character '<'")
}

// listPods lists pods without the finished ones (field selector). An API
// server or proxy that refuses the selector is asked again without it, and
// remembered for an hour; the phase check in the caller leaves the finished
// pods out either way.
func (c *Client) listPods(ctx context.Context, each func(podItem), note func(string)) error {
	const path = "/api/v1/pods"
	if time.Now().Unix() < c.podSelOff.Load() {
		return list(ctx, c, path, "", each, note)
	}
	var got []podItem
	err := list(ctx, c, path, PodFieldSelector, func(it podItem) { got = append(got, it) }, note)
	if err != nil && ctx.Err() == nil && missingOrRefused(err) {
		c.podSelOff.Store(time.Now().Add(podSelectorMemory).Unix())
		note("pod list: this API server refused the finished-pods filter (" + httpx.Why(err) + "): all pods read, finished ones skipped here")
		return list(ctx, c, path, "", each, note)
	}
	if err != nil {
		return err
	}
	for _, it := range got {
		each(it)
	}
	return nil
}
