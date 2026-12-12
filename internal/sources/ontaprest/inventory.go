package ontaprest

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// The REST records SANset reads: only the fields named in the fields= lists
// below are filled. Field names: docs/vendor/ontap-rest.md (ONTAP 9.6+;
// fields marked optional came later and are dropped when refused).

type named struct {
	Name string `json:"name"`
}

type clusterRec struct {
	Name    string `json:"name"`
	UUID    string `json:"uuid"`
	Version struct {
		Full       string `json:"full"`
		Generation int    `json:"generation"`
		Major      int    `json:"major"`
		Minor      int    `json:"minor"`
	} `json:"version"`
}

type nodeRec struct {
	Name         string `json:"name"`
	UUID         string `json:"uuid"`
	Model        string `json:"model"`
	SerialNumber string `json:"serial_number"`
	State        string `json:"state"`
	Version      struct {
		Full string `json:"full"`
	} `json:"version"`
	HA struct {
		Partners []named `json:"partners"`
	} `json:"ha"`
}

type aggrRec struct {
	Name     string `json:"name"`
	UUID     string `json:"uuid"`
	State    string `json:"state"`
	HomeNode named  `json:"home_node"`
	Node     named  `json:"node"`
	Space    struct {
		BlockStorage struct {
			Size      *float64 `json:"size"`
			Used      *float64 `json:"used"`
			Available *float64 `json:"available"`
		} `json:"block_storage"`
	} `json:"space"`
	BlockStorage struct {
		Primary struct {
			RaidType string `json:"raid_type"`
			DiskType string `json:"disk_type"`
		} `json:"primary"`
	} `json:"block_storage"`
}

// diskRec is one disk (GET /api/storage/disks, hourly, one call per cluster).
type diskRec struct {
	Name          string  `json:"name"`
	State         string  `json:"state"`          // present, spare, broken, reconstructing, copy, zeroing, ...
	ContainerType string  `json:"container_type"` // aggregate, shared, spare, broken, unassigned, ...
	Type          string  `json:"type"`           // ssd, fsas, sas, ssd_nvm, ...
	Node          named   `json:"node"`
	HomeNode      named   `json:"home_node"`
	Aggregates    []named `json:"aggregates"`
	Bay           *int    `json:"bay"`
	Shelf         struct {
		UID string `json:"uid"`
	} `json:"shelf"`
}

type volRec struct {
	Name       string  `json:"name"`
	UUID       string  `json:"uuid"`
	SVM        named   `json:"svm"`
	Aggregates []named `json:"aggregates"`
	Type       string  `json:"type"`
	Style      string  `json:"style"`
	State      string  `json:"state"`
	IsSVMRoot  bool    `json:"is_svm_root"`
	Space      struct {
		Size             *float64 `json:"size"`
		Used             *float64 `json:"used"`
		Available        *float64 `json:"available"`
		AfsTotal         *float64 `json:"afs_total"` // size less the snapshot reserve: Harvest's volume_size_total
		OverwriteReserve *float64 `json:"overwrite_reserve"`
		Snapshot         struct {
			ReservePercent *float64 `json:"reserve_percent"`
			Used           *float64 `json:"used"`
			AutodeleteOn   *bool    `json:"autodelete_enabled"`
		} `json:"snapshot"`
	} `json:"space"`
	Autosize struct {
		Mode    string   `json:"mode"`
		Maximum *float64 `json:"maximum"`
	} `json:"autosize"`
	Guarantee struct {
		Type string `json:"type"` // volume, none
	} `json:"guarantee"`
	SnapshotCount  *float64 `json:"snapshot_count"`
	SnapshotPolicy named    `json:"snapshot_policy"`
	AntiRansomware struct {
		State string `json:"state"`
	} `json:"anti_ransomware"`
}

type lunRec struct {
	Name     string `json:"name"` // path: /vol/<volume>[/<qtree>]/<lun>
	UUID     string `json:"uuid"`
	SVM      named  `json:"svm"`
	OSType   string `json:"os_type"`
	Serial   string `json:"serial_number"`
	Location struct {
		Volume      named  `json:"volume"`
		Qtree       named  `json:"qtree"`
		LogicalUnit string `json:"logical_unit"`
	} `json:"location"`
	Space struct {
		Size      *float64 `json:"size"`
		Used      *float64 `json:"used"`
		Guarantee struct {
			Requested *bool `json:"requested"` // space reservation on
		} `json:"guarantee"`
	} `json:"space"`
	Status struct {
		State string `json:"state"`
	} `json:"status"`
}

type lunMapRec struct {
	SVM            named   `json:"svm"`
	LUN            named   `json:"lun"`
	Igroup         named   `json:"igroup"`
	LUNID          *int    `json:"logical_unit_number"`
	ReportingNodes []named `json:"reporting_nodes"`
}

