package sim

import "slices"

// FaultAriaPeakKeys: this Aria keeps the "within collection cycle" peaks
// (Broadcom KB 444403) under its own names, per disk and as an aggregate,
// and not the default virtualDisk|readLatency_peak / writeLatency_peak,
// which come back empty. GET resources/{id}/statkeys lists the KB keys.
const FaultAriaPeakKeys = "aria-peak-keys"

func init() { FaultModes = append(FaultModes, FaultAriaPeakKeys) }

// ariaKBPeakKeys are the peak keys this "version" has.
var ariaKBPeakKeys = []string{
	"virtualDisk|peakReadLatency", "virtualDisk|peakWriteLatency",
	"virtualDisk:scsi0:0|vDiskPeakLatency", "virtualDisk:Aggregate of all instances|vDiskPeakLatency",
	"virtualDisk:Aggregate of all instances|peakNumberReadAveraged", "virtualDisk:Aggregate of all instances|peakNumberWriteAveraged",
	"guest|Peak Disk Queue",
	"virtualDisk|read_peak", "virtualDisk|write_peak", // throughput (KBps), as read_average
}

// ariaPeakAnswer says whether key k is answered: under the fault the
// default peak keys are not, the KB ones are; without it the KB ones are not.
func (e *Estate) ariaPeakAnswer(k string) bool {
	if !e.Fault(FaultAriaPeakKeys) {
		return !slices.Contains(ariaKBPeakKeys, k)
	}
	return k != "virtualDisk|readLatency_peak" && k != "virtualDisk|writeLatency_peak"
}

// ariaPeakStatKeys adds the KB peak keys to a statkeys answer under the fault.
func (e *Estate) ariaPeakStatKeys(keys []string) []string {
	if !e.Fault(FaultAriaPeakKeys) {
		return keys
	}
	return append(keys, ariaKBPeakKeys...)
}
