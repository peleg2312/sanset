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
		"startDate": end.Add(-window).UnixMilli(), "endDate": end.UnixMilli(), "metrics": vendorDeviceMetrics,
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
			if v, ok := deviceValue(r, m); ok {
				p.Values[m] = v
			}
		}
		pts = append(pts, p)
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Time.Before(pts[j].Time) })
	return pts, nil
}

// vendorDeviceMetrics are the Volume metric names Dell's own code asks for
// (PyU4V / the performance guide). HostMBs and ResponseTime are not among
// them for a device: a Unisphere that refuses unknown names with 400 would
// fail every device call, so SANset asks these and derives the two totals.
var vendorDeviceMetrics = []string{"MBRead", "MBWritten", "Reads", "Writes", "ReadResponseTime", "WriteResponseTime", "IoRate"}

// deviceValue reads metric m of a row: as given, or derived from the vendor
// parts (HostMBs = MBRead + MBWritten; ResponseTime = the read and write
// times weighted by Reads and Writes).
func deviceValue(r map[string]any, m string) (float64, bool) {
	if v, ok := anyPerf(r[m]); ok {
		return v, true
	}
	switch m {
	case "HostMBs":
		rd, ok1 := anyPerf(r["MBRead"])
		wr, ok2 := anyPerf(r["MBWritten"])
		if !ok1 && !ok2 {
			return 0, false
		}
		return rd + wr, true
	case "ResponseTime":
		rt, ok1 := anyPerf(r["ReadResponseTime"])
		wt, ok2 := anyPerf(r["WriteResponseTime"])
		rn, _ := anyPerf(r["Reads"])
		wn, _ := anyPerf(r["Writes"])
		switch {
		case ok1 && ok2 && rn+wn > 0:
			return (rt*rn + wt*wn) / (rn + wn), true
		case ok1 && ok2:
			return (rt + wt) / 2, true
		case ok1 && wn == 0:
			return rt, true
		case ok2 && rn == 0:
			return wt, true
		}
	}
	return 0, false
}
