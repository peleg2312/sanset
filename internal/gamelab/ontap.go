package gamelab

// ONTAP lab executor over the ONTAP REST API (9.12+).
//
// Vendor facts used here (docs.netapp.com, ONTAP REST API reference 9.12.1):
//   - GET /api/storage/luns?svm.name=S&name=/vol/v/l&fields=qos_policy,uuid
//     finds a LUN; qos_policy is absent when the LUN has none.
//   - PATCH /api/storage/luns/{uuid} {"qos_policy":{"name":"P"}} puts a
//     policy group on a LUN. To clear it, the reference ("patch storage
//     luns", qos_policy.name) says: set qos_policy.name to an empty string
//     ("") in a PATCH request. That is what Undo sends when the LUN had none.
//   - POST /api/storage/qos/policies {"name","svm":{"name"},"fixed":
//     {"max_throughput_iops"}} and DELETE /api/storage/qos/policies/{uuid}
//     are asynchronous: 202 Accepted with {"job":{"uuid","_links":{"self":
//     {"href":"/api/cluster/jobs/<uuid>"}}}}; the job's state ends in
//     success or failure (GET /api/cluster/jobs/{uuid}, field state, message).
//     Any call may answer 202 + job; every call here waits for it.
//   - FC LIFs: GET/PATCH /api/network/fc/interfaces[/{uuid}], field enabled
//     (the administrative state).
//   - Errors are {"error":{"message","code"}}; 404 for a uuid that is gone.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func init() {
	executors[ONTAP] = func(sys System) (Executor, error) {
		hc, err := httpClient(sys)
		if err != nil {
			return nil, err
		}
		return &ontapExec{sys: sys, hc: hc, base: strings.TrimRight(sys.URL, "/")}, nil
	}
}

type ontapExec struct {
	sys  System
	hc   *http.Client
	base string
}

// jobPoll is how often a running ONTAP job is asked again.
var jobPoll = 500 * time.Millisecond

func (e *ontapExec) Preview(a Action) (Preview, error) {
	if err := validate(a, e.sys); err != nil {
		return Preview{}, err
	}
	p := a.Params
	switch a.Kind {
	case "ontap-lun-qos":
		lun := fmt.Sprintf("<uuid of %s>", p["path"])
		return Preview{
			Target: fmt.Sprintf("LUN %s on SVM %s of cluster %s", p["path"], p["svm"], e.sys.Name),
			Calls: []string{
				fmt.Sprintf(`POST /api/storage/qos/policies {"name":%q,"svm":{"name":%q},"fixed":{"max_throughput_iops":%s}} (reused if it exists)`, p["policy"], p["svm"], p["iops"]),
				fmt.Sprintf(`PATCH /api/storage/luns/%s {"qos_policy":{"name":%q}}`, lun, p["policy"]),
			},
			Undo: []string{
				fmt.Sprintf(`PATCH /api/storage/luns/%s {"qos_policy":{"name":"<the LUN's policy before, or \"\" for none>"}}`, lun),
				fmt.Sprintf(`DELETE /api/storage/qos/policies/<uuid of %s> (unless it existed before the game)`, p["policy"]),
			},
		}, nil
	case "ontap-lif-admin":
		want := p["state"] == "up"
		lif := fmt.Sprintf("<uuid of %s>", p["lif"])
		return Preview{
			Target: fmt.Sprintf("FC LIF %s on SVM %s of cluster %s", p["lif"], p["svm"], e.sys.Name),
			Calls:  []string{fmt.Sprintf(`PATCH /api/network/fc/interfaces/%s {"enabled":%t}`, lif, want)},
			Undo:   []string{fmt.Sprintf(`PATCH /api/network/fc/interfaces/%s {"enabled":<as before>}`, lif)},
		}, nil
	}
	return Preview{}, fmt.Errorf("gamelab: %s is not an ONTAP action", a.Kind)
}

