// Package ocp reads persistent volumes and the pods that use them from an
// OpenShift (Kubernetes) API with a read-only service account token. It turns
// each PV into the device it lives on: a PowerMax NAA (csi-powermax), a
// PowerFlex volume (csi-vxflexos) or a static FC WWID, so the topology can
// tell whether a LUN backs a PVC.
package ocp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
)

// Client talks to one cluster's API server.
type Client struct {
	src    config.Source
	http   *httpx.Client
	thanos *httpx.Client // nil: no PVC fullness (pvcstats.go)
	oauth  *oauthSession // nil: the password is a service account token
	// podSelOff: unix seconds until which the pod list is asked without the
	// field selector (this API server or proxy refused it).
	podSelOff atomic.Int64
	// nodes: the last node list and when it was read: nodes change seldom,
	// so they are listed once an hour, not every inventory read.
	nodesMu  sync.Mutex
	nodes    []Node
	nodesAt  time.Time
	nodesErr bool // the last node list failed other than refused (kept nodes stay)
}

// New builds a client. The token is the source's password (file or env).
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	var err error
	var auth func(*http.Request)
	var thanosRT http.RoundTripper = transport
	if src.OCPUserSignIn() {
		// User name + password: the OAuth token is put on each call by the
		// transport (it signs in, renews, and signs in again on a 401).
		base, err := baseTransport(src, transport)
		if err != nil {
			return c, err
		}
		oauthRT, err := oauthTransport(src, transport)
		if err != nil {
			return c, err
		}
		c.oauth = newOAuthSession(src, oauthRT, base)
		transport, auth = &authRT{next: base, o: c.oauth}, func(*http.Request) {}
		if src.OCP.ThanosTokenFile == "" && src.OCP.ThanosTokenEnv == "" {
			thanosRT = &authRT{next: base, o: c.oauth} // the same token; no static Thanos token set
		}
	} else {
		auth = func(r *http.Request) {
			tok, _ := src.Password() // read per request: a rotated token is picked up
			r.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:   src.Budget.RetryCount(),
		Auth:      auth,
		Transport: transport,
		// A 410 Gone Status carries the fresh continue token before its
		// long message; a long namespace/pod key makes the token past 512 bytes.
		ErrorBodyLimit: 4096,
	})
	if err != nil {
		return c, err
	}
	c.thanos, err = newThanos(src, thanosRT)
	return c, err
}

// baseTransport is the API server's TLS transport (src's CA), or the one a test passes.
func baseTransport(src config.Source, given http.RoundTripper) (http.RoundTripper, error) {
	if given != nil {
		return given, nil
	}
	return httpx.NewTransport(httpx.Options{CAFile: src.CAFile, TLSServerName: src.TLSServerName, InsecureSkipVerify: src.InsecureSkipVerify})
}

// oauthTransport is the OAuth route's: its own CA when oauth_ca_file is set
// (the ingress CA), else the API server's.
func oauthTransport(src config.Source, given http.RoundTripper) (http.RoundTripper, error) {
	if given != nil {
		return given, nil
	}
	return httpx.NewTransport(httpx.Options{CAFile: cmp.Or(src.OCP.OAuthCAFile, src.CAFile), InsecureSkipVerify: src.InsecureSkipVerify})
}

