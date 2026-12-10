package sim

import (
	"fmt"
	"math"
	"time"
)

// PowerMax inside the array (docs/diagnosis.md, "PowerMax: inside the array"):
// sansim serves the Unisphere numbers the deeper diagnosis reads, normal
// everywhere, and one fault mode per cause. Every mode hits the first array
// of unisphere-1; group modes its first storage group (sorted by name),
// the device mode that group's first device. Metric names: PyU4V 10.5
// performance_category_map (docs/vendor/powermax-performance.md).
const (
	FaultUniBEBusy      = "unisphere-be-busy"      // BEDirector PercentBusy 86-94 %, few compressed requests
	FaultUniCompression = "unisphere-compression"  // BEDirector 85-92 % busy, 80 % of its requests compressed
	FaultUniDriveRT     = "unisphere-drive-rt"     // DiskGroup ResponseTime 6-8 ms (normally 0.2-0.5)
	FaultUniWPLimit     = "unisphere-wp-limit"     // Array SystemWPEvents 30-50 per interval, PercentCacheWP normal
	FaultUniSGWP        = "unisphere-sg-wp"        // one group's WPCount at 93-99 % of its MaxWPThreshold
	FaultUniRDFBusy     = "unisphere-rdf-busy"     // RDFDirector PercentBusy 90-97 %, AvgIOServiceTime 4-6 ms
	FaultUniWritePacing = "unisphere-write-pacing" // one group's AvgWritePacedDelay 3-4 ms (SRDF/A write pacing)
	FaultUniXCopy       = "unisphere-xcopy"        // one group's VAAIXCopyMB 600-900 (Storage vMotion, clones)
	FaultUniReadMiss    = "unisphere-read-miss"    // one group's PercentReadHit 15-25 %, ReadMissResponseTime 5-7 ms
	FaultUniFEQueue     = "unisphere-fe-queue"     // FEDirector QueueDepthUtilization 88-96 %, PercentBusy normal
	FaultUniHotDevice   = "unisphere-hot-device"   // one device of a group answers in 20-30 ms (Volume/metrics)
)

var pmaxDeepModes = []string{FaultUniBEBusy, FaultUniCompression, FaultUniDriveRT, FaultUniWPLimit, FaultUniSGWP,
	FaultUniRDFBusy, FaultUniWritePacing, FaultUniXCopy, FaultUniReadMiss, FaultUniFEQueue, FaultUniHotDevice}

func init() { FaultModes = append(FaultModes, pmaxDeepModes...) }

// pmaxDeepIDs are the instances of the categories only the diagnosis reads.
func (e *Estate) pmaxDeepIDs(a int, cat string) []string {
	switch cat {
	case "BEDirector":
		return []string{"DN-1C", "DN-2C", "DN-3C", "DN-4C"}
	case "DiskGroup":
		return []string{"1"}
	case "RDFDirector":
		return []string{"RF-1E", "RF-2E"}
	}
	return nil
}

// deepHit: the mode is on and this is the array (and group) it hits.
func (e *Estate) deepHit(mode string, idx int, arrays []int, a int, sg string) bool {
	if !e.Fault(mode) || idx != 0 || len(arrays) == 0 || a != arrays[0] {
		return false
	}
	return sg == "" || sg == e.deepSG(a)
}

// deepSG is the storage group the group modes hit on array a.
func (e *Estate) deepSG(a int) string {
	if ks := sortedKeys(e.SGs[a]); len(ks) > 0 {
		return ks[0]
	}
	return ""
}

