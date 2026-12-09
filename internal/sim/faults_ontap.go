package sim

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ONTAP (Harvest) fault modes: the shapes a real Harvest serves that the
// tidy default exporter does not (docs/simulation.md).
const (
	// FaultONTAPLUNPath: ntap-01's lun_* series carry no lun label, only
	// path (a Lun template trimmed of its LabelAgent split), its SVM label is
	// vserver; ntap-02's lun label holds the full path (a Rest template
	// mapping ONTAP's name, which is the path, to lun).
	FaultONTAPLUNPath = "ontap-lun-path"
	// FaultONTAPBadLine: ntap-01's exporter serves a label value with a raw
	// newline and a lun_size of "N/A" among its good lines.
	FaultONTAPBadLine = "ontap-bad-line"
	// FaultONTAPNaNSize: ntap-01 reports one lun_size NaN and one volume_size -1.
	FaultONTAPNaNSize = "ontap-nan-size"
	// FaultONTAPQtreeDup: ntap-01 has two LUNs named lun_q in qtrees q1 and
	// q2 of vol_san_0001 (100 and 300 GiB).
	FaultONTAPQtreeDup = "ontap-qtree-dup"
	// FaultONTAPLUNDeleted: ONTAPDeleteAfter after start, ntap-01's last SAN
	// LUN is deleted: its exporter stops serving it.
	FaultONTAPLUNDeleted = "ontap-lun-deleted"
)

// ONTAPDeleteAfter is when ontap-lun-deleted deletes the LUN.
var ONTAPDeleteAfter = 5 * time.Minute

func init() {
	FaultModes = append(FaultModes, FaultONTAPLUNPath, FaultONTAPBadLine, FaultONTAPNaNSize, FaultONTAPQtreeDup, FaultONTAPLUNDeleted)
}

var (
	reLUNLabel = regexp.MustCompile(`,?lun="([^"]*)"`)
	reVolLabel = regexp.MustCompile(`volume="([^"]*)"`)
	reSVMLabel = regexp.MustCompile(`\bsvm="`)
)

// ontapFaultBody rewrites cluster idx's static exposition for the ONTAP modes.
func (e *Estate) ontapFaultBody(idx int, vols []SimVol, body []byte) []byte {
	if !e.Fault(FaultONTAPLUNPath) && !e.Fault(FaultONTAPBadLine) && !e.Fault(FaultONTAPNaNSize) && !e.Fault(FaultONTAPQtreeDup) {
		return body
	}
	var out bytes.Buffer
	nanLUN, nanVol := false, false
	for _, line := range strings.SplitAfter(string(body), "\n") {
		isLUN := strings.HasPrefix(line, "lun_labels{") || strings.HasPrefix(line, "lun_size{") || strings.HasPrefix(line, "lun_size_used{")
		if isLUN && e.Fault(FaultONTAPLUNPath) && idx <= 1 {
			lun, vol := reLUNLabel.FindStringSubmatch(line), reVolLabel.FindStringSubmatch(line)
			if lun != nil && vol != nil {
				path := "/vol/" + vol[1] + "/" + lun[1]
				if idx == 0 {
					line = strings.Replace(line, lun[0], `,path="`+path+`"`, 1)
					line = reSVMLabel.ReplaceAllString(line, `vserver="`)
				} else {
					line = strings.Replace(line, `lun="`+lun[1]+`"`, `lun="`+path+`"`, 1)
				}
			}
		}
		if idx == 0 && e.Fault(FaultONTAPNaNSize) {
			switch {
			case !nanLUN && strings.HasPrefix(line, "lun_size{"):
				line, nanLUN = line[:strings.LastIndexByte(line, '}')+1]+" NaN\n", true
			case !nanVol && strings.HasPrefix(line, "volume_size{"):
				line, nanVol = line[:strings.LastIndexByte(line, '}')+1]+" -1\n", true
			}
		}
		out.WriteString(line)
	}
	if idx == 0 && e.Fault(FaultONTAPBadLine) {
		out.WriteString("lun_labels{cluster=\"ntap-01\",comment=\"moved from\nold array\",lun=\"lun_bad\",svm=\"svm_san1\",volume=\"vol_san_0001\"} 1\n")
		out.WriteString("lun_size{cluster=\"ntap-01\",lun=\"lun_bad\",svm=\"svm_san1\",volume=\"vol_san_0001\"} N/A\n")
	}
	if idx == 0 && e.Fault(FaultONTAPQtreeDup) && len(vols) > 1 {
		v := vols[1]
		for i, q := range []string{"q1", "q2"} {
			size := float64(int64(100+200*i) * sGiB)
			l := fmt.Sprintf(`cluster="%s",datacenter="sim",lun="lun_q",node="%s",qtree="%s",svm="%s",volume="%s"`, v.Cluster, v.Node, q, v.SVM, v.Name)
			fmt.Fprintf(&out, "lun_size{%s} %g\nlun_size_used{%s} %g\n", l, size, l, size/4)
			fmt.Fprintf(&out, "lun_labels{%s,path=\"/vol/%s/%s/lun_q\",serial_hex=\"%s\",state=\"online\"} 1\n", l, v.Name, q,
				hex.EncodeToString([]byte(fmt.Sprintf("80Kq%02d%06d", idx, i))))
		}
	}
	return out.Bytes()
}

// ontapDeleteVictim is the LUN ontap-lun-deleted deletes on cluster idx: the
// last LUN of the last SAN volume (not one ESXi sees: those come first).
func ontapDeleteVictim(idx int, vols []SimVol) string {
	if idx != 0 {
		return ""
	}
	for i := len(vols) - 1; i >= 0; i-- {
		if v := vols[i]; strings.HasPrefix(v.Name, "vol_san_") && len(v.LUNs) > 0 {
			return v.LUNs[len(v.LUNs)-1].Name
		}
	}
	return ""
}

// ontapServe is the static exposition as served now: after
// ONTAPDeleteAfter, without the deleted LUN's series.
func (e *Estate) ontapServe(victim string, body []byte) []byte {
	if victim == "" || !e.Fault(FaultONTAPLUNDeleted) || time.Since(e.started) < ONTAPDeleteAfter {
		return body
	}
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(string(body), "\n") {
		if strings.HasPrefix(line, "lun_") && strings.Contains(line, `lun="`+victim+`"`) {
			continue
		}
		out.WriteString(line)
	}
	return out.Bytes()
}