// PV is one persistent volume and the device behind it.
type PV struct {
	Name         string `json:"name"`
	Claim        string `json:"claim,omitempty"` // namespace/name
	StorageClass string `json:"storage_class,omitempty"`
	Driver       string `json:"driver,omitempty"`
	Handle       string `json:"handle,omitempty"`
	SizeBytes    int64  `json:"size_bytes,omitempty"`
	Phase        string `json:"phase,omitempty"`
	NAA          string `json:"naa,omitempty"` // PowerMax or static FC device
	// RemoteNAA: the other side of an SRDF Metro / replicated PowerMax PV
	// (from its CSI handle), kept for reference.
	RemoteNAA string `json:"remote_naa,omitempty"`
	// PMArray, PMDev (and the Remote pair): the handle's array serial and
	// device id when the serial is short (not 12 digits); the NAA is made
	// at build time from the one known array it ends. See ResolveShort.
	PMArray, PMDev, PMRemoteArray, PMRemoteDev string `json:",omitempty"`
	PFSystem                                   string `json:"pf_system,omitempty"` // PowerFlex system id
	PFVolume                                   string `json:"pf_volume,omitempty"` // PowerFlex volume id
	// Trident (NetApp ONTAP): the FlexVol Trident made for the PV (volumeAttributes
	// internalName, "trident_pvc_..."), and "block" (ontap-san: NVMe namespace or
	// LUN inside that FlexVol) or "file" (ontap-nas).
	ONTAPVolume string `json:"ontap_volume,omitempty"`
	// ONTAPLUN: for ontap-san-economy the internalName is the LUN's name inside
	// a shared FlexVol (trident_lun_pool_*); the topology build finds the LUN
	// by name and sets the real FlexVol.
	ONTAPLUN string `json:"ontap_lun,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	// VAST (csi.vastdata.com NFS, block.csi.vastdata.com NVMe/TCP): see vast.go.
	VAST *VASTRef `json:"vast,omitempty"`
	Pods []string `json:"pods,omitempty"` // namespace/name of pods mounting the claim
	// Nodes: the nodes the pods mounting the claim run on (spec.nodeName), sorted.
	Nodes []string `json:"nodes,omitempty"`
}

// Inventory is one cluster's PVs; saved hourly as JSON next to topology.db.
type Inventory struct {
	Cluster   string    `json:"cluster"` // source name
	Collected time.Time `json:"collected"`
	PVs       []PV      `json:"pvs"`
	Pods      int       `json:"pods"` // pods listed, for the probe
	// PodsErr: the pod list failed (e.g. 403: the account may read PVs but
	// not pods). The PVs are kept; the collector carries the pod links of
	// the last read over (Collector.carryPods). Not saved.
	PodsErr string `json:"-"`
	// PodsUnread: pods could not be listed and no earlier read had them, so
	// no PV's pods are known (the page must not say "no pod mounts it").
	PodsUnread bool `json:"pods_unread,omitempty"`
	// Nodes: the cluster's nodes (name, addresses, CSI node ids), to tell
	// which PowerFlex SDC runs on which node. Best effort: a refused node
	// list leaves it empty (noted).
	Nodes []Node `json:"nodes,omitempty"`
	// NodesFresh: Nodes were listed in this read (not the hourly cache). Not saved.
	NodesFresh bool `json:"-"`
	// NodeLUNs: which node reaches which SAN device on how many paths, and
	// whether multipath holds it (nodedisk.go; hourly, with a Thanos URL).
	NodeLUNs []NodeLUN `json:"node_luns,omitempty"`
	// NodeLUNsRead: NodeLUNs came from Thanos (in this read or carried from the last).
	NodeLUNsRead bool `json:"node_luns_read,omitempty"`
	// StaleAttach: "node|pv" -> when the PV was first seen attached to a node
	// where none of its pods runs (nodedisk.go staleAttach).
	StaleAttach map[string]time.Time `json:"stale_attach,omitempty"`
	// Problems are plain lines about items left out or read another way
	// (for the source's problems and the probe). Not saved.
	Problems []string `json:"-"`
}

// Hash is stable for the same content.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes dir/ocp-<cluster>.json atomically.
func (inv *Inventory) Save(dir string) error {
	return sources.SaveJSON(dir, "ocp-"+inv.Cluster+".json", inv)
}

// LoadDir reads every saved cluster inventory in dir.
func LoadDir(dir string) ([]*Inventory, error) {
	// One unreadable file is left out and reported, not the whole build.
	return sources.LoadJSONFiles[Inventory](dir, "ocp-", config.TypeOCP, nil)
}

type listMeta struct {
	Continue string `json:"continue"`
}

type pvItem struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Capacity         map[string]string `json:"capacity"`
		StorageClassName string            `json:"storageClassName"`
		ClaimRef         *struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"claimRef"`
		CSI *struct {
			Driver           string            `json:"driver"`
			VolumeHandle     string            `json:"volumeHandle"`
			FSType           string            `json:"fsType"`
			VolumeAttributes map[string]string `json:"volumeAttributes"`
		} `json:"csi"`
		VolumeMode   string   `json:"volumeMode"`
		MountOptions []string `json:"mountOptions"`
		FC           *struct {
			WWIDs []string `json:"wwids"`
		} `json:"fc"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type podItem struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
		Volumes  []struct {
			Name string `json:"name"`
			PVC  *struct {
				ClaimName string `json:"claimName"`
			} `json:"persistentVolumeClaim"`
			// A generic ephemeral volume: its claim is "<pod>-<volume>".
			Ephemeral *struct{} `json:"ephemeral"`
		} `json:"volumes"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// PodFieldSelector leaves finished pods out of the pod list.
const PodFieldSelector = "status.phase!=Succeeded,status.phase!=Failed"

// PageSize is the list chunk (the API server's limit/continue paging).
const PageSize = 500

// MaxPages bounds one list (PageSize items a page): far above any real
// cluster, so a server that never ends a list cannot keep us calling.
const MaxPages = 2000

// MaxExpired bounds how often one list goes on with the fresh token of a
// 410 Gone. A list that expires again and again (pages read slower than
// etcd compacts, an API server under load) then starts over once, and a
// second failure ends it: never a call per page until MaxPages.
const MaxExpired = 5

// goneContinue finds the continue token a 410 Gone Status carries
// ("metadata":{"continue":"..."}); the body may be cut, so no JSON decode.
var goneContinue = regexp.MustCompile(`"continue"\s*:\s*"([^"]+)"`)

// list reads every page, then hands the items to each. A continue token
// expires after about five minutes (etcd compaction) and the API server
// answers 410 Gone with a fresh token in its Status: the list goes on with
// that one (the rest is from a newer snapshot, fine for an hourly
// inventory, and no page is read twice). A 410 without a token starts the
// list over once, as client-go does. A continue token answered twice (a
// proxy that drops the parameter) or a list past MaxPages ends the list
// with an error instead of calling until the deadline. note gets plain
// lines for the problems list (may be nil).
func list[T any](ctx context.Context, c *Client, path string, fieldSelector string, each func(T), note func(string)) error {
	var items []T
	cont, restarted := "", false
	seen := map[string]bool{}
	expired := 0
	for pages := 0; ; pages++ {
		if pages >= MaxPages {
			return fmt.Errorf("%s: more than %d pages, list stopped", path, MaxPages)
		}
		q := url.Values{"limit": {strconv.Itoa(PageSize)}}
		if fieldSelector != "" {
			q.Set("fieldSelector", fieldSelector)
		}
		if cont != "" {
			q.Set("continue", cont)
		}
		var page struct {
			Metadata listMeta `json:"metadata"`
			Items    []T      `json:"items"`
		}
		if err := c.http.GetJSON(ctx, path+"?"+q.Encode(), &page); err != nil {
			var se *httpx.StatusError
			if cont != "" && errors.As(err, &se) && se.Code == http.StatusGone {
				if m := goneContinue.FindStringSubmatch(se.Body); m != nil && !seen[m[1]] && expired < MaxExpired {
					expired++
					seen[m[1]], cont = true, m[1]
					continue
				}
				if !restarted {
					items, cont, restarted = nil, "", true
					clear(seen)
					continue
				}
			}
			return err
		}
		items = append(items, page.Items...)
		if page.Metadata.Continue == "" {
			break
		}
		if seen[page.Metadata.Continue] {
			return fmt.Errorf("%s: the API server answered continue token %.20q twice (a proxy dropping the continue parameter?), list stopped", path, page.Metadata.Continue)
		}
		cont = page.Metadata.Continue
		seen[cont] = true
	}
	if expired > 0 && note != nil {
		note(fmt.Sprintf("%s: continue token expired %d time(s) mid-list (410 Gone): went on with the token the API server gave", path, expired))
	}
	for _, it := range items {
		each(it)
	}
	return nil
}

// Node is one OpenShift node: its name, every address (InternalIP,
// Hostname, ExternalIP) and the CSI node ids from the
// csi.volume.kubernetes.io/nodeid annotation (driver -> id; for
// csi-vxflexos the id is the node's SDC GUID).
type Node struct {
	Name  string            `json:"name"`
	Addrs []string          `json:"addrs,omitempty"`
	CSI   map[string]string `json:"csi,omitempty"`
	// Taints: spec.taints as key=value:effect (same nodes list).
	Taints []string `json:"taints,omitempty"`
	// Attached: status.volumesAttached names ("kubernetes.io/csi/<driver>^<handle>").
	Attached []string `json:"attached,omitempty"`
	// NotReady: the Ready condition is not True.
	NotReady bool `json:"not_ready,omitempty"`
}

type nodeItem struct {
	Metadata struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Taints []struct {
			Key    string `json:"key"`
			Value  string `json:"value"`
			Effect string `json:"effect"`
		} `json:"taints"`
	} `json:"spec"`
	Status struct {
		Addresses []struct {
			Type    string `json:"type"`
			Address string `json:"address"`
		} `json:"addresses"`
		VolumesAttached []struct {
			Name string `json:"name"`
		} `json:"volumesAttached"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// nodesKeepFor is how long the last good node list stands in for a node list
// that keeps failing. Past it the nodes are dropped: after hours of failures
// (token revoked, API gone) old nodes would match SDCs to nodes that may be
// gone, forever.
const nodesKeepFor = 6 * time.Hour

// readNodes lists the nodes (paged). A refused list (403: no RBAC for
// nodes) is a note, never a failed read.
func (c *Client) readNodes(ctx context.Context, inv *Inventory, note func(string)) {
	c.nodesMu.Lock()
	defer c.nodesMu.Unlock()
	if !c.nodesAt.IsZero() && time.Since(c.nodesAt) < time.Hour {
		inv.Nodes = c.nodes
		return
	}
	last := c.nodes
	defer func() {
		// A failed list (timeout, 503) keeps the nodes of the last good one
		// and asks again next read: dropping them for an hour flipped the
		// inventory hash twice and unmatched every SDC meanwhile. A refused
		// list (403) with no earlier nodes is remembered as empty.
		if len(inv.Nodes) == 0 && len(last) > 0 && c.nodesErr && time.Since(c.nodesAt) < nodesKeepFor {
			inv.Nodes = last
			return
		}
		c.nodes, c.nodesAt = inv.Nodes, time.Now()
	}()
	c.nodesErr = false
	inv.NodesFresh = true
	err := list(ctx, c, "/api/v1/nodes", "", func(it nodeItem) {
		n := Node{Name: it.Metadata.Name}
		for _, a := range it.Status.Addresses {
			if a.Address != "" {
				n.Addrs = append(n.Addrs, a.Address)
			}
		}
		if raw := it.Metadata.Annotations["csi.volume.kubernetes.io/nodeid"]; raw != "" {
			var m map[string]string
			if json.Unmarshal([]byte(raw), &m) == nil {
				n.CSI = m
			}
		}
		for _, t := range it.Spec.Taints {
			x := t.Key
			if t.Value != "" {
				x += "=" + t.Value
			}
			n.Taints = append(n.Taints, x+":"+t.Effect)
		}
		for _, a := range it.Status.VolumesAttached {
			n.Attached = append(n.Attached, a.Name)
		}
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" {
				n.NotReady = c.Status != "True"
			}
		}
		inv.Nodes = append(inv.Nodes, n)
	}, note)
	if err != nil {
		// A cut-off list is partial: never cached as the node list.
		inv.Nodes, c.nodesErr, inv.NodesFresh = nil, !forbidden(err), false
	}
	if err != nil && ctx.Err() == nil {
		note("nodes cannot be listed (" + httpx.Why(err) + "): PowerFlex SDCs on this cluster's nodes are not matched to nodes (RBAC: get/list nodes)")
	}
}

// ReadInventory lists PVs and pods (paged) and links pods to their PVs.
func (c *Client) ReadInventory(ctx context.Context, now time.Time) (*Inventory, error) {
	inv := &Inventory{Cluster: c.src.Name, Collected: now}
	byClaim := map[string]int{}
	note := func(s string) { inv.Problems = append(inv.Problems, s) }
	var badSize []string
	badWWID := 0
	// Storage classes (one small call): the Trident backend type tells SAN
	// from NAS when a PV has no protocol attribute. Refused (403) or broken:
	// noted, the PVs are read without it.
	classes, cerr := c.storageClasses(ctx)
	if cerr != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("list storageclasses: %w", cerr)
		}
		note("storage classes cannot be listed (" + httpx.Why(cerr) + "): Trident SAN or NAS read from the PVs alone")
	}
	unresolved := map[string][]string{} // driver kind -> handles with no device
	err := list(ctx, c, "/api/v1/persistentvolumes", "", func(it pvItem) {
		pv := PV{Name: it.Metadata.Name, StorageClass: it.Spec.StorageClassName, Phase: it.Status.Phase}
		if r := it.Spec.ClaimRef; r != nil {
			pv.Claim = r.Namespace + "/" + r.Name
		}
		if q := it.Spec.Capacity["storage"]; q != "" {
			var ok bool
			if pv.SizeBytes, ok = parseQuantityOK(q); !ok {
				badSize = append(badSize, q)
			}
		}
		if csi := it.Spec.CSI; csi != nil {
			pv.Driver, pv.Handle = csi.Driver, csi.VolumeHandle
			if kind := resolve(&pv, csi.VolumeAttributes, pvHints{class: classes[pv.StorageClass], volumeMode: it.Spec.VolumeMode,
				fsType: csi.FSType, nfs: slices.ContainsFunc(it.Spec.MountOptions, func(o string) bool { return strings.HasPrefix(o, "nfsvers") || strings.HasPrefix(o, "vers=") })}); kind != "" {
				unresolved[kind] = append(unresolved[kind], pv.Handle)
			}
		}
		if fc := it.Spec.FC; fc != nil {
			// Static FC: given by WWID, or by targetWWNs + lun (no device can
			// be named from those; the probe counts them).
			pv.Driver = "fc"
			if len(fc.WWIDs) > 0 {
				if pv.NAA = WWIDToNAA(fc.WWIDs[0]); pv.NAA == "" {
					badWWID++
				}
			}
		}
		// A claim deleted and made again leaves the old PV Released with
		// the same claimRef: the pods belong to the Bound one. A Released,
		// Failed or Available PV holds no mount: a pod naming that claim
		// waits for a new PV (its claim Pending), it does not use this one.
		if i, ok := byClaim[pv.Claim]; pv.Claim != "" && (pv.Phase == "Bound" || pv.Phase == "") && (!ok || (pv.Phase == "Bound" && inv.PVs[i].Phase != "Bound")) {
			byClaim[pv.Claim] = len(inv.PVs)
		}
		inv.PVs = append(inv.PVs, pv)
	}, note)
	if err != nil {
		return nil, fmt.Errorf("list persistentvolumes: %w", err)
	}
	if len(badSize) > 0 {
		note(fmt.Sprintf("%d PVs with a size SANset cannot read (%q): size left out", len(badSize), badSize[0]))
	}
	if badWWID > 0 {
		note(fmt.Sprintf("%d static FC PVs with a WWID SANset cannot read: no device", badWWID))
	}
	for _, kind := range slices.Sorted(maps.Keys(unresolved)) {
		h := unresolved[kind]
		note(fmt.Sprintf("%d %s PVs with a volume handle SANset cannot read (e.g. %q): no device, listed as not on the array", len(h), kind, h[0]))
	}
	// Finished pods hold no mount. The API server leaves them out
	// (OpenShift keeps many completed build and job pods; a pod object is
	// several KB), and the phase check below stays for safety.
	err = c.listPods(ctx, func(it podItem) {
		inv.Pods++
		if it.Status.Phase == "Succeeded" || it.Status.Phase == "Failed" {
			return // finished pods hold no mount
		}
		for _, v := range it.Spec.Volumes {
			claim := ""
			switch {
			case v.PVC != nil:
				claim = v.PVC.ClaimName
			case v.Ephemeral != nil:
				claim = it.Metadata.Name + "-" + v.Name
			default:
				continue
			}
			if i, ok := byClaim[it.Metadata.Namespace+"/"+claim]; ok {
				// One pod may name a claim in two volumes (two mounts, or a
				// subPath split): it is still one pod.
				pod := it.Metadata.Namespace + "/" + it.Metadata.Name
				if n := len(inv.PVs[i].Pods); n == 0 || inv.PVs[i].Pods[n-1] != pod {
					inv.PVs[i].Pods = append(inv.PVs[i].Pods, pod)
				}
				if nn := it.Spec.NodeName; nn != "" && !slices.Contains(inv.PVs[i].Nodes, nn) {
					inv.PVs[i].Nodes = append(inv.PVs[i].Nodes, nn)
				}
			}
		}
	}, note)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("list pods: %w", err)
		}
		// The PVs stand on their own: a refused or broken pod list (403
		// for an account that may read PVs only, a list cut short) must
		// not lose every PV of the cluster.
		for i := range inv.PVs {
			inv.PVs[i].Pods, inv.PVs[i].Nodes = nil, nil
		}
		inv.Pods = 0
		inv.PodsErr = httpx.Why(err)
		note(fmt.Sprintf("pods cannot be listed (%v): PVs kept, pod links from the last read", err))
	}
	c.readNodes(ctx, inv, note)
	sort.Slice(inv.PVs, func(i, j int) bool { return inv.PVs[i].Name < inv.PVs[j].Name })
	for i := range inv.PVs {
		sort.Strings(inv.PVs[i].Pods)
		sort.Strings(inv.PVs[i].Nodes)
	}
	return inv, nil
}

// PowerMax CSI volume handles are "csi-<cluster>-<prefix>-<name>-<12-digit array id>-<5 hex device id>"
// (the device id read with 1 to 5 digits, any case: 00ABC, 0ABC, abc).
// SRDF Metro and replicated volumes carry the remote side after a colon:
// "...-<array id>:<remote array id>-<device id>:<remote device id>" (the
// remote device id may be empty). The first array and device are the PV's own
// (csi-powermax parseCsiID).
//
// The array id may be short ("0001": the last digits, or without leading
// zeros) when the driver or a tool wrote it so: ResolveShort then finds the
// full serial among the arrays the topology knows.
var pmaxHandle = regexp.MustCompile(`-(\d{4,12})(?::(\d{4,12}))?-([0-9A-Fa-f]{1,5})(?::([0-9A-Fa-f]{1,5})?)?$`)

// PowerFlex CSI volume handles are "<system>-<16 hex volume id>" (multi-array
// drivers) or the bare volume id (older drivers). <system> is the 16 hex
// system id, or the system's name when the driver's secret names it so
// (csi-powerflex getSystemIDFromCsiVolumeID maps a name to its id); a name is
// left out and the volume is matched by its id alone.
var pflexHandle = regexp.MustCompile(`^(?:(.+)-)?([0-9a-fA-F]{16})$`)
var pflexSystemID = regexp.MustCompile(`^[0-9a-fA-F]{16}$`)

// pvHints are what else the PV and its storage class say, for Trident PVs
// whose volumeAttributes lack the protocol.
type pvHints struct {
	class      storageClass
	volumeMode string // "Block": a raw block PV
	fsType     string // "nfs" on some NAS PVs
	nfs        bool   // mountOptions name an NFS version
}

// pmaxBare is a PowerMax handle under a driver name SANset does not know
// (a renamed or aliased csi-powermax): "csi-...-<12-digit array>-<5 hex>".
var pmaxBare = regexp.MustCompile(`^csi-.+-\d{12}(?::\d{12})?-[0-9A-Fa-f]{1,5}(?::[0-9A-Fa-f]{0,5})?$`)

// Resolve fills the device fields of a CSI PV from its driver's handle format.
// Trident PVs keep the ONTAP FlexVol name; the namespace or LUN inside it is
// found in Harvest's metrics at read time. Unknown drivers are kept without a device.
func Resolve(pv *PV, attrs map[string]string) { resolve(pv, attrs, pvHints{}) }

// resolve is Resolve with the PV's other hints. It returns the driver kind
// ("PowerMax", "PowerFlex", "Trident SAN") when the PV is of a known block
// driver but no device could be named (counted and noted by the caller).
func resolve(pv *PV, attrs map[string]string, h pvHints) string {
	d := strings.ToLower(pv.Driver)
	switch {
	case strings.Contains(d, "vastdata"):
		return resolveVAST(pv, attrs, h)
	case strings.Contains(d, "trident.netapp.io") || strings.Contains(d, "netapp.io/trident"):
		pv.ONTAPVolume, pv.Protocol = attrs["internalName"], strings.ToLower(attrs["protocol"])
		// Trident 22.x+ writes internalID: "/svm/<svm>/flexvol/<flexvol>/lun/<lun>"
		// (ontap-san-economy) or ".../qtree/<qtree>" (ontap-nas-economy)
		// (storage_drivers/ontap CreateLUNInternalID, CreateQtreeInternalID).
		// It says economy without the class's backendType (a class picking
		// pools by selector has none) and names the real FlexVol of a qtree.
		eco, fv, leaf := tridentInternalID(attrs["internalID"])
		if eco == "lun" {
			pv.ONTAPLUN, pv.ONTAPVolume = leaf, ""
			pv.Protocol = cmp.Or(pv.Protocol, "block")
			return ""
		}
		if eco == "qtree" {
			pv.ONTAPVolume, pv.Protocol = fv, cmp.Or(pv.Protocol, "file")
			return ""
		}
		if strings.Contains(strings.ToLower(h.class.Parameters["backendType"]), "economy") {
			pv.ONTAPLUN, pv.ONTAPVolume = pv.ONTAPVolume, ""
			if pv.Protocol == "" {
				pv.Protocol = "block"
			}
			if pv.ONTAPLUN == "" {
				return "Trident SAN"
			}
			return ""
		}
		if pv.Protocol == "" {
			pv.Protocol = tridentProtocol(h)
		}
		if pv.ONTAPVolume == "" && pv.Protocol == "block" {
			// Old or hand-made PVs without internalName: Trident names the
			// FlexVol <storagePrefix>_<PV name with _>, the prefix "trident"
			// unless the backend sets another.
			if p := cmp.Or(h.class.Parameters["storagePrefix"], "trident"); strings.HasPrefix(pv.Handle, "pvc-") {
				pv.ONTAPVolume = strings.TrimSuffix(p, "_") + "_" + strings.ReplaceAll(pv.Handle, "-", "_")
			} else {
				return "Trident SAN"
			}
		}
	case strings.Contains(d, "powermax") || (!knownDriver(d) && pmaxBare.MatchString(pv.Handle)):
		m := pmaxHandle.FindStringSubmatch(pv.Handle)
		if m == nil {
			if pmaxFSHandle.MatchString(pv.Handle) {
				return "" // NFS file system: no block device
			}
			return "PowerMax"
		}
		if len(m[1]) == 12 && (m[2] == "" || len(m[2]) == 12) {
			pv.NAA = PowerMaxNAA(m[1], m[3])
			if m[2] != "" && m[4] != "" {
				pv.RemoteNAA = PowerMaxNAA(m[2], m[4])
			}
		} else {
			// A short array serial: the NAA waits for the topology build,
			// which knows the full serials (never padded with zeros here).
			pv.PMArray, pv.PMDev, pv.PMRemoteArray, pv.PMRemoteDev = m[1], m[3], m[2], m[4]
		}
	case strings.Contains(d, "vxflexos") || strings.Contains(d, "powerflex") || strings.Contains(d, "scaleio"):
		m := pflexHandle.FindStringSubmatch(strings.TrimSpace(pv.Handle))
		if m == nil {
			if strings.Contains(pv.Handle, "/") { // PowerFlex NFS (file system): no volume
				return ""
			}
			return "PowerFlex"
		}
		pv.PFVolume = strings.ToLower(m[2])
		if pflexSystemID.MatchString(m[1]) {
			pv.PFSystem = strings.ToLower(m[1])
		} else if sys := strings.TrimSpace(attrs["StorageSystem"]); pflexSystemID.MatchString(sys) {
			// The handle names the system (older driver, secret with a
			// name): volumeAttributes StorageSystem holds the system id
			// (csi-vxflexos getCSIVolume), so two systems' equal volume
			// ids are not mixed up.
			pv.PFSystem = strings.ToLower(sys)
		}
	}
	return ""
}

// tridentInternalID reads Trident's volumeAttributes internalID of an
// economy volume: kind "lun" or "qtree", the FlexVol and the LUN or qtree.
func tridentInternalID(id string) (kind, flexvol, leaf string) {
	m := tridentEcoID.FindStringSubmatch(id)
	if m == nil {
		return "", "", ""
	}
	return m[2], m[1], m[3]
}

var tridentEcoID = regexp.MustCompile(`^/svm/[^/]+/flexvol/([^/]+)/(lun|qtree)/([^/]+)$`)

// pmaxFSHandle is a PowerMax file system (NFS) handle: the array id and a
// file system UUID where a block handle has the 5 hex device id
// (csi-powermax parseCsiID: "csi-ABC-pmax-448c258b72-ns1-nsx-000120000549-649112ce-742b-b93a-abcd-026048200208").
var pmaxFSHandle = regexp.MustCompile(`-\d{12}-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// knownDriver: a driver SANset reads by its own rules.
func knownDriver(d string) bool {
	for _, k := range []string{"trident", "powermax", "vxflexos", "powerflex", "scaleio", "vastdata"} {
		if strings.Contains(d, k) {
			return true
		}
	}
	return false
}

// tridentProtocol says "block" or "file" for a Trident PV without a protocol
// attribute: the class's backendType (ontap-san*, ontap-nas*), a raw block
// PV, an NFS mount option or fsType; "" when nothing tells.
func tridentProtocol(h pvHints) string {
	bt := strings.ToLower(h.class.Parameters["backendType"])
	switch {
	case strings.HasPrefix(bt, "ontap-san") || strings.HasPrefix(bt, "solidfire") || strings.Contains(bt, "-san"):
		return "block"
	case strings.HasPrefix(bt, "ontap-nas") || strings.Contains(bt, "-nas") || strings.Contains(bt, "gcnv") || strings.Contains(bt, "anf"):
		return "file"
	case h.volumeMode == "Block":
		return "block"
	case h.nfs || strings.EqualFold(h.fsType, "nfs"):
		return "file"
	case h.fsType != "":
		return "block" // ext4/xfs: a filesystem SANset's host makes on a LUN
	}
	return ""
}

// PowerFlexIDs reads a PowerFlex CSI handle: the system id ("" when the
// handle has none or names the system) and the volume id, lower case.
func PowerFlexIDs(handle string) (system, volume string, ok bool) {
	m := pflexHandle.FindStringSubmatch(strings.TrimSpace(handle))
	if m == nil {
		return "", "", false
	}
	if pflexSystemID.MatchString(m[1]) {
		system = strings.ToLower(m[1])
	}
	return system, strings.ToLower(m[2]), true
}

// PowerMaxNAA builds a PowerMax device's NAA: 60000970, the 12-digit array id,
// "53", then the 5-character device id as ASCII hex
// (array 000120000001, device 00001 -> naa.60000970000120000001533030303031).
func PowerMaxNAA(array, dev string) string {
	// A device id without its leading zeros ("abc" for 00ABC): some tools
	// print it so; the NAA always has the 5 characters.
	if n := len(dev); n > 0 && n < 5 {
		dev = strings.Repeat("0", 5-n) + dev
	}
	return "naa.60000970" + array + "53" + hex.EncodeToString([]byte(strings.ToUpper(dev)))
}

// WWIDToNAA turns a static FC PV's WWID into "naa.<id>". The Kubernetes
// docs give the Linux SCSI WWID ("3" + NAA 6 id), but PVs written by hand
// carry what the admin copied: the /dev/disk/by-id name ("scsi-3600...",
// "wwn-0x600..."), "naa.600...", "0x600...", upper case or with colons.
// "" when no hex id is left (no device: counted by the caller).
func WWIDToNAA(w string) string {
	w = strings.ToLower(strings.TrimSpace(w))
	for _, p := range []string{"scsi-", "wwn-", "naa.", "0x"} {
		w = strings.TrimPrefix(w, p)
	}
	w = strings.NewReplacer(":", "", "-", "", " ", "").Replace(w)
	if (len(w) == 33 || len(w) == 17 && w[1] == '5') && w[0] == '3' {
		w = w[1:]
	}
	if (len(w) != 32 && len(w) != 16) || strings.Trim(w, "0123456789abcdef") != "" {
		return ""
	}
	return "naa." + w
}

// quantity is a Kubernetes resource quantity: a number, then a binary
// suffix (Ki..Ei), a decimal one (m, k, M..E; "K" taken too) or a decimal
// exponent ("1e3", "12E9"). The API server keeps the form it was given, so
// "107374182400", "1e11" and "500k" all come back.
var quantity = regexp.MustCompile(`^\+?([0-9]*\.?[0-9]+)(Ki|Mi|Gi|Ti|Pi|Ei|m|k|K|M|G|T|P|E|[eE][+-]?[0-9]+)?$`)

// parseQuantity reads a quantity into bytes (0 when unknown).
func parseQuantity(q string) int64 {
	n, _ := parseQuantityOK(q)
	return n
}

// parseQuantityOK reads "100Gi", "500M", "1e11", "500k" into bytes; false
// for anything else or a size past int64.
func parseQuantityOK(q string) (int64, bool) {
	m := quantity.FindStringSubmatch(strings.TrimSpace(q))
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	mult, ok := map[string]float64{"": 1, "m": 1e-3, "k": 1e3, "K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60}[m[2]]
	if !ok { // exponent
		e, err := strconv.Atoi(m[2][1:])
		if err != nil || e > 30 || e < -30 {
			return 0, false
		}
		mult = math.Pow10(e)
	}
	b := math.Round(v * mult)
	if b >= math.MaxInt64 || math.IsNaN(b) {
		return 0, false
	}
	return int64(b), true
}

// Collector reads the inventory hourly; there are no metrics to poll every
// 5 minutes, but the PV counts are re-emitted as state (no-gap rule 1).
type Collector struct {
	c        *Client
	Dir      string
	inv      *Inventory
	invAt    time.Time
	lastHash string
	guard    sources.Guard
	pvcAt    time.Time
	// pvcErr: the last PVC fullness read failed with this (logged once
	// when it starts and once when it ends, not every cycle).
	pvcErr  string
	pvcWarn string // Thanos answered but partly (warnings, nothing for the PVs)
	// invWarn: what the last inventory read could not read (pods refused),
	// shown every cycle until the next read, not only on the read's cycle.
	invWarn string
	// pvTotal: the PV count the last liveness check saw (remainingItemCount).
	pvTotal int
	// latAt: last node-side latency read (nodedisk.go); nodeErr: why the
	// last node paths or latency read failed ("" when fine).
	latAt   time.Time
	nodeErr string
}

// NewCollector wraps a client.
func NewCollector(c *Client, dir string) *Collector { return &Collector{c: c, Dir: dir} }

// allow says whether inv may replace the last good inventory (in memory, or
// saved by an earlier run). 0 PVs or less than half of them (an API server
// answering an empty list during an upgrade) is believed only after three
// reads in a row; until then the last good one stays and the next cycle reads again.
func (col *Collector) allow(inv *Inventory) bool {
	prev := col.last(inv.Cluster)
	if prev == nil || col.guard.Allow(config.TypeOCP, inv.Cluster, "pvs", len(prev.PVs), len(inv.PVs)) {
		return true
	}
	if col.inv == nil {
		col.inv = prev // invAt stays zero: read again next cycle
	}
	return false
}

// last is the last good inventory: in memory, or saved by an earlier run.
func (col *Collector) last(cluster string) *Inventory {
	if col.inv != nil || col.Dir == "" {
		return col.inv
	}
	b, err := os.ReadFile(filepath.Join(col.Dir, sources.SafeName("ocp-"+cluster+".json")))
	if err != nil {
		return nil
	}
	var saved Inventory
	if json.Unmarshal(b, &saved) != nil {
		return nil
	}
	return &saved
}

// carryPods gives the PVs of an inventory whose pod list failed the pods
// of the same PV in the last good one: "no pods" would tell the user a
// claim is unused when it was only not read.
func carryPods(inv, prev *Inventory) {
	if prev == nil || prev.PodsUnread {
		inv.PodsUnread = true
		return
	}
	old := make(map[string]PV, len(prev.PVs))
	for _, pv := range prev.PVs {
		old[pv.Name+"\x00"+pv.Claim] = pv
	}
	inv.Pods = prev.Pods
	for i, pv := range inv.PVs {
		o := old[pv.Name+"\x00"+pv.Claim]
		inv.PVs[i].Pods, inv.PVs[i].Nodes = o.Pods, o.Nodes
	}
}

// Result of one cycle.
type Result struct {
	State []metrics.Sample
	Perf  []metrics.Sample // PVC fullness, every 15 minutes when a Thanos URL is set
	// NodeLat: node-side await and IOPS of the PVs' multipath devices, every
	// 5 minutes when a Thanos URL is set (read every cycle: not re-emitted).
	NodeLat   []metrics.Sample
	Pull      metrics.PullResult
	Inventory *Inventory
}

// RecheckAfter is the shortest wait before a changed PV count (seen by the
// liveness check) reads the inventory again ahead of the hour.
const RecheckAfter = 15 * time.Minute

// Cycle refreshes the inventory when it is an hour old (or sooner when the
// PV count changed) and reports counts. Between inventories it makes one
// small call (one PV, limit=1): the cluster's reachability, token and
// rights are checked every cycle, so a cluster that went away or whose
// token expired shows within minutes, not after the hourly read.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	c0, t0 := col.c.http.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeOCP, Instance: col.c.src.Name, Progress: 1}}
	var err error
	var warns []string
	due := col.inv == nil || now.Sub(col.invAt) >= time.Hour
	if !due {
		var total int
		if total, err = col.c.pvCount(ctx); err == nil && total >= 0 && col.inv != nil && total != len(col.inv.PVs) && now.Sub(col.invAt) >= RecheckAfter {
			due = true // PVs made or deleted: read now, not at the hour
		}
		if err == nil {
			col.pvTotal = total
		}
	}
	if due && err == nil {
		var inv *Inventory
		inv, err = col.c.ReadInventory(ctx, now)
		tok, _ := col.c.src.Password()
		if n := TokenNote("the API token", tok, now); n != "" && col.c.oauth == nil {
			sources.Problem(config.TypeOCP, col.c.src.Name, "token", n)
			if unauthorized(err) {
				err = fmt.Errorf("%w (%s)", err, n)
			}
		}
		if inv != nil {
			col.invWarn = ""
			if inv.PodsErr != "" {
				carryPods(inv, col.last(inv.Cluster))
				col.invWarn = "pods cannot be listed (" + inv.PodsErr + "): pod links from the last read"
			}
			for _, p := range inv.Problems {
				sources.Problem(config.TypeOCP, col.c.src.Name, "inventory_item", p)
			}
		}
		if err == nil && inv != nil {
			col.nodeDisks(ctx, inv, col.last(inv.Cluster))
		}
		if err == nil && col.allow(inv) {
			col.inv, col.invAt = inv, now
			// Saved on every read, so the file's collected time is the last
			// successful read: topology treats an old file as not read.
			// The build key ignores collected, so this costs no rebuild.
			if col.Dir != "" {
				err = inv.Save(col.Dir)
			}
			if h := inv.Hash(); h != col.lastHash {
				col.lastHash, r.Inventory = h, inv
			}
		} else if err == nil {
			warns = append(warns, fmt.Sprintf("the PV list came back with %d PVs, far fewer than before: the last good list is kept until it repeats", len(inv.PVs)))
		}
	}
	if err != nil {
		// Nothing read from the API server: no progress (the breaker and
		// the Sources page count it as a failure, not a partial cycle).
		r.Pull.Progress = 0
	}
	if col.inv != nil {
		// All four kinds every cycle, 0 included: a kind whose last PV was
		// deleted must read 0, not stop (Grafana "no data", frozen count
		// re-emitted until the TTL).
		counts := map[string]int{"san_lun": 0, "powerflex": 0, "ontap_san": 0, "other": 0}
		for _, pv := range col.inv.PVs {
			kind := "other"
			switch {
			case pv.NAA != "":
				kind = "san_lun"
			case pv.PFVolume != "":
				kind = "powerflex"
			case pv.ONTAPVolume != "" && pv.Protocol == "block":
				kind = "ontap_san"
			}
			counts[kind]++
		}
		for kind, n := range counts {
			r.State = append(r.State, metrics.NewSample("sanset_ocp_pvs", float64(n), now, metrics.L("instance", col.c.src.Name), metrics.L("device", kind)))
		}
		r.Pull.Objects = len(col.inv.PVs)
	}
	var t0c, t1c httpx.Stats
	if th := col.c.thanos; th != nil && now.Sub(col.pvcAt) >= PVCStatsEvery {
		// Its own failure does not fail the inventory cycle: logged once,
		// shown on the Sources page, retried next cycle.
		t0c = th.Stats()
		ss, warn, perr := ReadPVCStats(ctx, th, col.c.src.Name, col.c.src.OCP.ThanosSelector)
		if perr == nil && len(ss) == 0 && col.inv != nil && countBound(col.inv) > 0 {
			warn = cmp.Or(warn, "Thanos has no kubelet_volume_stats for this cluster (wrong URL, or the token may not read openshift-monitoring)")
		}
		if perr != nil {
			// Shown in the source's problems, not only logged: a token
			// without cluster-monitoring-view, an expired one or a shared
			// Thanos otherwise leaves the PVC fullness page empty, no reason given.
			sources.Problem(config.TypeOCP, col.c.src.Name, "pvc_fullness", thanosWhy(col.c.src, perr, now))
		}
		col.notePVC(perr, warn)
		if perr == nil {
			col.pvcAt = now
			r.Perf = ss
		}
		t1c = th.Stats()
	}
	if th := col.c.thanos; th != nil && now.Sub(col.latAt) >= NodeLatEvery-10*time.Second {
		t0n := th.Stats()
		ss, lerr := ReadNodeLat(ctx, th, col.c.src.Name, col.c.src.OCP.ThanosSelector)
		if lerr == nil {
			col.latAt, r.NodeLat = now, ss
		} else {
			col.noteNode(lerr)
		}
		t1n := th.Stats()
		t1c.Calls += t1n.Calls - t0n.Calls
		t1c.Bytes += t1n.Bytes - t0n.Bytes
	}
	if col.invWarn != "" {
		warns = append(warns, col.invWarn)
	}
	if col.nodeErr != "" {
		warns = append(warns, "node paths or latency not read: "+col.nodeErr)
	}
	if col.pvcErr != "" {
		warns = append(warns, "PVC fullness not read: "+col.pvcErr)
	} else if col.pvcWarn != "" {
		warns = append(warns, "PVC fullness partial: "+col.pvcWarn)
	}
	r.Pull.Warn = strings.Join(warns, "; ")
	c1 := col.c.http.Stats()
	c1.Calls += t1c.Calls - t0c.Calls
	c1.Bytes += t1c.Bytes - t0c.Bytes
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

// notePVC logs a PVC fullness failure when it starts or changes and once
// when it ends: a Thanos that is down for a day writes two lines, not 288.
func (col *Collector) notePVC(err error, warn string) {
	name := col.c.src.Name
	msg := ""
	if err != nil {
		msg = httpx.Why(err)
	}
	switch {
	case msg != "" && msg != col.pvcErr:
		slog.Warn("pvc fullness not read; retried every cycle", "cluster", name, "why", msg, "err", err)
		sources.Problem(config.TypeOCP, name, "pvc_stats", msg)
	case msg == "" && col.pvcErr != "":
		slog.Info("pvc fullness read again", "cluster", name)
	}
	if warn != "" && warn != col.pvcWarn {
		slog.Warn("pvc fullness partial", "cluster", name, "why", warn)
	}
	col.pvcErr = msg
	if err == nil {
		col.pvcWarn = warn
	}
}

// countBound counts the Bound PVs of inv.
func countBound(inv *Inventory) int {
	n := 0
	for _, pv := range inv.PVs {
		if pv.Phase == "Bound" {
			n++
		}
	}
	return n
}

// pvCount asks for one PV (limit=1): the answer proves the API server, the
// token and the right to list PVs, and its remainingItemCount gives the
// number of PVs (-1 when the server leaves it out).
func (c *Client) pvCount(ctx context.Context) (int, error) {
	var page struct {
		Metadata struct {
			RemainingItemCount *int `json:"remainingItemCount"`
		} `json:"metadata"`
		Items []json.RawMessage `json:"items"`
	}
	if err := c.http.GetJSON(ctx, "/api/v1/persistentvolumes?limit=1", &page); err != nil {
		return -1, fmt.Errorf("check persistentvolumes: %w", err)
	}
	if page.Metadata.RemainingItemCount == nil {
		if len(page.Items) == 0 {
			return 0, nil
		}
		return -1, nil
	}
	return len(page.Items) + *page.Metadata.RemainingItemCount, nil
}

// Probe lists PVs and pods once and reports how many PVs resolve to a device.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeOCP, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	var ver struct {
		GitVersion string `json:"gitVersion"`
	}
	if c.oauth != nil { // user name + password: the OAuth sign-in comes first
		var end time.Time
		if err := rec.Step("sign-in", func() (int, error) {
			var err error
			end, err = c.oauth.signIn(ctx)
			return 0, err
		}); err != nil {
			return rec.Finish(err)
		}
		rec.R.Check(probe.OK, "sign-in", fmt.Sprintf("signed in as %s through OAuth; the token lasts until %s and is renewed at 80%% of its life", c.src.Username, end.Format(time.RFC3339)))
	}
	if err := rec.Step("version", func() (int, error) { return 0, c.http.GetJSON(ctx, "/version", &ver) }); err != nil {
		rec.R.Note("why", httpx.Why(err))
		c.probeToken(rec, now)
		return rec.Finish(err)
	}
	// /version answers without a token: check the token and the right to
	// list PVs on their own, so a 401 or 403 says so in a plain line.
	if err := rec.Step("token and rights (one PV)", func() (int, error) { n, err := c.pvCount(ctx); return max(n, 0), err }); err != nil {
		rec.R.Note("why", httpx.Why(err))
		c.probeToken(rec, now)
		return rec.Finish(err)
	}
	rec.R.Version = ver.GitVersion
	var inv *Inventory
	err := rec.Step("persistentvolumes and pods", func() (n int, err error) {
		inv, err = c.ReadInventory(ctx, now)
		if inv != nil {
			n = len(inv.PVs)
		}
		return n, err
	})
	if inv != nil {
		rec.R.Objects = len(inv.PVs)
		drivers := map[string][2]int{}
		failed := 0
		classPVs := map[string]int{}
		for _, pv := range inv.PVs {
			d := drivers[pv.Driver]
			d[0]++
			// Trident PVs resolve to their FlexVol here; the LUN or namespace
			// inside it comes from Harvest at read time.
			if pv.NAA != "" || pv.PFVolume != "" || pv.ONTAPVolume != "" {
				d[1]++
			}
			drivers[pv.Driver] = d
			if pv.Phase == "Failed" {
				failed++
			}
			classPVs[pv.StorageClass]++
		}
		for d, n := range drivers {
			what := "resolved to a device"
			switch {
			case d == "":
				d = "(no csi/fc)"
			case strings.Contains(d, "trident"):
				what = "resolved to an ONTAP volume"
			case d == "fc":
				d, what = "fc (static)", "with a WWID (the others give targetWWNs + lun: no device)"
			}
			rec.R.Note("driver "+d, fmt.Sprintf("%d PVs, %d %s", n[0], n[1], what))
		}
		rec.R.Note("failed pvs", strconv.Itoa(failed))
		rec.R.Note("pods", strconv.Itoa(inv.Pods))
		if inv.PodsErr != "" {
			rec.R.Note("pods", "cannot list: "+inv.PodsErr)
		}
		if len(inv.Problems) > 0 {
			rec.R.Note("left out", strings.Join(inv.Problems, "; "))
		}
		c.probeClasses(ctx, rec, classPVs)
	}
	if err != nil {
		rec.R.Note("why", httpx.Why(err))
	}
	c.probeAuth(ctx, rec, now)
	c.probeNodeDisks(ctx, rec, inv)
	return rec.Finish(err)
}

// storageClass is what SANset reads of a StorageClass.
type storageClass struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Provisioner string            `json:"provisioner"`
	Parameters  map[string]string `json:"parameters"`
}

