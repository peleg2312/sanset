package ontap

import (
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/metrics"
)

// NVMe namespaces (NVMe/FC and NVMe/TCP). Harvest's Rest and Zapi Namespace
// objects export namespace_labels{svm, volume, path, uuid, node, nsid,
// subsystem, ...} (conf/rest/9.12.0/namespace.yaml). Neither carries the
// NGUID / EUI-64 that ESXi shows as eui.<hex>, and ONTAP does not document
// how it builds the NGUID from the namespace, so a namespace is matched to
// the ESXi device by every plausible form (Forms): the UUID as plain hex,
// with its first three groups byte-swapped, fully reversed, its halves
// (EUI-64), and any NGUID / EUI / serial label a site's own template adds.
// Which form matched is counted by the topology build and shown by probe.

// Namespace is one ONTAP NVMe namespace (Harvest namespace_labels).
type Namespace struct {
	Cluster   string `json:"cluster"`
	SVM       string `json:"svm"`
	Volume    string `json:"volume"`
	Qtree     string `json:"qtree,omitempty"`
	Name      string `json:"name"`
	Node      string `json:"node,omitempty"` // the node that owns it
	UUID      string `json:"uuid,omitempty"`
	NSID      string `json:"nsid,omitempty"`
	Subsystem string `json:"subsystem,omitempty"`
	// Extra holds ids a site's own template exports (nguid, eui, eui64,
	// serial, ...), as printed.
	Extra     []string `json:"extra,omitempty"`
	SizeBytes int64    `json:"size_bytes,omitempty"`
}

// NSForm is one candidate ESXi device id of a namespace: Hex (16 or 32
// lower-case hex digits, the part after "eui.") and the Form that made it.
type NSForm struct{ Hex, Form string }

func hexOnly(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, p := range []string{"eui.", "naa.", "0x"} {
		s = strings.TrimPrefix(s, p)
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
			b.WriteRune(r)
		case r == '-' || r == ':' || r == '{' || r == '}' || r == ' ':
		default:
			return ""
		}
	}
	return b.String()
}

// Forms lists the ids ESXi may show (eui.<Hex>) for the namespace, best
// guess first, each once. Pure.
func (n Namespace) Forms() []NSForm {
	var out []NSForm
	seen := map[string]bool{}
	add := func(h, form string) {
		if (len(h) == 32 || len(h) == 16) && !seen[h] {
			seen[h] = true
			out = append(out, NSForm{h, form})
		}
	}
	// Ids a site's template exports come first: they are the device's own.
	for _, x := range n.Extra {
		if h := hexOnly(x); h != "" {
			add(h, "label")
			if len(h) == 32 {
				add(h[:16], "label EUI-64")
				add(h[16:], "label EUI-64")
			}
		} else if x = strings.TrimSpace(x); x != "" { // an ASCII serial: its hex (a guess)
			add(hex.EncodeToString([]byte(x)), "serial")
		}
	}
	if u := hexOnly(n.UUID); len(u) == 32 {
		add(u, "uuid")
		b, _ := hex.DecodeString(u)
		// RFC 4122 mixed endian: the first three groups byte-swapped.
		sw := append([]byte(nil), b...)
		for _, r := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
			for i, j := r[0], r[1]-1; i < j; i, j = i+1, j-1 {
				sw[i], sw[j] = sw[j], sw[i]
			}
		}
		add(hex.EncodeToString(sw), "uuid byte-swapped")
		rv := make([]byte, len(b))
		for i := range b {
			rv[len(b)-1-i] = b[i]
		}
		add(hex.EncodeToString(rv), "uuid reversed")
		add(u[:16], "uuid EUI-64")
		add(u[16:], "uuid EUI-64")
	}
	return out
}

const qNamespaceLabels = `max by (cluster, svm, vserver, volume, qtree, path, namespace, name, uuid, node, nsid, subsystem, nguid, eui, eui64, serial, serial_number) (last_over_time(namespace_labels[6h]))`
const qNamespaceSize = `max by (cluster, svm, vserver, uuid, path) (last_over_time(namespace_size[6h]))`

// namespacesFrom reads namespace_labels (and namespace_size by uuid, or by
// path). A namespace without a cluster or a name is left out; one uuid (or
// path) twice keeps the first. Pure, for tests.
func namespacesFrom(ss, sizes []metrics.Series) []Namespace {
	size := map[string]int64{}
	for _, s := range sizes {
		if f, ok := last(s); ok {
			v, ok := sizeOf(f)
			if !ok {
				continue
			}
			l := lunPathLabels(s.Labels)
			if l["uuid"] != "" { // no uuid: no key shared with every uuid-less namespace
				size[l["cluster"]+"\x00"+strings.ToLower(l["uuid"])] = v
			}
			size[l["cluster"]+"\x00\x00"+l["svm"]+"\x00"+l["volume"]+"\x00"+l["lun"]] = v
		}
	}
	var out []Namespace
	seen := map[string]bool{}
	for _, s := range ss {
		l := s.Labels
		if l["path"] == "" && l["namespace"] != "" && strings.Contains(l["namespace"], "/") {
			l = withLabel(l, "path", l["namespace"])
		}
		l = lunPathLabels(withLabel(l, "lun", firstLabel(l, "lun", "name")))
		n := Namespace{Cluster: l["cluster"], SVM: l["svm"], Volume: l["volume"], Qtree: l["qtree"], Name: firstLabel(l, "lun", "namespace"),
			Node: firstLabel(l, "node", "location_node"), UUID: strings.ToLower(firstLabel(l, "uuid")), NSID: firstLabel(l, "nsid"), Subsystem: firstLabel(l, "subsystem")}
		for _, k := range []string{"nguid", "eui", "eui64", "serial", "serial_number"} {
			if v := firstLabel(l, k); v != "" {
				n.Extra = append(n.Extra, v)
			}
		}
		if n.Cluster == "" || n.Name == "" {
			continue
		}
		key := n.Cluster + "\x00" + n.UUID
		if n.UUID == "" {
			key = n.Cluster + "\x00\x00" + n.SVM + "\x00" + n.Volume + "\x00" + n.Name
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		if n.UUID != "" {
			n.SizeBytes = size[n.Cluster+"\x00"+n.UUID]
		}
		if n.SizeBytes == 0 {
			n.SizeBytes = size[n.Cluster+"\x00\x00"+n.SVM+"\x00"+n.Volume+"\x00"+n.Name]
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return fmt.Sprint(a.Cluster, "\x00", a.SVM, "\x00", a.Volume, "\x00", a.Name, "\x00", a.UUID) < fmt.Sprint(b.Cluster, "\x00", b.SVM, "\x00", b.Volume, "\x00", b.Name, "\x00", b.UUID)
	})
	return out
}

func withLabel(l map[string]string, k, v string) map[string]string {
	m := make(map[string]string, len(l)+1)
	for a, b := range l {
		m[a] = b
	}
	if m[k] == "" {
		m[k] = v
	}
	return m
}
