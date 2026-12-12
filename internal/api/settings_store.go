package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

// ErrSettingsConflict: someone saved in between; read again and retry.
// The screen fetches the settings again on a conflict: a tab whose section
// did not change keeps its unsaved edits, so reloading the page (which drops
// them) is not the advice.
// It is also incidents.ErrConflict (errors.Is), so the incident state, kept
// in the same stores, rereads and retries instead of failing the cycle or
// the Grafana webhook.
var ErrSettingsConflict error = settingsConflict{}

type settingsConflict struct{}

func (settingsConflict) Error() string {
	return "Someone else saved settings meanwhile. Check what this tab shows now and save again."
}

func (settingsConflict) Is(target error) bool { return target == incidents.ErrConflict }

// SettingsStore keeps the Settings overlay (SANset's own config, never a
// source's). Version is opaque: a hash or a Kubernetes resourceVersion.
type SettingsStore interface {
	Read(ctx context.Context) (data []byte, version string, err error)
	Write(ctx context.Context, data []byte, version string) (newVersion string, err error)
	Where() string // for the screen: "ConfigMap sanset/sanset-settings", "file …", "this browser tab"
}

func hashVersion(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// FileStore writes the overlay file directly (one node, or dev).
type FileStore struct {
	Path string
	mu   sync.Mutex
}

func (f *FileStore) Where() string { return "file " + f.Path }

func (f *FileStore) Read(context.Context) ([]byte, string, error) {
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, hashVersion(nil), nil
	}
	return b, hashVersion(b), err
}

func (f *FileStore) Write(ctx context.Context, data []byte, version string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, cur, err := f.Read(ctx); err != nil {
		return "", err
	} else if cur != version {
		return "", ErrSettingsConflict
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.Path), ".settings-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), f.Path); err != nil {
		return "", err
	}
	return hashVersion(data), nil
}

// MemStore keeps the overlay in memory (the browser demo).
type MemStore struct {
	mu   sync.Mutex
	data []byte
}

func (m *MemStore) Where() string { return "this browser tab only (demo)" }

func (m *MemStore) Read(context.Context) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data, hashVersion(m.data), nil
}

func (m *MemStore) Write(_ context.Context, data []byte, version string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if hashVersion(m.data) != version {
		return "", ErrSettingsConflict
	}
	m.data = append([]byte(nil), data...)
	return hashVersion(data), nil
}

// ConfigMapStore keeps the overlay in one key of one ConfigMap, through the
// Kubernetes API with the pod's service account (a Role allows get and
// update on that ConfigMap only). Every SANset pod mounts it and picks a
// change up within about a minute.
type ConfigMapStore struct {
	APIServer, Namespace, Name, Key string
	Token                           func() (string, error)
	Client                          *http.Client
}

// InClusterConfigMap builds a ConfigMapStore from the pod's service account.
func InClusterConfigMap(namespace, name, key string) (*ConfigMapStore, error) {
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount/"
	ca, err := os.ReadFile(sa + "ca.crt")
	if err != nil {
		return nil, fmt.Errorf("settings: not in Kubernetes (%w); leave api.settings.configmap empty to write the file", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	if namespace == "" {
		b, err := os.ReadFile(sa + "namespace")
		if err != nil {
			return nil, err
		}
		namespace = strings.TrimSpace(string(b))
	}
	return &ConfigMapStore{
		APIServer: "https://" + os.Getenv("KUBERNETES_SERVICE_HOST") + ":" + os.Getenv("KUBERNETES_SERVICE_PORT"),
		Namespace: namespace, Name: name, Key: key,
		Token: func() (string, error) {
			b, err := os.ReadFile(sa + "token")
			return strings.TrimSpace(string(b)), err
		},
		Client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}},
	}, nil
}

func (c *ConfigMapStore) Where() string { return "ConfigMap " + c.Namespace + "/" + c.Name }

type configMap struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string `json:"name"`
		Namespace       string `json:"namespace"`
		ResourceVersion string `json:"resourceVersion,omitempty"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

func (c *ConfigMapStore) url() string {
	return c.APIServer + "/api/v1/namespaces/" + url.PathEscape(c.Namespace) + "/configmaps/" + url.PathEscape(c.Name)
}

func (c *ConfigMapStore) do(ctx context.Context, method string, body []byte) (*configMap, int, error) {
	return c.doType(ctx, method, "application/json", body)
}

func (c *ConfigMapStore) doType(ctx context.Context, method, ctype string, body []byte) (*configMap, int, error) {
	tok, err := c.Token()
	if err != nil {
		return nil, 0, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(), rd)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", ctype)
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
	var cm configMap
	if err := json.Unmarshal(b, &cm); err != nil {
		return nil, resp.StatusCode, err
	}
	return &cm, resp.StatusCode, nil
}

// Read returns the key's content and a version that is a hash of that
// content, not the ConfigMap's resourceVersion: that one changes when ANY key
// of the ConfigMap is written (incident or investigation state shares it), so
// every such write made a Settings save fail with a conflict nobody caused.
func (c *ConfigMapStore) Read(ctx context.Context) ([]byte, string, error) {
	cm, _, err := c.do(ctx, http.MethodGet, nil)
	if err != nil {
		return nil, "", err
	}
	b := []byte(cm.Data[c.Key])
	return b, hashVersion(b), nil
}

func (c *ConfigMapStore) Write(ctx context.Context, data []byte, version string) (string, error) {
	// The PUT carries the resourceVersion just read, so a write to another key
	// between the GET and the PUT (409) is retried against the new state; only
	// a change of this key's own content is a conflict.
	for try := 0; try < 4; try++ {
		cm, _, err := c.do(ctx, http.MethodGet, nil)
		if err != nil {
			return "", err
		}
		if hashVersion([]byte(cm.Data[c.Key])) != version {
			return "", ErrSettingsConflict
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[c.Key] = string(data)
		if err := checkCMRoom(c.Where(), c.Key, cm.Data); err != nil {
			return "", err // refused here, not by the API server's opaque 413/500
		}
		cm.APIVersion, cm.Kind = "v1", "ConfigMap"
		body, _ := json.Marshal(cm)
		_, code, err := c.do(ctx, http.MethodPut, body)
		if code == http.StatusConflict {
			continue
		}
		if err != nil {
			return "", err
		}
		return hashVersion(data), nil
	}
	return "", ErrSettingsConflict
}
