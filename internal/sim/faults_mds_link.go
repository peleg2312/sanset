package sim

import (
	"fmt"
	"strings"
)

// Link counters and DIRL state (sources/mds linkcounters.go, dirl.go;
// diagnosis causes fab-link-reset, fab-fec-degrading, fab-dirl-active).
//
// Every switch's "show interface counters detailed" rows carry OLS, NOS,
// LRR, link failures, loss of sync and signal, and FEC corrected and
// uncorrected blocks, spelled per release: 9.2 and 8.4 rx_ols / tx_lrr /
// link_failures / fec_corrected_blocks; 9.4 input_ols / output_lrr /
// rx_link_faliures (Cisco's typo) / rx_fec_corrected_blks. 8.2 has no JSON
// for the command (mdsrelease.go). A few resets since boot and FEC
// corrections at a slow steady rate; nothing rises.
//
// "show fpm ingress-rate-limit status" (NX-OS 8.5(1)+) answers on 9.2 and
// 9.4 with the Cisco NX-API keys and lists no port unless a fault limits
// one; 8.2 and 8.4 do not know the command. Text form too.
//
// Faults, all on the first switch's FI uplinks (not fab-timeout-drops'
// second one):
//   - fab-link-reset: the third FI uplink re-initialises about 6 times an
//     hour (OLS in, LRR out), no credit loss, no CRC;
//   - fab-fec-degrading: the fourth FI uplink corrects about 40,000 FEC
//     blocks an hour and fails to correct about 4;
//   - fab-dirl-active: DIRL holds the first FI uplink at 40 % (dynamic). The
//     first switch's config turns DIRL on (mdsconfig.go, position 0).
const (
	FaultFabLinkReset    = "fab-link-reset"
	FaultFabFECDegrading = "fab-fec-degrading"
	FaultFabDIRLActive   = "fab-dirl-active"
)

func init() {
	FaultModes = append(FaultModes, FaultFabLinkReset, FaultFabFECDegrading, FaultFabDIRLActive)
}

// fiUplinkNth is the name of switch sw's k-th (from 0) physical FI uplink port.
func (e *Estate) fiUplinkNth(sw, k int) string {
	n := 0
	for _, p := range e.switchPorts(sw) {
		if p.fi > 0 && !p.virt {
			if n == k {
				return p.name
			}
			n++
		}
	}
	return ""
}

// FabLinkFaultPort names the port each link fault plants on (switch 0).
func (e *Estate) FabLinkFaultPort(fault string) string {
	switch fault {
	case FaultFabLinkReset:
		return e.fiUplinkNth(0, 2)
	case FaultFabFECDegrading:
		return e.fiUplinkNth(0, 3)
	case FaultFabDIRLActive:
		return e.fiUplinkNth(0, 0)
	}
	return ""
}

// mdsLinkCounters adds the link counters to one counters-detailed row.
func (e *Estate) mdsLinkCounters(row any, sw int, p swPort, now int64) {
	tot, _ := dig(row, "TABLE_total", "ROW_total").(map[string]any)
	if tot == nil || p.virt {
		return
	}
	boot := int64(fnvIdx(fmt.Sprint(sw)+p.name, 3)) // resets since the switch came up
	ols, lrr, nos := boot, boot, int64(0)
	fecOK, fecBad := now/3600*int64(1+fnvIdx(p.name, 20)), int64(0) // 1-20 corrected an hour, steady
	if sw == 0 && p.fi > 0 {
		if e.Fault(FaultFabLinkReset) && p.name == e.FabLinkFaultPort(FaultFabLinkReset) {
			ols += now / 1200 // 3 an hour in, answered by 3 LRR out: 6 an hour
			lrr += now / 1200
		}
		if e.Fault(FaultFabFECDegrading) && p.name == e.FabLinkFaultPort(FaultFabFECDegrading) {
			fecOK += now / 90 * 1000 // ~40,000 an hour
			fecBad += now / 900      // 4 an hour
		}
	}
	keys := map[string]string{"ols_in": "rx_ols", "ols_out": "tx_ols", "lrr_in": "rx_lrr", "lrr_out": "tx_lrr", "nos_in": "rx_nos", "nos_out": "tx_nos",
		"fail": "link_failures", "sync": "sync_loss", "signal": "signal_loss", "fec": "fec_corrected_blocks", "fecbad": "fec_uncorrected_blocks"}
	if e.mdsRelease(sw) == "9.4" {
		keys = map[string]string{"ols_in": "input_ols", "ols_out": "output_ols", "lrr_in": "input_lrr", "lrr_out": "output_lrr", "nos_in": "input_nos", "nos_out": "output_nos",
			"fail": "rx_link_faliures", "sync": "loss_of_sync", "signal": "loss_of_signal", "fec": "rx_fec_corrected_blks", "fecbad": "rx_fec_uncorrected_blks"}
	}
	for k, v := range map[string]int64{"ols_in": ols, "ols_out": 0, "lrr_in": 0, "lrr_out": lrr, "nos_in": nos, "nos_out": 0,
		"fail": boot, "sync": boot, "signal": 0, "fec": fecOK, "fecbad": fecBad} {
		tot[keys[k]] = fmt.Sprint(v)
	}
}

// mdsDIRLBody answers "show fpm ingress-rate-limit status" for switch sw;
// known false on releases before 8.5(1) (the command is not there).
func (e *Estate) mdsDIRLBody(sw int) (body any, known bool) {
	if rel := e.mdsRelease(sw); rel == "8.2" || rel == "8.4" {
		return nil, false
	}
	b := map[string]any{"dirl_configuration": map[string]any{"recovery_rate_perc": "5", "reduction_rate_perc": "50"}}
	if sw == 0 && e.Fault(FaultFabDIRLActive) {
		b["TABLE_interface_ingress_rate"] = map[string]any{"ROW_interface_ingress_rate": []any{map[string]any{
			"interface": e.FabLinkFaultPort(FaultFabDIRLActive), "ingress_rate_perc": "40.0000", "ingress_type": "dynamic",
			"prev_action": "reduction", "time": "Sat Dec 12 10:05:12 2026\n"}}}
	}
	return b, true
}

// dirlText prints the DIRL answer as NX-OS does.
func dirlText(body any) string {
	var b strings.Builder
	b.WriteString("DIRL reduction rate: 50%\nDIRL recovery rate: 5%\n\n")
	b.WriteString("Interface        Ingress-rate(%)   Rate-limit-type   Previous action   Last update time\n")
	b.WriteString("--------------------------------------------------------------------------------------\n")
	for _, r := range rows(body, "ingress_rate_perc") {
		fmt.Fprintf(&b, "%-16s %-17s %-17s %-17s %s\n", sv(r, "interface"), sv(r, "ingress_rate_perc"), sv(r, "ingress_type"), sv(r, "prev_action"), strings.TrimSpace(sv(r, "time")))
	}
	return b.String()
}
