package unisphere

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Volume is one PowerMax device: the WWN hosts see (the NAA), its size and
// the storage groups it is in.
type Volume struct {
	ID        string   `json:"id"`             // device id, e.g. 00ABC
	Name      string   `json:"name,omitempty"` // identifier (volume name)
	NAA       string   `json:"naa"`            // naa.<effective wwn>
	SizeBytes int64    `json:"size_bytes"`
	SGs       []string `json:"sgs,omitempty"`
	// AllocBytes is the space the device holds in its SRP (allocated_percent
	// of its size): what deleting it gives back. Nil when not reported.
	AllocBytes *int64 `json:"alloc_bytes,omitempty"`
	// Borrowed: the device answers with another device's identity (its
	// effective WWN is not its own WWN): the R2 of an SRDF/Metro pair or the
	// target of a non-disruptive migration. Hosts see one NAA for both.
	Borrowed bool `json:"borrowed,omitempty"`
}

// ArrayInventory is the devices and front-end ports of one array.
type ArrayInventory struct {
	Array   string   `json:"array"`
	Volumes []Volume `json:"volumes"`
	Ports   []Port   `json:"ports,omitempty"`
	// Masking is the array's masking views, port groups and initiator
	// groups; nil when not read (impact then judges lanes by zoning alone).
	Masking *Masking `json:"masking,omitempty"`
	// Ucode is the array's PowerMaxOS code ("ucode" of
	// /sloprovisioning/symmetrix/{id}, e.g. 10.1.0.2), for the version
	// history and the Rollouts page. Empty when unread.
	Ucode string `json:"ucode,omitempty"`
}

// Port is one front-end port: its id as the FEPort performance category
// names it ("FA-1D:4") and the WWPN it logs in to the fabric with. It maps a
// zoned target WWPN to the FEPort and FEDirector metrics.
type Port struct {
	ID   string `json:"id"`
	WWPN string `json:"wwpn"`
}

// Director is the director part of a port id: "FA-1D:4" -> "FA-1D".
func (p Port) Director() string {
	d, _, _ := strings.Cut(p.ID, ":")
	return d
}

// Inventory is every array of one Unisphere server; saved hourly as JSON.
type Inventory struct {
	Source    string           `json:"source"`
	Version   string           `json:"version"`
	Collected time.Time        `json:"collected"`
	Arrays    []ArrayInventory `json:"arrays"`
}

// Hash is stable for the same content.
func (inv *Inventory) Hash() string {
	c := *inv
	c.Collected = time.Time{}
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Save writes dir/powermax-<source>.json atomically.
func (inv *Inventory) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, "powermax-"+inv.Source+".json")
	if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// LoadDir reads every saved PowerMax inventory in dir.
func LoadDir(dir string) ([]*Inventory, error) {
	files, err := filepath.Glob(filepath.Join(dir, "powermax-*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Inventory
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var inv Inventory
		if err := json.Unmarshal(b, &inv); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, &inv)
	}
	return out, nil
}

// volumeFields are the enhanced-API attributes SANset reads. The attribute
// names are not published per release; if Unisphere rejects the select
// (400), Volumes asks once more without it and picks the fields by name.
var volumeFields = []string{"id", "identifier", "wwn", "effective_wwn", "cap_gb", "allocated_percent", "storage_groups.id"}

// Volumes reads every device of an array with its WWN, size and storage groups.
func (c *Client) Volumes(ctx context.Context, array string) ([]Volume, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/volumes"
	var raw json.RawMessage
	err := c.http.GetJSON(ctx, base+"?"+url.Values{"select": {strings.Join(volumeFields, ",")}}.Encode(), &raw)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		slog.Warn("unisphere volumes: select refused, reading all attributes", "source", c.src.Name, "array", array, "err", err)
		err = c.http.GetJSON(ctx, base, &raw)
	}
	if err != nil {
		return nil, err
	}
	return parseVolumes(raw)
}

func parseVolumes(raw json.RawMessage) ([]Volume, error) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("unexpected volume list shape: %w", err)
		}
		found := false
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("no volume list in response (keys: %s)", keys(obj))
		}
	}
	out := make([]Volume, 0, len(items))
	for _, it := range items {
		v := Volume{ID: strOf(it["id"]), Name: strOf(it["identifier"])}
		own := strOf(it["wwn"])
		wwn := strOf(it["effective_wwn"])
		if wwn == "" {
			wwn = own
		}
		if wwn != "" {
			v.NAA = kuparashit.NormNAA(wwn)
		}
		v.Borrowed = own != "" && kuparashit.NormNAA(own) != v.NAA
		if gb, ok := numOf(it["cap_gb"]); ok {
			v.SizeBytes = int64(gb * (1 << 30))
		} else if mb, ok := numOf(it["cap_mb"]); ok {
			v.SizeBytes = int64(mb * (1 << 20))
		}
		if pct, ok := numOf(it["allocated_percent"]); ok && v.SizeBytes > 0 {
			b := int64(float64(v.SizeBytes) * min(max(pct, 0), 100) / 100)
			v.AllocBytes = &b
		}
		v.SGs = sgNames(it["storage_groups"])
		if v.SGs == nil {
			v.SGs = sgNames(it["storage_group_ids"])
		}
		if v.ID != "" {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// portFields are the attributes asked for; as with volumes, a refused select
// falls back to every attribute and the fields are picked by name.
var portFields = []string{"id", "identifier", "wwn", "port_wwn"}

// Ports reads an array's ports with their WWPNs. Ports without a WWPN
// (iSCSI, NVMe/TCP, back-end) are left out.
func (c *Client) Ports(ctx context.Context, array string) ([]Port, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/ports"
	var raw json.RawMessage
	err := c.http.GetJSON(ctx, base+"?"+url.Values{"select": {strings.Join(portFields, ",")}}.Encode(), &raw)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		err = c.http.GetJSON(ctx, base, &raw)
	}
	if err != nil {
		return nil, err
	}
	return parsePorts(raw)
}

func parsePorts(raw json.RawMessage) ([]Port, error) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("unexpected port list shape: %w", err)
		}
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				break
			}
		}
	}
	var out []Port
	for _, it := range items {
		p := Port{ID: strings.ToUpper(strings.ReplaceAll(strOf(it["id"]), " ", ""))}
		for _, k := range []string{"identifier", "wwn", "port_wwn", "wwpn"} {
			if w := kuparashit.NormWWPN(strOf(it[k])); isWWPN(w) {
				p.WWPN = w
				break
			}
		}
		if p.ID != "" && p.WWPN != "" {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func isWWPN(s string) bool { return len(s) == 23 && strings.Count(s, ":") == 7 }

// sgNames reads ["SG1"], [{"id":"SG1"}] or [{"storage_group_id":"SG1"}].
func sgNames(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range list {
		switch t := x.(type) {
		case string:
			out = append(out, t)
		case map[string]any:
			for _, k := range []string{"id", "storage_group_id", "name"} {
				if s := strOf(t[k]); s != "" {
					out = append(out, s)
					break
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func numOf(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}
