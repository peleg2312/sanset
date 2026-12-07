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
}

// ArrayInventory is the devices of one array.
type ArrayInventory struct {
	Array   string   `json:"array"`
	Volumes []Volume `json:"volumes"`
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
var volumeFields = []string{"id", "identifier", "wwn", "effective_wwn", "cap_gb", "storage_groups.id"}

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
		wwn := strOf(it["effective_wwn"])
		if wwn == "" {
			wwn = strOf(it["wwn"])
		}
		if wwn != "" {
			v.NAA = kuparashit.NormNAA(wwn)
		}
		if gb, ok := numOf(it["cap_gb"]); ok {
			v.SizeBytes = int64(gb * (1 << 30))
		} else if mb, ok := numOf(it["cap_mb"]); ok {
			v.SizeBytes = int64(mb * (1 << 20))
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
