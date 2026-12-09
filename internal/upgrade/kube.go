package upgrade

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// kube talks to the cluster through `k3s kubectl`, so the agent needs no
// client library and uses the node's own admin kubeconfig.
type kube struct {
	run Runner
	k3s string
	ns  string
}

func (k *kube) kubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return k.run.Run(ctx, stdin, k.k3s, append([]string{"kubectl"}, args...)...)
}

func (k *kube) getJSON(ctx context.Context, v any, args ...string) (found bool, err error) {
	out, err := k.kubectl(ctx, nil, append(args, "-o", "json")...)
	if err != nil {
		return false, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return false, nil // --ignore-not-found
	}
	return true, json.Unmarshal(out, v)
}

// kubeNode is the part of a Node object the agent reads.
type kubeNode struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		Addresses []struct {
			Type    string `json:"type"`
			Address string `json:"address"`
		} `json:"addresses"`
		NodeInfo struct {
			KubeletVersion string `json:"kubeletVersion"`
		} `json:"nodeInfo"`
	} `json:"status"`
}

func (n *kubeNode) Name() string { return n.Metadata.Name }

func (n *kubeNode) Ready() bool {
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

func (n *kubeNode) InternalIP() string {
	for _, a := range n.Status.Addresses {
		if a.Type == "InternalIP" {
			return a.Address
		}
	}
	return ""
}

func (k *kube) nodes(ctx context.Context) ([]kubeNode, error) {
	var l struct {
		Items []kubeNode `json:"items"`
	}
	if _, err := k.getJSON(ctx, &l, "get", "nodes"); err != nil {
		return nil, err
	}
	return l.Items, nil
}

func (k *kube) node(ctx context.Context, name string) (*kubeNode, error) {
	var n kubeNode
	if _, err := k.getJSON(ctx, &n, "get", "node", name); err != nil {
		return nil, err
	}
	return &n, nil
}

// kubePod is the part of a Pod object the agent reads.
type kubePod struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		NodeName   string `json:"nodeName"`
		Containers []struct {
			Name  string `json:"name"`
			Image string `json:"image"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		ContainerStatuses []struct {
			Name  string `json:"name"`
			State struct {
				Waiting *struct {
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"waiting"`
			} `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

// stuck says why a container cannot start, when Kubernetes says so: an image
// that cannot be pulled from the registry or the node's containerd
// (ErrImagePull, ImagePullBackOff, ErrImageNeverPull), a bad config
// (CreateContainerConfigError: a missing Secret or ConfigMap), a crash loop.
// "" while it is only starting (ContainerCreating, PodInitializing).
func (p *kubePod) stuck() string {
	for _, c := range p.Status.ContainerStatuses {
		w := c.State.Waiting
		if w == nil {
			continue
		}
		switch w.Reason {
		case "ErrImagePull", "ImagePullBackOff", "ErrImageNeverPull", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "CrashLoopBackOff":
			msg := strings.Join(strings.Fields(w.Message), " ")
			if len(msg) > 200 {
				msg = msg[:200] + "..."
			}
			if msg != "" {
				return c.Name + ": " + w.Reason + " (" + msg + ")"
			}
			return c.Name + ": " + w.Reason
		}
	}
	return ""
}

func (p *kubePod) Ready() bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// done is a finished Job pod: not part of "every pod ready".
func (p *kubePod) done() bool { return p.Status.Phase == "Succeeded" }

func (k *kube) pods(ctx context.Context, release string) ([]kubePod, error) {
	var l struct {
		Items []kubePod `json:"items"`
	}
	if _, err := k.getJSON(ctx, &l, "get", "pods", "-n", k.ns, "-l", "app.kubernetes.io/instance="+release); err != nil {
		return nil, err
	}
	return l.Items, nil
}

type kubeConfigMap struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels,omitempty"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// configMap returns a ConfigMap's data; nil, nil when it does not exist.
func (k *kube) configMap(ctx context.Context, name string) (map[string]string, error) {
	var cm kubeConfigMap
	found, err := k.getJSON(ctx, &cm, "get", "configmap", name, "-n", k.ns, "--ignore-not-found")
	if err != nil || !found {
		return nil, err
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	return cm.Data, nil
}

// applyConfigMap writes a whole ConfigMap. Server-side apply keeps no
// last-applied copy, so the object stays half the size.
func (k *kube) applyConfigMap(ctx context.Context, name string, data map[string]string) error {
	var cm kubeConfigMap
	cm.APIVersion, cm.Kind = "v1", "ConfigMap"
	cm.Metadata.Name, cm.Metadata.Namespace = name, k.ns
	cm.Metadata.Labels = map[string]string{"app.kubernetes.io/part-of": "sanset"}
	cm.Data = data
	b, err := json.Marshal(cm)
	if err != nil {
		return err
	}
	_, err = k.kubectl(ctx, b, "apply", "--server-side", "--force-conflicts", "--field-manager=sanset-upgrade", "-f", "-")
	return err
}

func (k *kube) secretKey(ctx context.Context, name, key string) (string, error) {
	var s struct {
		Data map[string]string `json:"data"`
	}
	found, err := k.getJSON(ctx, &s, "get", "secret", name, "-n", k.ns, "--ignore-not-found")
	if err != nil {
		return "", err
	}
	if !found || s.Data[key] == "" {
		return "", fmt.Errorf("secret %s has no %s", name, key)
	}
	v, err := base64.StdEncoding.DecodeString(s.Data[key])
	if err != nil {
		return "", fmt.Errorf("secret %s: %w", name, err)
	}
	return strings.TrimSpace(string(v)), nil
}

func (k *kube) etcdReady(ctx context.Context) error {
	out, err := k.kubectl(ctx, nil, "get", "--raw", "/readyz/etcd")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != "ok" {
		return fmt.Errorf("etcd: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// kubeLease is a coordination.k8s.io Lease.
type kubeLease struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string `json:"name"`
		Namespace       string `json:"namespace"`
		ResourceVersion string `json:"resourceVersion,omitempty"`
	} `json:"metadata"`
	Spec struct {
		HolderIdentity       string `json:"holderIdentity,omitempty"`
		LeaseDurationSeconds int    `json:"leaseDurationSeconds,omitempty"`
		RenewTime            string `json:"renewTime,omitempty"`
	} `json:"spec"`
}

const microTime = "2006-01-02T15:04:05.000000Z07:00"

func (l *kubeLease) expired(now time.Time) bool {
	if l.Spec.HolderIdentity == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, l.Spec.RenewTime)
	if err != nil {
		return true
	}
	return now.After(t.Add(time.Duration(l.Spec.LeaseDurationSeconds) * time.Second))
}

func (k *kube) lease(ctx context.Context, name string) (*kubeLease, error) {
	var l kubeLease
	found, err := k.getJSON(ctx, &l, "get", "lease", name, "-n", k.ns, "--ignore-not-found")
	if err != nil || !found {
		return nil, err
	}
	return &l, nil
}

// ErrLocked is returned when another node holds the upgrade lock.
var ErrLocked = errors.New("an upgrade is already running")

// lock takes or renews the Lease for holder. Replace carries the
// resourceVersion it read, so two nodes racing cannot both win.
func (k *kube) lock(ctx context.Context, name, holder string, d time.Duration) error {
	cur, err := k.lease(ctx, name)
	if err != nil {
		return err
	}
	now := time.Now()
	if cur != nil && cur.Spec.HolderIdentity != holder && !cur.expired(now) {
		return fmt.Errorf("%w on %s", ErrLocked, holderNode(cur.Spec.HolderIdentity))
	}
	var l kubeLease
	l.APIVersion, l.Kind = "coordination.k8s.io/v1", "Lease"
	l.Metadata.Name, l.Metadata.Namespace = name, k.ns
	l.Spec.HolderIdentity = holder
	l.Spec.LeaseDurationSeconds = max(1, int(d/time.Second))
	l.Spec.RenewTime = now.UTC().Format(microTime)
	verb := "create"
	if cur != nil {
		verb = "replace"
		l.Metadata.ResourceVersion = cur.Metadata.ResourceVersion
	}
	b, _ := json.Marshal(l)
	if _, err := k.kubectl(ctx, b, verb, "-f", "-"); err != nil {
		return fmt.Errorf("%w (lock: %v)", ErrLocked, err)
	}
	return nil
}

// unlock frees the Lease if its holder matches.
func (k *kube) unlock(ctx context.Context, name string, mine func(holder string) bool) error {
	cur, err := k.lease(ctx, name)
	if err != nil || cur == nil || !mine(cur.Spec.HolderIdentity) {
		return err
	}
	_, err = k.kubectl(ctx, nil, "delete", "lease", name, "-n", k.ns, "--ignore-not-found")
	return err
}

// A run holds the upgrade lock as "<node>#<run id>", so a finished run
// never frees the lock of the next run on the same node.
func holderID(node string) string { return node + "#" + randHex(4) }

func holderNode(h string) string {
	n, _, _ := strings.Cut(h, "#")
	return n
}
