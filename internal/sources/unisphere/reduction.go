package unisphere

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// SGReduction is one storage group's data reduction: the data that could be
// reduced, the data that could not (already compressed or encrypted), and
// the reduction ratio. Encrypted data does not reduce, so a sudden rise of
// the unreducible share is a ransomware signal (docs/ransomware.md).
type SGReduction struct {
	SG                     string
	Reducible, Unreducible float64 // bytes
	DRR                    float64 // x:1; 0 = not reported
	HaveRed, HaveUnred     bool
}

// Field names are NOT verified against a live Unisphere 10.1/10.2 (the
// "Reducible DRR" and "Unreducible Data" columns exist in the UI per SG; the
// REST names were not found). These are the likely ones, after PyU4V's and the
// classic API's naming; the parser takes any of them and the probe prints which
// came back. docs/ransomware.md, "Assumptions to check on site".
var (
	sgReductionFields = []string{"id", "data_reduction_ratio", "data_reduction_ratio_to_one", "reducible_data_gb", "unreducible_data_gb"}
	reducibleKeys     = []string{"reducible_data_gb", "reducible_capacity_gb", "reducible_gb", "reducible_data_tb"}
	unreducibleKeys   = []string{"unreducible_data_gb", "unreducible_capacity_gb", "unreducible_gb", "unreducible_data_tb"}
	drrKeys           = []string{"data_reduction_ratio", "reducible_data_reduction_ratio", "data_reduction_ratio_to_one", "drr", "compression_ratio_to_one"}
)

// StorageGroups lists an array's storage group ids and, in the same call,
// their data reduction: the hourly id list asks for the reduction fields too,
// so the ransomware signal costs no extra call. A refused select (400: a field
// this release does not know) falls back to the plain id list, with no
// reduction numbers (the probe and the Ransomware page say so).
func (c *Client) StorageGroups(ctx context.Context, array string) ([]string, []SGReduction, error) {
	key := c.src.Name + "|" + array + "|storage-groups-enhanced-missing"
	if c.learn.has(key) {
		ids, err := c.storageGroupsClassic(ctx, array)
		return ids, nil, err
	}
	ids, dr, err := c.storageGroupsEnhanced(ctx, array)
	if err != nil && isMissingPath(err) {
		c.learn.set(key, nil)
		ids, cerr := c.storageGroupsClassic(ctx, array)
		if cerr != nil {
			return nil, nil, fmt.Errorf("enhanced list: %v; classic list: %w", err, cerr)
		}
		return ids, nil, nil
	}
	return ids, dr, err
}

func (c *Client) storageGroupsEnhanced(ctx context.Context, array string) ([]string, []SGReduction, error) {
	base := "/univmax/rest/v1/systems/" + url.PathEscape(array) + "/storage-groups"
	var raw json.RawMessage
	dropped, err := c.selectList(ctx, base, c.src.Name+"|"+array+"|storage-groups", []string{"id"}, sgReductionFields[1:], &raw)
	if _, bad := isBadRequest(err); bad {
		// Even the bare id select is refused: the plain id list, no numbers.
		ids, err := c.ListIDs(ctx, array, "storage-groups")
		return ids, nil, err
	}
	if err != nil {
		return nil, nil, err
	}
	if len(dropped) > 0 && c.reductionNoteDue(array, len(dropped) == len(sgReductionFields)-1) {
		sources.Problem(config.TypeUnisphere, c.src.Name, "sg_reduction_fields_refused",
			"array "+array+": Unisphere refused the data reduction fields "+strings.Join(dropped, ", ")+" of the storage-group list (400); the list is read without them (only the ransomware data-reduction signal is missing; nothing else is affected)")
	}
	ids, err := itemIDs(raw)
	if err != nil {
		return nil, nil, err
	}
	dr, _, err := parseSGReductions(raw)
	return ids, dr, err
}

// parseSGReductions also returns the reduction field names it found (for the probe).
func parseSGReductions(raw json.RawMessage) ([]SGReduction, []string, error) {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, nil, fmt.Errorf("unexpected storage group list shape: %w", err)
		}
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				break
			}
		}
	}
	found := map[string]bool{}
	pick := func(it map[string]any, ks []string) (float64, bool) {
		for _, k := range ks {
			v, ok := numOf(it[k])
			if !ok {
				if s, isStr := it[k].(string); isStr { // "3.2:1"
					var f float64
					if _, err := fmt.Sscanf(strings.TrimSpace(s), "%g", &f); err == nil {
						v, ok = f, true
					}
				}
			}
			if ok {
				found[k] = true
				if strings.HasSuffix(k, "_tb") {
					v *= 1024
				}
				return v, true
			}
		}
		return 0, false
	}
	var out []SGReduction
	for _, it := range items {
		id := strOf(it["id"])
		if id == "" {
			id = strOf(it["storageGroupId"])
		}
		if id == "" {
			continue
		}
		r := SGReduction{SG: id}
		if gb, ok := pick(it, reducibleKeys); ok {
			r.Reducible, r.HaveRed = gb*(1<<30), true
		}
		if gb, ok := pick(it, unreducibleKeys); ok {
			r.Unreducible, r.HaveUnred = gb*(1<<30), true
		}
		if x, ok := pick(it, drrKeys); ok {
			r.DRR = x
		}
		if r.HaveRed || r.HaveUnred || r.DRR > 0 {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SG < out[j].SG })
	var names []string
	for k := range found {
		names = append(names, k)
	}
	sort.Strings(names)
	return out, names, nil
}

func reductionSamples(instance, array string, rs []SGReduction, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, r := range rs {
		l := []metrics.Label{metrics.L("instance", instance), metrics.L("array", array), metrics.L("sg", r.SG)}
		if r.HaveRed {
			out = append(out, metrics.NewSample("sanset_powermax_sg_reducible_bytes", r.Reducible, now, l...))
		}
		if r.HaveUnred {
			out = append(out, metrics.NewSample("sanset_powermax_sg_unreducible_bytes", r.Unreducible, now, l...))
		}
		if r.DRR > 0 {
			out = append(out, metrics.NewSample("sanset_powermax_sg_drr", r.DRR, now, l...))
		}
	}
	return out
}

// ArrayInfo is the model and microcode of one array (for advisories).
type ArrayInfo struct {
	Model, Ucode string
	At           time.Time
}

// arrayInfoSample: sanset_powermax_array_info{array, model, ucode} = 1.
func arrayInfoSample(instance, array string, ai ArrayInfo, now time.Time) []metrics.Sample {
	if ai.Ucode == "" && ai.Model == "" {
		return nil
	}
	return []metrics.Sample{metrics.NewSample("sanset_powermax_array_info", 1, now,
		metrics.L("instance", instance), metrics.L("array", array), metrics.L("model", ai.Model), metrics.L("ucode", ai.Ucode))}
}

// reductionNoteDue says whether to note refused data-reduction fields for an
// array now: once a day per array, not every hourly id list (site, Dec 10:
// the same 400 showed every hour and read as an error).
func (c *Client) reductionNoteDue(array string, all bool) bool {
	k := array
	if all {
		k += "|all"
	}
	now := time.Now()
	reductionNoteMu.Lock()
	defer reductionNoteMu.Unlock()
	if t, ok := reductionNoted[c.src.Name+"|"+k]; ok && now.Sub(t) < 24*time.Hour {
		return false
	}
	reductionNoted[c.src.Name+"|"+k] = now
	return true
}

var (
	reductionNoteMu sync.Mutex
	reductionNoted  = map[string]time.Time{}
)