// storageClasses lists the storage classes by name (one small call).
func (c *Client) storageClasses(ctx context.Context) (map[string]storageClass, error) {
	out := map[string]storageClass{}
	err := list(ctx, c, "/apis/storage.k8s.io/v1/storageclasses", "", func(it storageClass) { out[it.Metadata.Name] = it }, nil)
	return out, err
}

// probeClasses lists the storage classes once (one small GET) and notes the
// Trident backend types: ontap-san-economy puts many LUNs in one FlexVol,
// so a PV maps to a shared volume, not to its own LUN.
func (c *Client) probeClasses(ctx context.Context, rec *probe.Recorder, classPVs map[string]int) {
	var sc map[string]storageClass
	rec.Step("storage classes", func() (n int, err error) {
		sc, err = c.storageClasses(ctx)
		return len(sc), err
	})
	types := map[string]int{} // backendType -> PVs
	for _, it := range sc {
		if !strings.Contains(it.Provisioner, "trident") {
			continue
		}
		bt := it.Parameters["backendType"]
		if bt == "" {
			bt = "(no backendType)"
		}
		types[bt] += classPVs[it.Metadata.Name]
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(types)) {
		parts = append(parts, fmt.Sprintf("%s %d PVs", k, types[k]))
	}
	if len(sc) > 0 {
		rec.R.Note("trident backend types", cmp.Or(strings.Join(parts, ", "), "no Trident storage class"))
	}
}