func (e *ontapExec) Read(ctx context.Context, a Action) (State, error) {
	if err := validate(a, e.sys); err != nil {
		return nil, err
	}
	p := a.Params
	switch a.Kind {
	case "ontap-lun-qos":
		uuid, pol, err := e.lun(ctx, p["svm"], p["path"])
		if err != nil {
			return nil, err
		}
		puuid, err := e.policy(ctx, p["svm"], p["policy"])
		if err != nil {
			return nil, err
		}
		return State{"qos_policy": pol, "lun_uuid": uuid, "policy_existed": fmt.Sprint(puuid != "")}, nil
	case "ontap-lif-admin":
		_, en, err := e.lif(ctx, p["svm"], p["lif"])
		if err != nil {
			return nil, err
		}
		return State{"enabled": fmt.Sprint(en)}, nil
	}
	return nil, fmt.Errorf("gamelab: %s is not an ONTAP action", a.Kind)
}

func (e *ontapExec) Apply(ctx context.Context, a Action, _ State) error {
	if err := validate(a, e.sys); err != nil {
		return err
	}
	p := a.Params
	switch a.Kind {
	case "ontap-lun-qos":
		uuid, _, err := e.lun(ctx, p["svm"], p["path"])
		if err != nil {
			return err
		}
		puuid, err := e.policy(ctx, p["svm"], p["policy"])
		if err != nil {
			return err
		}
		if puuid == "" { // an Apply tried again reuses the policy it made
			body := map[string]any{"name": p["policy"], "svm": map[string]string{"name": p["svm"]},
				"fixed": map[string]any{"max_throughput_iops": atoi(p["iops"])}}
			if err := e.call(ctx, http.MethodPost, "/api/storage/qos/policies", body, nil); err != nil {
				return err
			}
		}
		return e.call(ctx, http.MethodPatch, "/api/storage/luns/"+url.PathEscape(uuid),
			map[string]any{"qos_policy": map[string]string{"name": p["policy"]}}, nil)
	case "ontap-lif-admin":
		uuid, _, err := e.lif(ctx, p["svm"], p["lif"])
		if err != nil {
			return err
		}
		return e.call(ctx, http.MethodPatch, "/api/network/fc/interfaces/"+url.PathEscape(uuid),
			map[string]any{"enabled": p["state"] == "up"}, nil)
	}
	return fmt.Errorf("gamelab: %s is not an ONTAP action", a.Kind)
}

// noPolicy: a LUN without a QoS policy (read as "", some releases say "none").
func noPolicy(s string) bool { return s == "" || s == "none" }

func (e *ontapExec) Undo(ctx context.Context, a Action, b State) error {
	if err := validate(a, e.sys); err != nil {
		return err
	}
	p := a.Params
	switch a.Kind {
	case "ontap-lun-qos":
		old := b["qos_policy"]
		if !noPolicy(old) && !reName.MatchString(old) {
			return fmt.Errorf("gamelab: the state before has an unexpected qos_policy %q", old)
		}
		existed, err := before(b, "policy_existed", reBool)
		if err != nil {
			return err
		}
		uuid, cur, err := e.lun(ctx, p["svm"], p["path"])
		if err != nil {
			return err
		}
		if cur != old && !(noPolicy(cur) && noPolicy(old)) {
			name := old
			if noPolicy(old) {
				name = "" // the documented way to leave a LUN with no QoS policy
			}
			if err := e.call(ctx, http.MethodPatch, "/api/storage/luns/"+url.PathEscape(uuid),
				map[string]any{"qos_policy": map[string]string{"name": name}}, nil); err != nil {
				return err
			}
		}
		if existed == "true" || p["policy"] == old {
			return nil // not the game's to delete
		}
		puuid, err := e.policy(ctx, p["svm"], p["policy"])
		if err != nil || puuid == "" {
			return err // already gone is fine
		}
		err = e.call(ctx, http.MethodDelete, "/api/storage/qos/policies/"+url.PathEscape(puuid), nil, nil)
		var se *ontapError
		if errors.As(err, &se) && se.status == http.StatusNotFound {
			return nil
		}
		return err
	case "ontap-lif-admin":
		en, err := before(b, "enabled", reBool)
		if err != nil {
			return err
		}
		uuid, cur, err := e.lif(ctx, p["svm"], p["lif"])
		if err != nil {
			return err
		}
		if fmt.Sprint(cur) == en {
			return nil
		}
		return e.call(ctx, http.MethodPatch, "/api/network/fc/interfaces/"+url.PathEscape(uuid),
			map[string]any{"enabled": en == "true"}, nil)
	}
	return fmt.Errorf("gamelab: %s is not an ONTAP action", a.Kind)
}

