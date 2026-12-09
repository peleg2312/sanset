package unisphere

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Per-device numbers in bulk (unisphere.device_metrics, docs/per-lun.md).
// The same call as the on-demand device read (device.go), asked for a range
// of device ids: one call per array and DefaultDeviceRange devices every 5
// minutes. Unisphere keeps device numbers only for devices in a storage
// group with a masking view; other ids in the range answer nothing.

// DefaultDeviceRange is how many known devices one ranged call covers.
const DefaultDeviceRange = 1000

// DeviceBulkMetrics are the per-device fields stored, and their series.
var DeviceBulkMetrics = map[string]string{
	"WriteResponseTime": "sanset_powermax_device_write_response_time",
	"ReadResponseTime":  "sanset_powermax_device_read_response_time",
	"IoRate":            "sanset_powermax_device_io_rate",
	"HostMBs":           "sanset_powermax_device_host_mbs",
}

// deviceIDFields are the fields a ranged answer may name the device with.
var deviceIDFields = []string{"volumeId", "volume_id", "volumeID", "VolumeId", "deviceId", "device_id", "volume", "id"}

// ErrNoDeviceID: a ranged answer whose rows do not say which device they are.
var ErrNoDeviceID = errors.New("unisphere ranged device answer does not name the device of each row")

// DeviceRow is one 5-minute sample of one device.
type DeviceRow struct {
	Device string
	Time   time.Time
	Values map[string]float64
}

// maxIteratorPages caps the pages read of one ranged answer.
const maxIteratorPages = 50

// DeviceRangeMetrics reads every device from start to end (5-digit hex ids)
// for the window [from, to] (at most 60 minutes). single: start == end, the
// rows need not name their device.
func (c *Client) DeviceRangeMetrics(ctx context.Context, array, start, end string, from, to time.Time) ([]DeviceRow, error) {
	if to.Sub(from) > MaxDeviceWindow {
		from = to.Add(-MaxDeviceWindow)
	}
	names := make([]string, 0, len(DeviceBulkMetrics))
	for k := range DeviceBulkMetrics {
		names = append(names, k)
	}
	sort.Strings(names)
	body := map[string]any{
		"systemId": array, "volumeStartRange": start, "volumeEndRange": end, "dataFormat": "Average",
		"startDate": from.UnixMilli(), "endDate": to.UnixMilli(), "metrics": names,
	}
	var out iterPage
	if err := c.http.PostJSON(ctx, pathVolumeMetrics, body, &out); err != nil {
		return nil, fmt.Errorf("unisphere devices %s/%s-%s: %w", array, start, end, err)
	}
	res := out.ResultList.Result
	// More rows than the first page: Unisphere's iterator.
	for page := 0; out.ID != "" && out.Count > len(res) && page < maxIteratorPages; page++ {
		size := max(out.MaxPageSize, 1)
		from, to := len(res)+1, min(len(res)+size, out.Count)
		var next struct {
			Result []map[string]any `json:"result"`
		}
		p := "/univmax/restapi/common/Iterator/" + url.PathEscape(out.ID) + "/page?from=" + strconv.Itoa(from) + "&to=" + strconv.Itoa(to)
		if err := c.http.GetJSON(ctx, p, &next); err != nil {
			return nil, fmt.Errorf("unisphere devices %s/%s-%s page %d: %w", array, start, end, page+2, err)
		}
		if len(next.Result) == 0 {
			break
		}
		res = append(res, next.Result...)
	}
	return parseDeviceRows(res, start, end)
}

type iterPage struct {
	ID          string `json:"id"`
	Count       int    `json:"count"`
	MaxPageSize int    `json:"maxPageSize"`
	ResultList  struct {
		Result []map[string]any `json:"result"`
	} `json:"resultList"`
}

// parseDeviceRows turns ranged-answer rows into samples. A row with no
// device field belongs to start only when the range is one device. In a
// range, rows without a device (a summary row, one odd row) are left out;
// ErrNoDeviceID only when NO row names its device. Timestamps and values are
// read leniently (text, epoch seconds); NaN, "N/A" and -1 are left out.
func parseDeviceRows(rows []map[string]any, start, end string) ([]DeviceRow, error) {
	rows = flattenVolumeRows(rows) // vendor shape: rows nested under volumeResult (perf3.go)
	out := make([]DeviceRow, 0, len(rows))
	noDev := 0
	for _, r := range rows {
		ts, ok := anyTime(r["timestamp"])
		if !ok {
			ts, ok = anyTime(r["Timestamp"])
		}
		if !ok {
			continue
		}
		dev := rowDevice(r)
		if dev == "" {
			if start != end {
				noDev++
				continue
			}
			dev = start
		}
		row := DeviceRow{Device: devKey(dev), Time: ts, Values: map[string]float64{}}
		for k := range DeviceBulkMetrics {
			if v, ok := anyPerf(r[k]); ok {
				row.Values[k] = v
			}
		}
		out = append(out, row)
	}
	if noDev > 0 && len(out) == 0 {
		return nil, ErrNoDeviceID
	}
	return out, nil
}

// deviceChunks splits an array's devices in storage groups into ranged
// calls of at most n devices each, in device id order.
func deviceChunks(vols []Volume, n int) [][]Volume {
	if n <= 0 {
		n = DefaultDeviceRange
	}
	var in []Volume
	for _, v := range vols {
		if len(v.SGs) > 0 && v.ID != "" {
			in = append(in, v)
		}
	}
	sort.Slice(in, func(i, j int) bool { return devLess(in[i].ID, in[j].ID) })
	var out [][]Volume
	for i := 0; i < len(in); i += n {
		out = append(out, in[i:min(i+n, len(in))])
	}
	return out
}

// devLess orders device ids as numbers (hex), then as text.
func devLess(a, b string) bool {
	x, e1 := strconv.ParseUint(a, 16, 64)
	y, e2 := strconv.ParseUint(b, 16, 64)
	if e1 == nil && e2 == nil && x != y {
		return x < y
	}
	return a < b
}

// deviceSamples turns rows newer than after into samples (source time),
// labelled array, device and naa (the LUN list sorts by NAA). It returns the
// newest timestamp and how many of the chunk's devices answered nothing.
func deviceSamples(instance, array string, chunk []Volume, rows []DeviceRow, after time.Time) ([]metrics.Sample, time.Time, int) {
	naa := make(map[string]string, len(chunk))
	id := make(map[string]string, len(chunk)) // as the inventory spells it (the topology's dev_id)
	for _, v := range chunk {
		naa[devKey(v.ID)], id[devKey(v.ID)] = strings.ToLower(v.NAA), v.ID
	}
	seen := map[string]bool{}
	var out []metrics.Sample
	newest := after
	for _, r := range rows {
		n, ok := naa[r.Device]
		if !ok {
			continue // an id in the range that SANset does not list
		}
		seen[r.Device] = true
		if !r.Time.After(after) {
			continue
		}
		if r.Time.After(newest) {
			newest = r.Time
		}
		for k, v := range r.Values {
			out = append(out, metrics.NewSample(DeviceBulkMetrics[k], v, r.Time,
				metrics.L("array", array), metrics.L("device", id[r.Device]), metrics.L("naa", n), metrics.L("instance", instance)))
		}
	}
	return out, newest, len(naa) - len(seen)
}
