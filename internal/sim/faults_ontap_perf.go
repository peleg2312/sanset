package sim

import (
	"bytes"
	"strings"
)

// ONTAP (Harvest) fault modes, second pass: shapes that break the reads
// after the inventory (per-LUN numbers, reclaim, sums) on a real site.
const (
	// FaultONTAPPerfLUNPath: ntap-01's perf lun_* series (lun_total_ops,
	// lun_avg_*_latency, ...) carry the full path in lun and vserver for svm
	// (a hand-written or ZapiPerf-style template), while its lun_labels and
	// lun_size keep the default names.
	FaultONTAPPerfLUNPath = "ontap-perf-lun-path"
	// FaultONTAPTwoPollers: ntap-01 is polled by two Harvest pollers: every
	// lun_*, volume_* and ems_events series is served twice, the second
	// with datacenter="sim-b".
	FaultONTAPTwoPollers = "ontap-two-pollers"
)

func init() { FaultModes = append(FaultModes, FaultONTAPPerfLUNPath, FaultONTAPTwoPollers) }

// ontapPollerFaultBody: ontap-two-pollers on the static part.
func (e *Estate) ontapPollerFaultBody(idx int, body []byte) []byte {
	if idx != 0 || !e.Fault(FaultONTAPTwoPollers) {
		return body
	}
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(string(body), "\n") {
		out.WriteString(line)
		if strings.HasPrefix(line, "lun_") || strings.HasPrefix(line, "volume_") || strings.HasPrefix(line, "ems_events{") {
			out.WriteString(strings.Replace(line, `datacenter="sim"`, `datacenter="sim-b"`, 1))
		}
	}
	return out.Bytes()
}

// ontapPerfFault rewrites the perf part (b) for ontap-perf-lun-path and
// ontap-two-pollers.
func (e *Estate) ontapPerfFault(idx int, b *bytes.Buffer) {
	if idx != 0 || !e.Fault(FaultONTAPPerfLUNPath) && !e.Fault(FaultONTAPTwoPollers) {
		return
	}
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(b.String(), "\n") {
		if e.Fault(FaultONTAPPerfLUNPath) && strings.HasPrefix(line, "lun_") {
			lun, vol := reLUNLabel.FindStringSubmatch(line), reVolLabel.FindStringSubmatch(line)
			if lun != nil && vol != nil {
				line = strings.Replace(line, `lun="`+lun[1]+`"`, `lun="/vol/`+vol[1]+"/"+lun[1]+`"`, 1)
				line = reSVMLabel.ReplaceAllString(line, `vserver="`)
			}
		}
		out.WriteString(line)
	}
	*b = *bytes.NewBuffer(e.ontapPollerFaultBody(idx, out.Bytes()))
}