// pmaxDeepRow adds the diagnosis' fields to one category row (normal values),
// or the fault's.
func (e *Estate) pmaxDeepRow(idx int, arrays []int, a int, cat, id string, t time.Time, row map[string]any) map[string]any {
	n := func(k string) float64 { return noise(id+k, t.Unix()) }
	hit := func(mode string) bool { return e.deepHit(mode, idx, arrays, a, "") }
	ts := t.UnixMilli()
	switch cat {
	case "StorageGroup":
		ios, _ := row["HostIOs"].(float64)
		rd, _ := row["HostReads"].(float64)
		hitPct := 70 + 25*n("hit")
		row["PercentReadHit"] = hitPct
		row["HostReadHits"] = math.Round(rd * hitPct / 100)
		row["ReadMissResponseTime"] = 0.3 + 0.4*n("miss")
		row["AvgQOSDelayPerIO"] = 0.0
		row["AvgWritePacedDelay"] = 0.0
		row["MaxWPThreshold"] = 50000.0
		row["WPCount"] = math.Round(500 + 4000*n("wp"))
		row["VAAIXCopyMB"] = math.Round(3 * n("xc"))
		row["PercentCompressedTracks"] = 40 + 30*n("cmp")
		g := func(mode string) bool { return e.deepHit(mode, idx, arrays, a, id) }
		switch {
		case g(FaultUniSGWP):
			row["WPCount"] = math.Round(50000 * (0.93 + 0.06*n("wpf")))
		case g(FaultUniWritePacing):
			row["AvgWritePacedDelay"] = 3 + n("pace")
		case g(FaultUniXCopy):
			row["VAAIXCopyMB"] = 600 + 300*n("xcf")
		case g(FaultUniReadMiss):
			hitPct = 15 + 10*n("hitf")
			row["PercentReadHit"], row["HostReadHits"] = hitPct, math.Round(rd*hitPct/100)
			row["ReadMissResponseTime"] = 5 + 2*n("missf")
			row["ReadResponseTime"] = (100-hitPct)/100*6 + 0.1
		}
		_ = ios
	case "FEPort":
		row["AvgIOSize"] = 8 + 24*n("kb")
	case "FEDirector":
		if hit(FaultUniFEQueue) {
			row["QueueDepthUtilization"] = 88 + 8*n("qdf")
			row["PercentBusy"] = 20 + 20*n("busyf")
		}
	case "Array":
		row["SystemWPEvents"], row["DeviceWPEvents"] = 0.0, 0.0
		row["SystemMaxWPLimit"] = 3000000.0
		if hit(FaultUniWPLimit) {
			row["SystemWPEvents"] = math.Round(30 + 20*n("wpe"))
		}
	case "BEDirector":
		busy, reqs := 10+30*n("busy"), math.Round(2000+8000*n("req"))
		cmp := 0.2
		switch {
		case hit(FaultUniBEBusy):
			busy = 86 + 8*n("busyf")
		case hit(FaultUniCompression):
			busy, cmp = 85+7*n("busyf"), 0.8
		}
		row = map[string]any{"Timestamp": ts, "PercentBusy": busy, "Reqs": reqs, "IOs": reqs, "CompressedReqs": math.Round(reqs * cmp),
			"MBs": reqs * 16 / 1024, "PercentNonIOBusy": 2 + 3*n("nio")}
	case "DiskGroup":
		rt := 0.2 + 0.3*n("rt")
		if hit(FaultUniDriveRT) {
			rt = 6 + 2*n("rtf")
		}
		row = map[string]any{"Timestamp": ts, "ResponseTime": rt, "ReadResponseTime": rt * 0.9, "WriteResponseTime": rt * 1.2,
			"PercentBusy": 10 + 20*n("busy"), "IOs": math.Round(20000 * n("io"))}
	case "RDFDirector":
		busy, svc := 10+25*n("busy"), 0.3+0.5*n("svc")
		if hit(FaultUniRDFBusy) {
			busy, svc = 90+7*n("busyf"), 4+2*n("svcf")
		}
		row = map[string]any{"Timestamp": ts, "PercentBusy": busy, "AvgIOServiceTime": svc, "IOs": math.Round(3000 * n("io"))}
	}
	row = e.comboRow(a, cat, id, t, row) // combined causes (faults_combo.go)
	return row
}

// pmaxDeepDevice: the hot device of unisphere-hot-device.
func (e *Estate) pmaxDeepDevice(idx int, arrays []int, a int, dev *Device, row map[string]any) map[string]any {
	sg := e.deepSG(a)
	if !e.deepHit(FaultUniHotDevice, idx, arrays, a, "") || len(dev.SGs) == 0 || dev.SGs[0] != sg || dev.ID != e.deepDevice(a, sg) {
		return row
	}
	rt := 20 + 10*noise(dev.NAA+"hot", time.Now().Unix()/300)
	row["ResponseTime"], row["ReadResponseTime"], row["WriteResponseTime"] = rt, rt*0.8, rt*1.2
	return row
}

// deepDevice is the first device (by id) of group sg on array a.
func (e *Estate) deepDevice(a int, sg string) string {
	best := ""
	for _, d := range e.ByArray[a] {
		if len(d.SGs) > 0 && d.SGs[0] == sg && (best == "" || d.ID < best) {
			best = d.ID
		}
	}
	return best
}

// DeepFaultTarget names what a mode hits on unisphere-1 (tests, docs).
func (e *Estate) DeepFaultTarget(arrays []int) string {
	if len(arrays) == 0 {
		return ""
	}
	a := arrays[0]
	return fmt.Sprintf("array %s, group %s, device %s", e.ArrayIDs[a], e.deepSG(a), e.deepDevice(a, e.deepSG(a)))
}