// probeAuth checks the tokens' expiry and reads PVC fullness once (two
// instant queries, probe only) when a Thanos URL is set, so a token without
// cluster-monitoring-view or a Thanos shared by several clusters shows on
// site day, not as an empty page later.
func (c *Client) probeAuth(ctx context.Context, rec *probe.Recorder, now time.Time) {
	c.probeToken(rec, now)
	if c.thanos == nil {
		return
	}
	if c.src.OCP.ThanosTokenFile != "" || c.src.OCP.ThanosTokenEnv != "" {
		ttok, _ := c.src.ThanosToken()
		if n := TokenNote("the Thanos token", ttok, now); n != "" {
			rec.R.Check(probe.Warn, "thanos token expiry", n)
		}
	}
	var ss []metrics.Sample
	var warn string
	err := rec.Step("pvc fullness (thanos)", func() (int, error) {
		var err error
		ss, warn, err = ReadPVCStats(ctx, c.thanos, c.src.Name, c.src.OCP.ThanosSelector)
		return len(ss) / 2, err
	})
	if err != nil {
		rec.R.Check(probe.Warn, "pvc fullness", thanosWhy(c.src, err, now))
		return
	}
	if warn != "" {
		rec.R.Note("pvc fullness", fmt.Sprintf("%d samples (used and capacity) from Thanos, %s", len(ss), warn))
		return
	}
	rec.R.Note("pvc fullness", fmt.Sprintf("%d samples (used and capacity) from Thanos", len(ss)))
}