type igroupRec struct {
	Name         string  `json:"name"`
	SVM          named   `json:"svm"`
	Protocol     string  `json:"protocol"`
	OSType       string  `json:"os_type"`
	Initiators   []named `json:"initiators"`
	Connectivity struct {
		State string `json:"connection_state"`
	} `json:"connectivity_tracking"`
}

type fcLIFRec struct {
	Name     string `json:"name"`
	SVM      named  `json:"svm"`
	WWPN     string `json:"wwpn"`
	State    string `json:"state"`
	Location struct {
		HomeNode named `json:"home_node"`
		HomePort named `json:"home_port"`
		Node     named `json:"node"`
		Port     named `json:"port"`
	} `json:"location"`
}

type fcPortRec struct {
	Name  string `json:"name"`
	Node  named  `json:"node"`
	State string `json:"state"`
	Speed struct {
		Configured string   `json:"configured"`
		Maximum    string   `json:"maximum"`
		Negotiated *float64 `json:"negotiated"`
	} `json:"speed"`
}

type nsRec struct {
	Name     string `json:"name"` // path /vol/<volume>/<namespace>
	UUID     string `json:"uuid"`
	SVM      named  `json:"svm"`
	OSType   string `json:"os_type"`
	Location struct {
		Volume named `json:"volume"`
		Node   named `json:"node"`
	} `json:"location"`
	Status struct {
		State    string `json:"state"`
		ReadOnly *bool  `json:"read_only"`
	} `json:"status"`
	Space struct {
		Size *float64 `json:"size"`
		Used *float64 `json:"used"`
	} `json:"space"`
	SubsystemMap struct {
		NSID      string `json:"nsid"`
		Subsystem named  `json:"subsystem"`
	} `json:"subsystem_map"`
}