func (e *ontapExec) Same(ctx context.Context, a Action, b State) (bool, string, error) {
	if err := validate(a, e.sys); err != nil {
		return false, "", err
	}
	p := a.Params
	switch a.Kind {
	case "ontap-lun-qos":
		_, cur, err := e.lun(ctx, p["svm"], p["path"])
		if err != nil {
			return false, "", err
		}
		old := b["qos_policy"]
		if cur != old && !(noPolicy(cur) && noPolicy(old)) {
			return false, fmt.Sprintf("LUN %s has QoS policy %q, before it had %q", p["path"], cur, old), nil
		}
		if b["policy_existed"] != "true" && p["policy"] != old {
			puuid, err := e.policy(ctx, p["svm"], p["policy"])
			if err != nil {
				return false, "", err
			}
			if puuid != "" {
				return false, fmt.Sprintf("the game's QoS policy %s still exists", p["policy"]), nil
			}
		}
		return true, "", nil
	case "ontap-lif-admin":
		_, cur, err := e.lif(ctx, p["svm"], p["lif"])
		if err != nil {
			return false, "", err
		}
		if fmt.Sprint(cur) != b["enabled"] {
			return false, fmt.Sprintf("LIF %s enabled=%t, before it was %s", p["lif"], cur, b["enabled"]), nil
		}
		return true, "", nil
	}
	return false, "", fmt.Errorf("gamelab: %s is not an ONTAP action", a.Kind)
}

// lun finds one LUN: its uuid and QoS policy name ("" when none).
func (e *ontapExec) lun(ctx context.Context, svm, path string) (uuid, policy string, err error) {
	var r struct {
		Records []struct {
			UUID      string `json:"uuid"`
			QoSPolicy *struct {
				Name string `json:"name"`
			} `json:"qos_policy"`
		} `json:"records"`
	}
	q := url.Values{"svm.name": {svm}, "name": {path}, "fields": {"qos_policy,uuid"}}
	if err := e.call(ctx, http.MethodGet, "/api/storage/luns?"+q.Encode(), nil, &r); err != nil {
		return "", "", err
	}
	if len(r.Records) != 1 || r.Records[0].UUID == "" {
		return "", "", fmt.Errorf("gamelab: ONTAP %s: LUN %s on SVM %s not found (%d records)", e.sys.Name, path, svm, len(r.Records))
	}
	if r.Records[0].QoSPolicy != nil {
		policy = r.Records[0].QoSPolicy.Name
	}
	return r.Records[0].UUID, policy, nil
}

// policy is the uuid of QoS policy name on svm, "" when there is none.
func (e *ontapExec) policy(ctx context.Context, svm, name string) (string, error) {
	var r struct {
		Records []struct {
			UUID string `json:"uuid"`
		} `json:"records"`
	}
	q := url.Values{"svm.name": {svm}, "name": {name}, "fields": {"uuid"}}
	if err := e.call(ctx, http.MethodGet, "/api/storage/qos/policies?"+q.Encode(), nil, &r); err != nil {
		return "", err
	}
	if len(r.Records) == 0 {
		return "", nil
	}
	return r.Records[0].UUID, nil
}

// lif finds one FC LIF: its uuid and admin state.
func (e *ontapExec) lif(ctx context.Context, svm, name string) (string, bool, error) {
	var r struct {
		Records []struct {
			UUID    string `json:"uuid"`
			Enabled *bool  `json:"enabled"`
		} `json:"records"`
	}
	q := url.Values{"svm.name": {svm}, "name": {name}, "fields": {"enabled,uuid"}}
	if err := e.call(ctx, http.MethodGet, "/api/network/fc/interfaces?"+q.Encode(), nil, &r); err != nil {
		return "", false, err
	}
	if len(r.Records) != 1 || r.Records[0].Enabled == nil {
		return "", false, fmt.Errorf("gamelab: ONTAP %s: FC LIF %s on SVM %s not found", e.sys.Name, name, svm)
	}
	return r.Records[0].UUID, *r.Records[0].Enabled, nil
}

