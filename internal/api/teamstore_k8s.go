package api

// One shard of the team store in Kubernetes (docs/triage.md): a ConfigMap
// <release>-team-<n> that the api makes itself on first use, so it is not
// a Helm resource and helm rollback or upgrade never writes an old copy
// over it. Writes carry the resourceVersion just read: two replicas saving
// at once get a 409 and the later one reads again and retries.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// TeamConfigMap keeps one shard in one key of its own ConfigMap. Version is
// the ConfigMap's resourceVersion ("" while it does not exist).
type TeamConfigMap struct {
	CM     *ConfigMapStore // API server, namespace, name, key, token, client
	Labels map[string]string
}

// teamCMKey is the data key in every shard ConfigMap.
const teamCMKey = "team.json"

// NewTeamConfigMaps builds the shard stores <prefix>-team-0 ... from the
// pod's service account.
func NewTeamConfigMaps(namespace, prefix string) ([]SettingsStore, error) {
	out := make([]SettingsStore, teamShards)
	for i := range out {
		cm, err := InClusterConfigMap(namespace, teamShardName(prefix, i), teamCMKey)
		if err != nil {
			return nil, err
		}
		out[i] = &TeamConfigMap{CM: cm, Labels: map[string]string{
			"app.kubernetes.io/name": "sanset", "app.kubernetes.io/part-of": "sanset", "sanset.io/state": "team"}}
	}
	return out, nil
}

// teamShardName is the ConfigMap of shard i: <release>-team-<i>.
func teamShardName(prefix string, i int) string { return fmt.Sprintf("%s-team-%d", prefix, i) }

func (t *TeamConfigMap) Where() string { return "ConfigMap " + t.CM.Namespace + "/" + t.CM.Name }

type teamCMObj struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion,omitempty"`
		Labels          map[string]string `json:"labels,omitempty"`
		Annotations     map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

func (t *TeamConfigMap) req(ctx context.Context, method, u string, body []byte) (*teamCMObj, int, error) {
	c := t.CM
	tok, err := c.Token()
	if err != nil {
		return nil, 0, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return nil, resp.StatusCode, fmt.Errorf("configmap %s: %s: %s", c.Name, resp.Status, strings.TrimSpace(string(b)))
	}
	var cm teamCMObj
	if err := json.Unmarshal(b, &cm); err != nil {
		return nil, resp.StatusCode, err
	}
	return &cm, resp.StatusCode, nil
}

func (t *TeamConfigMap) coll() string {
	return t.CM.APIServer + "/api/v1/namespaces/" + url.PathEscape(t.CM.Namespace) + "/configmaps"
}

// Read returns the shard and the ConfigMap's resourceVersion; a missing
// ConfigMap is an empty shard with version "".
func (t *TeamConfigMap) Read(ctx context.Context) ([]byte, string, error) {
	cm, code, err := t.req(ctx, http.MethodGet, t.CM.url(), nil)
	if code == http.StatusNotFound {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return []byte(cm.Data[teamCMKey]), cm.Metadata.ResourceVersion, nil
}

// Write creates the ConfigMap (version "") or replaces it at version; a
// 409 (someone wrote in between, or made it first) is ErrSettingsConflict.
func (t *TeamConfigMap) Write(ctx context.Context, data []byte, version string) (string, error) {
	var obj teamCMObj
	obj.APIVersion, obj.Kind = "v1", "ConfigMap"
	obj.Metadata.Name, obj.Metadata.Namespace = t.CM.Name, t.CM.Namespace
	obj.Metadata.Labels = t.Labels
	obj.Metadata.Annotations = map[string]string{"sanset.io/what": "SANset team state (docs/triage.md); written by the api, not Helm"}
	obj.Data = map[string]string{teamCMKey: string(data)}
	if err := checkCMRoom(t.Where(), teamCMKey, obj.Data); err != nil {
		return "", err
	}
	method, u := http.MethodPut, t.CM.url()
	if version == "" {
		method, u = http.MethodPost, t.coll()
	} else {
		obj.Metadata.ResourceVersion = version
	}
	body, _ := json.Marshal(obj)
	cm, code, err := t.req(ctx, method, u, body)
	if code == http.StatusConflict || (version != "" && code == http.StatusNotFound) {
		return "", ErrSettingsConflict
	}
	if err != nil {
		return "", err
	}
	return cm.Metadata.ResourceVersion, nil
}