type smRec struct {
	UUID   string `json:"uuid"`
	Source struct {
		Path    string `json:"path"`
		SVM     named  `json:"svm"`
		Cluster named  `json:"cluster"`
	} `json:"source"`
	Destination struct {
		Path string `json:"path"`
		SVM  named  `json:"svm"`
	} `json:"destination"`
	Policy struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"policy"`
	State           string `json:"state"`
	Healthy         *bool  `json:"healthy"`
	UnhealthyReason []struct {
		Message string `json:"message"`
	} `json:"unhealthy_reason"`
	LagTime  string `json:"lag_time"` // ISO 8601 duration, PT1H2M3S
	Transfer struct {
		State            string   `json:"state"`
		BytesTransferred *float64 `json:"bytes_transferred"`
		EndTime          string   `json:"end_time"`
	} `json:"transfer"`
	Schedule named `json:"transfer_schedule"`
}

type qosWorkloadRec struct {
	Name   string `json:"name"`
	SVM    named  `json:"svm"`
	Volume string `json:"volume"`
	LUN    string `json:"lun"`
	Class  string `json:"workload_class"`
}

// Inventory is what one hourly read holds.
type Inventory struct {
	// Kinds are the kinds of data this reader writes for the cluster
	// (marker label kinds; KindsFull when empty). Not saved.
	Kinds      string `json:"-"`
	Cluster    string
	UUID       string
	Version    string
	Gen        [3]int // 9, 12, 1
	Nodes      []nodeRec
	Aggrs      []aggrRec
	Disks      []diskRec // nil: not read (refused, or an older read)
	Volumes    []volRec
	LUNs       []lunRec
	LunMaps    []lunMapRec
	Igroups    []igroupRec
	LIFs       []fcLIFRec
	FCPorts    []fcPortRec
	Namespaces []nsRec
	Mirrors    []smRec
	Workloads  map[string]qosWorkloadRec // workload name -> its svm and volume
	Read       time.Time
	// Notes: what this read could not get (a path or field this release
	// has not, a list refused), plain lines.
	Notes  []string
	Counts map[string]int // for the cheap change check

	aggrNode map[string]string // aggregate -> home node
	volNode  map[[2]string]string
}

// AtLeast says whether the cluster runs ONTAP gen.major.minor or later.
func (inv *Inventory) AtLeast(gen, major, minor int) bool {
	g := inv.Gen
	if g[0] != gen {
		return g[0] > gen
	}
	if g[1] != major {
		return g[1] > major
	}
	return g[2] >= minor
}

// Inventory paths.
const (
	pathNodes      = "/api/cluster/nodes"
	pathDisks      = "/api/storage/disks"
	pathAggrs      = "/api/storage/aggregates"
	pathVolumes    = "/api/storage/volumes"
	pathLUNs       = "/api/storage/luns"
	pathLunMaps    = "/api/protocols/san/lun-maps"
	pathIgroups    = "/api/protocols/san/igroups"
	pathFCLIFs     = "/api/network/fc/interfaces"
	pathFCPorts    = "/api/network/fc/ports"
	pathNamespaces = "/api/storage/namespaces"
	pathMirrors    = "/api/snapmirror/relationships"
	pathWorkloads  = "/api/storage/qos/workloads"
)

// countPaths are asked every 15 minutes (return_records=false, one tiny
// answer each): a changed count reads the inventory early.
var countPaths = []string{pathVolumes, pathLUNs, pathLunMaps, pathNamespaces}

// ReadCluster reads the cluster name and version (one call).
func (c *Client) ReadCluster(ctx context.Context) (clusterRec, time.Time, error) {
	return get[clusterRec](ctx, c, pathCluster+"?fields=name,uuid,version")
}

// ReadInventory reads every list SANset uses. A list this release does not
// have, or that is refused, is a note, not a failure; the cluster call and
// the LUN and volume lists must answer.
func (c *Client) ReadInventory(ctx context.Context, now time.Time) (*Inventory, error) {
	cl, at, err := c.ReadCluster(ctx)
	if err != nil {
		return nil, err
	}
	if at.IsZero() {
		at = now
	}
	inv := &Inventory{Cluster: cl.Name, UUID: cl.UUID, Version: cl.Version.Full, Read: at, Counts: map[string]int{},
		Gen: [3]int{cl.Version.Generation, cl.Version.Major, cl.Version.Minor}}
	if inv.Cluster == "" {
		return nil, errors.New("ONTAP answered /api/cluster without a cluster name")
	}
	note := func(what string, err error) {
		if err != nil {
			inv.Notes = append(inv.Notes, fmt.Sprintf("%s not read: %v", what, err))
		}
	}
	var errs []error
	var e error
	inv.Nodes, _, _, e = list[nodeRec](ctx, c, pathNodes, []string{"name", "uuid"}, []string{"model", "serial_number", "state", "version.full", "ha.partners.name"}, nil)
	note("nodes", e)
	inv.Aggrs, _, _, e = list[aggrRec](ctx, c, pathAggrs, []string{"name", "uuid"},
		[]string{"home_node.name", "node.name", "state", "space.block_storage.size", "space.block_storage.used", "space.block_storage.available",
			"block_storage.primary.raid_type", "block_storage.primary.disk_type"}, nil)
	note("aggregates", e)
	// Disks: spares per node and type, broken and reconstructing disks (one call, hourly; docs/netapp-health.md).
	inv.Disks, _, _, e = list[diskRec](ctx, c, pathDisks, []string{"name"},
		[]string{"state", "container_type", "type", "node.name", "home_node.name", "aggregates.name", "bay", "shelf.uid"}, nil)
	if e != nil && !isMissing(e) {
		note("disks", e)
	}
	inv.Volumes, _, _, e = list[volRec](ctx, c, pathVolumes, []string{"name", "uuid", "svm.name"},
		[]string{"aggregates.name", "type", "style", "state", "is_svm_root", "space.size", "space.used", "space.available", "space.afs_total",
			"space.overwrite_reserve", "space.snapshot.reserve_percent", "space.snapshot.used", "space.snapshot.autodelete_enabled",
			"autosize.mode", "autosize.maximum", "snapshot_count", "snapshot_policy.name", "anti_ransomware.state", "guarantee.type"}, nil)
	if e != nil {
		errs = append(errs, fmt.Errorf("volumes: %w", e))
	}
	inv.LUNs, _, _, e = list[lunRec](ctx, c, pathLUNs, []string{"name", "uuid", "svm.name", "location.volume.name"},
		[]string{"serial_number", "location.qtree.name", "location.logical_unit", "os_type", "space.size", "space.used", "status.state",
			"space.guarantee.requested"}, nil)
	if e != nil && !isMissing(e) {
		errs = append(errs, fmt.Errorf("luns: %w", e))
	}
	inv.LunMaps, _, _, e = list[lunMapRec](ctx, c, pathLunMaps, []string{"svm.name", "lun.name", "igroup.name"},
		[]string{"logical_unit_number", "reporting_nodes.name"}, nil)
	note("LUN maps", e)
	inv.Igroups, _, _, e = list[igroupRec](ctx, c, pathIgroups, []string{"name", "svm.name"},
		[]string{"protocol", "os_type", "initiators.name", "connectivity_tracking.connection_state"}, nil)
	note("igroups", e)
	inv.LIFs, _, _, e = list[fcLIFRec](ctx, c, pathFCLIFs, []string{"name", "svm.name", "wwpn"},
		[]string{"state", "location.home_node.name", "location.home_port.name", "location.node.name", "location.port.name"}, nil)
	note("FC LIFs", e)
	inv.FCPorts, _, _, e = list[fcPortRec](ctx, c, pathFCPorts, []string{"name", "node.name"},
		[]string{"state", "speed.configured", "speed.maximum", "speed.negotiated"}, nil)
	note("FC ports", e)
	inv.Namespaces, _, _, e = list[nsRec](ctx, c, pathNamespaces, []string{"name", "uuid", "svm.name"},
		[]string{"location.volume.name", "location.node.name", "os_type", "status.state", "status.read_only", "space.size", "space.used",
			"subsystem_map.nsid", "subsystem_map.subsystem.name"}, nil)
	if e != nil && !isMissing(e) {
		note("NVMe namespaces", e)
	}
	inv.Mirrors, _, _, e = list[smRec](ctx, c, pathMirrors, []string{"uuid", "source.path", "destination.path"},
		[]string{"source.svm.name", "source.cluster.name", "destination.svm.name", "policy.name", "policy.type", "state", "healthy",
			"unhealthy_reason.message", "lag_time", "transfer.state", "transfer.bytes_transferred", "transfer.end_time", "transfer_schedule.name"}, nil)
	note("SnapMirror relationships", e)
	if c.src.ONTAP.QoSDetailOn() {
		wl, _, _, e := list[qosWorkloadRec](ctx, c, pathWorkloads, []string{"name", "svm.name"}, []string{"volume", "lun", "workload_class"}, nil)
		note("QoS workloads", e)
		inv.Workloads = map[string]qosWorkloadRec{}
		for _, w := range wl {
			if w.Volume != "" && w.LUN == "" {
				inv.Workloads[w.Name] = w
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	inv.Counts[pathVolumes] = len(inv.Volumes)
	inv.Counts[pathLUNs] = len(inv.LUNs)
	inv.Counts[pathLunMaps] = len(inv.LunMaps)
	inv.Counts[pathNamespaces] = len(inv.Namespaces)
	inv.index()
	return inv, nil
}

func (inv *Inventory) index() {
	inv.aggrNode = map[string]string{}
	for _, a := range inv.Aggrs {
		inv.aggrNode[a.Name] = cmpOr(a.HomeNode.Name, a.Node.Name)
	}
	inv.volNode = map[[2]string]string{}
	for _, v := range inv.Volumes {
		inv.volNode[[2]string{v.SVM.Name, v.Name}] = inv.nodeOfVolume(v)
	}
}

func (inv *Inventory) nodeOfVolume(v volRec) string {
	if len(v.Aggregates) == 0 {
		return ""
	}
	return inv.aggrNode[v.Aggregates[0].Name]
}

// Changed asks the counts again (4 tiny calls) and says whether any differs.
func (c *Client) Changed(ctx context.Context, inv *Inventory) (bool, error) {
	for _, p := range countPaths {
		n, err := c.count(ctx, p)
		if err != nil {
			if isMissing(err) {
				continue
			}
			return false, err
		}
		if n != inv.Counts[p] {
			return true, nil
		}
	}
	return false, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// lunParts splits a LUN path /vol/<volume>[/<qtree>]/<lun> into its volume,
// qtree and LUN name. Harvest names the LUN by its last part.
func lunParts(path string) (vol, qtree, lun string) {
	p := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case len(p) >= 4 && p[0] == "vol":
		return p[1], p[2], p[len(p)-1]
	case len(p) == 3 && p[0] == "vol":
		return p[1], "", p[2]
	}
	return "", "", path
}

// serialHex is the hex of the LUN serial text (Harvest's serial_hex label).
func serialHex(s string) string {
	if s == "" {
		return ""
	}
	return hex.EncodeToString([]byte(s))
}

// isoDuration reads an ISO 8601 duration (PT1H2M3S, P1DT2H) in seconds.
func isoDuration(s string) (float64, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if !strings.HasPrefix(s, "P") {
		return 0, false
	}
	s = s[1:]
	var total float64
	inTime := false
	num := ""
	for _, r := range s {
		switch {
		case r == 'T':
			inTime = true
		case (r >= '0' && r <= '9') || r == '.':
			num += string(r)
		default:
			var v float64
			if _, err := fmt.Sscan(num, &v); err != nil {
				return 0, false
			}
			num = ""
			switch {
			case r == 'D':
				total += v * 86400
			case r == 'W':
				total += v * 7 * 86400
			case r == 'H' && inTime:
				total += v * 3600
			case r == 'M' && inTime:
				total += v * 60
			case r == 'S' && inTime:
				total += v
			case r == 'M':
				total += v * 30 * 86400
			case r == 'Y':
				total += v * 365 * 86400
			default:
				return 0, false
			}
		}
	}
	return total, num == ""
}

// sortedKeys returns m's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var _ = url.Values{}