// ontapError is an ONTAP answer other than 2xx, with ONTAP's message.
type ontapError struct {
	method, path string
	status       int
	msg          string
}

func (e *ontapError) Error() string {
	return fmt.Sprintf("gamelab: ONTAP %s %s: HTTP %d: %s", e.method, e.path, e.status, e.msg)
}

// call sends one request (basic auth, JSON) with its own timeout, decodes a
// 2xx answer into out, and waits for the job of a 202 answer.
func (e *ontapExec) call(ctx context.Context, method, path string, body, out any) error {
	raw, status, err := e.send(ctx, method, path, body)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return &ontapError{method: method, path: stripQ(path), status: status, msg: ontapMessage(raw)}
	}
	if status == http.StatusAccepted {
		var j struct {
			Job struct {
				UUID string `json:"uuid"`
			} `json:"job"`
		}
		if json.Unmarshal(raw, &j) == nil && j.Job.UUID != "" {
			return e.waitJob(ctx, method, stripQ(path), j.Job.UUID)
		}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("gamelab: ONTAP %s %s: answer is not JSON: %v", method, stripQ(path), err)
		}
	}
	return nil
}

func (e *ontapExec) send(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.base+path, rd)
	if err != nil {
		return nil, 0, err
	}
	req.SetBasicAuth(e.sys.Username, e.sys.Password)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("gamelab: ONTAP %s %s %s: %v", e.sys.Name, method, stripQ(path), err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("gamelab: ONTAP %s %s %s: %v", e.sys.Name, method, stripQ(path), err)
	}
	return raw, resp.StatusCode, nil
}

// waitJob polls /api/cluster/jobs/{uuid} until success or failure, at most jobTimeout.
func (e *ontapExec) waitJob(ctx context.Context, method, path, uuid string) error {
	ctx, cancel := context.WithTimeout(ctx, jobTimeout)
	defer cancel()
	for {
		var j struct {
			State   string `json:"state"`
			Message string `json:"message"`
		}
		if err := e.call(ctx, http.MethodGet, "/api/cluster/jobs/"+url.PathEscape(uuid)+"?fields=state,message", nil, &j); err != nil {
			return err
		}
		switch j.State {
		case "success":
			return nil
		case "failure":
			return fmt.Errorf("gamelab: ONTAP %s %s: job %s failed: %s", method, path, uuid, j.Message)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("gamelab: ONTAP %s %s: job %s still %s after %s", method, path, uuid, j.State, jobTimeout)
		case <-time.After(jobPoll):
		}
	}
}

func ontapMessage(raw []byte) string {
	var r struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &r) == nil && r.Error.Message != "" {
		return r.Error.Message + " (code " + r.Error.Code + ")"
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func stripQ(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		return p[:i]
	}
	return p
}

// Test reads the cluster's name and version (GET /api/cluster): the
// Settings > Game lab connection test.
func (e *ontapExec) Test(ctx context.Context) (string, error) {
	var c struct {
		Name    string `json:"name"`
		Version struct {
			Full       string `json:"full"`
			Generation int    `json:"generation"`
			Major      int    `json:"major"`
			Minor      int    `json:"minor"`
		} `json:"version"`
	}
	if err := e.call(ctx, http.MethodGet, "/api/cluster?fields=name,version", nil, &c); err != nil {
		return "", err
	}
	v := c.Version
	out := fmt.Sprintf("ONTAP cluster %s, version %d.%d.%d", c.Name, v.Generation, v.Major, v.Minor)
	if v.Generation < 9 || (v.Generation == 9 && v.Major < 12) {
		out += ". Lab mode needs ONTAP 9.12 or later"
	}
	if c.Name != "" && !strings.EqualFold(c.Name, e.sys.Name) {
		out += fmt.Sprintf(". Note: the cluster calls itself %s; games name it %s, so the lab system's name should be %s", c.Name, e.sys.Name, c.Name)
	}
	return out, nil
}
