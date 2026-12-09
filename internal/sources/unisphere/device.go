package unisphere

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// Device latency is read on demand only (storage-group level is the bulk
// pull). Unisphere's per-device query is
//
//	POST /univmax/restapi/performance/Volume/metrics
//	{systemId, volumeStartRange, volumeEndRange, dataFormat, startDate, endDate, metrics}
//
// with a window of at most 60 minutes (Dell KB 000214283). Unisphere keeps
// device data only for devices in a storage group that is in a masking view;
// its error text is shown as is otherwise.
const pathVolumeMetrics = "/univmax/restapi/performance/Volume/metrics"

// MaxDeviceWindow is the longest window Unisphere accepts for one device query.
const MaxDeviceWindow = 60 * time.Minute

// DeviceMetrics are the per-device values the device page shows.
var DeviceMetrics = []string{"ResponseTime", "ReadResponseTime", "WriteResponseTime", "IoRate", "HostMBs"}

// DevicePoint is one 5-minute sample of one device.
type DevicePoint struct {
	Time   time.Time
	Values map[string]float64
}

// DeviceLatency reads one device's samples for the window ending at end.
func (c *Client) DeviceLatency(ctx context.Context, array, dev string, end time.Time, window time.Duration) ([]DevicePoint, error) {
	if window <= 0 || window > MaxDeviceWindow {
		window = MaxDeviceWindow
	}
	if array == "" || dev == "" {
		return nil, errors.New("array and device are required")
	}
	body := map[string]any{
		"systemId": array, "volumeStartRange": dev, "volumeEndRange": dev, "dataFormat": "Average",
		"startDate": end.Add(-window).UnixMilli(), "endDate": end.UnixMilli(), "metrics": DeviceMetrics,
	}
	var out struct {
		ResultList struct {
			Result []map[string]any `json:"result"`
		} `json:"resultList"`
	}
	if err := c.http.PostJSON(ctx, pathVolumeMetrics, body, &out); err != nil {
		return nil, fmt.Errorf("unisphere device %s/%s: %w", array, dev, err)
	}
	rows := flattenVolumeRows(out.ResultList.Result) // vendor shape: nested under volumeResult (perf3.go)
	pts := make([]DevicePoint, 0, len(rows))
	for _, r := range rows {
		ts, ok := anyTime(r["timestamp"])
		if !ok {
			ts, ok = anyTime(r["Timestamp"])
		}
		if !ok {
			continue
		}
		p := DevicePoint{Time: ts, Values: map[string]float64{}}
		for _, m := range DeviceMetrics {
			if v, ok := anyPerf(r[m]); ok {
				p.Values[m] = v
			}
		}
		pts = append(pts, p)
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Time.Before(pts[j].Time) })
	return pts, nil
}
