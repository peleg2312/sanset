package sim

import (
	"bytes"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// Harvest release shapes (docs/vendor/harvest.md, read from NetApp's own
// templates at each tag of github.com/NetApp/harvest). The fake exporter
// serves Harvest 26.11's shapes; Estate.HarvestVersion (sansim
// -harvest-version) or the modes below make it serve an older release's:
//   - before 26.02: lun_labels has no serial_hex (Rest lun.yaml read
//     api/storage/luns without serial_number; ZAPI never had one);
//   - before 25.11: no lun_total_ops (the lun perf templates got
//     "total_ops ADD read_ops write_ops" in 25.11), only lun_read_ops and
//     lun_write_ops;
//   - before 22.11: RestPerf lun latencies are lun_average_read_latency and
//     lun_average_write_latency (renamed to lun_avg_* in 22.11).
const (
	// FaultHarvestOld: ntap-01's Harvest is 24.05 (a site's own, older
	// Harvest): no serial_hex on lun_labels, no lun_total_ops.
	FaultHarvestOld = "ontap-harvest-old"
	// FaultHarvestOldTemplate: as ontap-harvest-old, plus SANset's
	// sanset_lun_serial.yaml template added to that Harvest: a
	// lun_serial_labels series with the raw serial_number for each LUN.
	FaultHarvestOldTemplate = "ontap-harvest-old-template"
)

func init() { FaultModes = append(FaultModes, FaultHarvestOld, FaultHarvestOldTemplate) }

// harvestRelease is the Harvest release cluster idx serves, as YYMM (2405),
// 0 for the newest shapes.
func (e *Estate) harvestRelease(idx int) int {
	if idx == 0 && (e.Fault(FaultHarvestOld) || e.Fault(FaultHarvestOldTemplate)) {
		return 2405
	}
	return HarvestRelease(e.HarvestVersion)
}

// HarvestRelease reads "24.05", "24.05.1" or "v22.08.0" as 2405, 2208; 0
// when empty or unreadable.
func HarvestRelease(v string) int {
	f := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(f) < 2 {
		return 0
	}
	y, e1 := strconv.Atoi(f[0])
	m, e2 := strconv.Atoi(f[1])
	if e1 != nil || e2 != nil || y < 20 || y > 99 || m < 1 || m > 12 {
		return 0
	}
	return y*100 + m
}

var reSerialHexLabel = regexp.MustCompile(`,?serial_hex="([0-9a-fA-F]*)"`)

// harvestReleaseBody rewrites an exposition body to release rel's shapes.
func (e *Estate) harvestReleaseBody(idx int, body []byte) []byte {
	rel := e.harvestRelease(idx)
	if rel == 0 {
		return body
	}
	tmpl := idx == 0 && e.Fault(FaultHarvestOldTemplate)
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(string(body), "\n") {
		switch {
		case rel < 2511 && strings.HasPrefix(line, "lun_total_ops{"):
			continue
		case rel < 2602 && strings.HasPrefix(line, "lun_labels{"):
			m := reSerialHexLabel.FindStringSubmatch(line)
			line = reSerialHexLabel.ReplaceAllString(line, "")
			line = strings.Replace(line, "{,", "{", 1)
			if tmpl && m != nil {
				if raw, err := hex.DecodeString(m[1]); err == nil {
					sl := strings.Replace(line, "lun_labels{", `lun_serial_labels{serial_number="`+string(raw)+`",`, 1)
					out.WriteString(sl)
				}
			}
		case rel < 2211 && strings.HasPrefix(line, "lun_avg_"):
			line = strings.Replace(line, "lun_avg_", "lun_average_", 1)
		}
		out.WriteString(line)
	}
	return out.Bytes()
}
