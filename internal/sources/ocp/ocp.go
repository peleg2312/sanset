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
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:   src.Budget.RetryCount(),
		Auth:      auth,
		Transport: transport,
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
	PFSystem  string `json:"pf_system,omitempty"` // PowerFlex system id
	PFVolume  string `json:"pf_volume,omitempty"` // PowerFlex volume id
	// Trident (NetApp ONTAP): the FlexVol Trident made for the PV (volumeAttributes
	// internalName, "trident_pvc_..."), and "block" (ontap-san: NVMe namespace or
	// LUN inside that FlexVol) or "file" (ontap-nas).
	ONTAPVolume string   `json:"ontap_volume,omitempty"`
	Protocol    string   `json:"protocol,omitempty"`
	Pods        []string `json:"pods,omitempty"` // namespace/name of pods mounting the claim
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
			VolumeAttributes map[string]string `json:"volumeAttributes"`
		} `json:"csi"`
		FC *struct {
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
		Volumes []struct {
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
				if m := goneContinue.FindStringSubmatch(se.Body); m != nil && !seen[m[1]] {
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

// ReadInventory lists PVs and pods (paged) and links pods to their PVs.
func (c *Client) ReadInventory(ctx context.Context, now time.Time) (*Inventory, error) {
	inv := &Inventory{Cluster: c.src.Name, Collected: now}
	byClaim := map[string]int{}
	note := func(s string) { inv.Problems = append(inv.Problems, s) }
	var badSize []string
	badWWID := 0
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
			Resolve(&pv, csi.VolumeAttributes)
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
		// the same claimRef: the pods belong to the Bound one.
		if i, ok := byClaim[pv.Claim]; pv.Claim != "" && (!ok || (pv.Phase == "Bound" && inv.PVs[i].Phase != "Bound")) {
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
	// Finished pods hold no mount. The API server leaves them out
	// (OpenShift keeps many completed build and job pods; a pod object is
	// several KB), and the phase check below stays for safety.
	err = list(ctx, c, "/api/v1/pods", PodFieldSelector, func(it podItem) {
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
				inv.PVs[i].Pods = append(inv.PVs[i].Pods, it.Metadata.Namespace+"/"+it.Metadata.Name)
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
			inv.PVs[i].Pods = nil
		}
		inv.Pods = 0
		inv.PodsErr = err.Error()
		note(fmt.Sprintf("pods cannot be listed (%v): PVs kept, pod links from the last read", err))
	}
	sort.Slice(inv.PVs, func(i, j int) bool { return inv.PVs[i].Name < inv.PVs[j].Name })
	for i := range inv.PVs {
		sort.Strings(inv.PVs[i].Pods)
	}
	return inv, nil
}

// PowerMax CSI volume handles are "csi-<cluster>-<prefix>-<name>-<12-digit array id>-<5 hex device id>".
// SRDF Metro and replicated volumes carry the remote side after a colon:
// "...-<array id>:<remote array id>-<device id>:<remote device id>" (the
// remote device id may be empty). The first array and device are the PV's own
// (csi-powermax parseCsiID).
var pmaxHandle = regexp.MustCompile(`-(\d{12})(?::(\d{12}))?-([0-9A-Fa-f]{5})(?::([0-9A-Fa-f]{5})?)?$`)

// PowerFlex CSI volume handles are "<system>-<16 hex volume id>" (multi-array
// drivers) or the bare volume id (older drivers). <system> is the 16 hex
// system id, or the system's name when the driver's secret names it so
// (csi-powerflex getSystemIDFromCsiVolumeID maps a name to its id); a name is
// left out and the volume is matched by its id alone.
var pflexHandle = regexp.MustCompile(`^(?:(.+)-)?([0-9a-fA-F]{16})$`)
var pflexSystemID = regexp.MustCompile(`^[0-9a-fA-F]{16}$`)

// Resolve fills the device fields of a CSI PV from its driver's handle format.
// Trident PVs keep the ONTAP FlexVol name; the namespace or LUN inside it is
// found in Harvest's metrics at read time. Unknown drivers are kept without a device.
func Resolve(pv *PV, attrs map[string]string) {
	switch {
	case strings.Contains(pv.Driver, "trident.netapp.io"):
		pv.ONTAPVolume, pv.Protocol = attrs["internalName"], attrs["protocol"]
	case strings.Contains(pv.Driver, "powermax"):
		if m := pmaxHandle.FindStringSubmatch(pv.Handle); m != nil {
			pv.NAA = PowerMaxNAA(m[1], m[3])
			if m[2] != "" && m[4] != "" {
				pv.RemoteNAA = PowerMaxNAA(m[2], m[4])
			}
		}
	case strings.Contains(pv.Driver, "vxflexos") || strings.Contains(pv.Driver, "powerflex"):
		if m := pflexHandle.FindStringSubmatch(pv.Handle); m != nil {
			pv.PFVolume = strings.ToLower(m[2])
			if pflexSystemID.MatchString(m[1]) {
				pv.PFSystem = strings.ToLower(m[1])
			}
		}
	}
}

// PowerMaxNAA builds a PowerMax device's NAA: 60000970, the 12-digit array id,
// "53", then the 5-character device id as ASCII hex
// (array 000120000001, device 00001 -> naa.60000970000120000001533030303031).
func PowerMaxNAA(array, dev string) string {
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
	if len(w) == 33 && w[0] == '3' {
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
	if prev == nil {
		return
	}
	old := make(map[string][]string, len(prev.PVs))
	for _, pv := range prev.PVs {
		old[pv.Name+"\x00"+pv.Claim] = pv.Pods
	}
	inv.Pods = prev.Pods
	for i, pv := range inv.PVs {
		inv.PVs[i].Pods = old[pv.Name+"\x00"+pv.Claim]
	}
}

// Result of one cycle.
type Result struct {
	State     []metrics.Sample
	Perf      []metrics.Sample // PVC fullness, every 15 minutes when a Thanos URL is set
	Pull      metrics.PullResult
	Inventory *Inventory
}

// Cycle refreshes the inventory when it is an hour old and reports counts.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	c0, t0 := col.c.http.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeOCP, Instance: col.c.src.Name, Progress: 1}}
	var err error
	if col.inv == nil || now.Sub(col.invAt) >= time.Hour {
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
			if inv.PodsErr != "" {
				carryPods(inv, col.last(inv.Cluster))
			}
			for _, p := range inv.Problems {
				sources.Problem(config.TypeOCP, col.c.src.Name, "inventory_item", p)
			}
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
		}
	}
	if col.inv != nil {
		counts := map[string]int{}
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
		// Its own failure does not fail the inventory cycle: logged, retried next cycle.
		t0c = th.Stats()
		if ss, perr := ReadPVCStats(ctx, th, col.c.src.Name, col.c.src.OCP.ThanosSelector); perr != nil {
			// Shown in the source's problems, not only logged: a token
			// without cluster-monitoring-view, an expired one or a shared
			// Thanos otherwise leaves the PVC fullness page empty, no reason given.
			sources.Problem(config.TypeOCP, col.c.src.Name, "pvc_fullness", thanosWhy(col.c.src, perr, now))
		} else {
			col.pvcAt = now
			r.Perf = ss
		}
		t1c = th.Stats()
	}
	c1 := col.c.http.Stats()
	c1.Calls += t1c.Calls - t0c.Calls
	c1.Bytes += t1c.Bytes - t0c.Bytes
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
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
	c.probeAuth(ctx, rec, now)
	return rec.Finish(err)
}

// probeClasses lists the storage classes once (one small GET, probe only)
// and notes the Trident backend types: ontap-san-economy puts many LUNs in
// one FlexVol, so a PV maps to a shared volume, not to its own LUN.
func (c *Client) probeClasses(ctx context.Context, rec *probe.Recorder, classPVs map[string]int) {
	type class struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Provisioner string            `json:"provisioner"`
		Parameters  map[string]string `json:"parameters"`
	}
	var sc struct{ Items []class }
	rec.Step("storage classes", func() (int, error) {
		err := list(ctx, c, "/apis/storage.k8s.io/v1/storageclasses", "", func(it class) { sc.Items = append(sc.Items, it) }, nil)
		return len(sc.Items), err
	})
	types := map[string]int{} // backendType -> PVs
	for _, it := range sc.Items {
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
	if len(sc.Items) > 0 {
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
	err := rec.Step("pvc fullness (thanos)", func() (int, error) {
		var err error
		ss, err = ReadPVCStats(ctx, c.thanos, c.src.Name, c.src.OCP.ThanosSelector)
		return len(ss) / 2, err
	})
	if err != nil {
		rec.R.Check(probe.Warn, "pvc fullness", thanosWhy(c.src, err, now))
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
