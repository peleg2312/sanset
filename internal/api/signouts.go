package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

// SignoutConfigMap is the shared sign-out list (auth.RevokeStore) in a
// ConfigMap: one key per signed-out session id, its value the session's
// unix expiry. Adds and removals are JSON merge patches of single keys, so
// replicas never overwrite each other's entries and need no read-modify-write.
// The api's Role allows get and patch on this one ConfigMap.
type SignoutConfigMap struct{ CM *ConfigMapStore }

func (s SignoutConfigMap) Revoked(ctx context.Context) (map[string]int64, error) {
	cm, _, err := s.CM.do(ctx, http.MethodGet, nil)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(cm.Data))
	for k, v := range cm.Data {
		if exp, err := strconv.ParseInt(v, 10, 64); err == nil {
			out[k] = exp
		}
	}
	return out, nil
}

func (s SignoutConfigMap) patch(ctx context.Context, data map[string]any) error {
	body, _ := json.Marshal(map[string]any{"data": data})
	_, _, err := s.CM.doType(ctx, http.MethodPatch, "application/merge-patch+json", body)
	return err
}

func (s SignoutConfigMap) Revoke(ctx context.Context, ids map[string]int64) error {
	d := make(map[string]any, len(ids))
	for k, v := range ids {
		d[k] = strconv.FormatInt(v, 10)
	}
	return s.patch(ctx, d)
}

func (s SignoutConfigMap) Forget(ctx context.Context, ids []string) error {
	d := make(map[string]any, len(ids))
	for _, k := range ids {
		d[k] = nil
	}
	return s.patch(ctx, d)
}

func (s SignoutConfigMap) String() string {
	return fmt.Sprintf("ConfigMap %s/%s", s.CM.Namespace, s.CM.Name)
}