// probeToken warns when the API token expires soon or has expired.
func (c *Client) probeToken(rec *probe.Recorder, now time.Time) {
	tok, _ := c.src.Password()
	if n := TokenNote("the API token", tok, now); n != "" && c.oauth == nil {
		rec.R.Check(probe.Warn, "token expiry", n)
	}
}

// ResolveShort gives a PV with a short array serial its NAA. resolve maps a
// short serial to the full one ("" when none or more than one known array
// ends with it). It reports whether the PV had a short serial and whether
// its own side was found.
func ResolveShort(pv *PV, resolve func(string) string) (short, ok bool) {
	if pv.PMArray == "" {
		return false, false
	}
	arr := resolve(pv.PMArray)
	if arr != "" {
		pv.NAA = PowerMaxNAA(arr, pv.PMDev)
	}
	if pv.PMRemoteArray != "" && pv.PMRemoteDev != "" {
		if r := resolve(pv.PMRemoteArray); r != "" {
			pv.RemoteNAA = PowerMaxNAA(r, pv.PMRemoteDev)
		}
	}
	return true, arr != ""
}

// ShortSerial is the array serial of a PowerMax handle when it is written
// short (fewer than 12 digits), "" otherwise.
func ShortSerial(handle string) string {
	m := pmaxHandle.FindStringSubmatch(handle)
	if m == nil || len(m[1]) == 12 {
		return ""
	}
	return m[1]
}
