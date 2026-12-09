package api

import (
	"encoding/hex"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// instantFn runs an instant query and returns the last value per series key
// (Server.instant, or a loader's try that records errors).
type instantFn func(q string, key func(map[string]string) string) map[string]float64

// lunLabelsBySerial reads Harvest's lun_labels for NetApp LUN serials (24
// hex digits, any case), grouped by the labels in by. A LUN is found by its
// serial_hex label, else by the raw 12-character serial label (templates
// and ONTAP releases that give only "serial"; the topology join has the
// same fallback). Each returned label set has the by labels and serial_hex
// in lower case. The second query runs only for serials the first did not
// find.
func lunLabelsBySerial(try instantFn, serials []string, by ...string) []map[string]string {
	want := map[string]bool{}
	var hx []string
	for _, sr := range serials {
		// Only hex: anything else (a device id read oddly) cannot be a
		// serial_hex, and one quote or backslash in it broke the whole query.
		if _, err := hex.DecodeString(sr); err != nil {
			continue
		}
		if sr = strings.ToLower(sr); sr != "" && !want[sr] {
			want[sr] = true
			hx = append(hx, sr)
		}
	}
	if len(hx) == 0 {
		return nil
	}
	hx = uniq(hx)
	var out []map[string]string
	found := map[string]bool{}
	key := func(l map[string]string) string {
		l = ontap.LUNLabels(l) // the names the inventory uses (lun from path, svm from vserver)
		sh := strings.ToLower(l["serial_hex"])
		if sh == "" && len(l["serial"]) == 12 {
			sh = hex.EncodeToString([]byte(l["serial"]))
		}
		f := []string{sh}
		for _, b := range by {
			f = append(f, l[b])
		}
		return strings.Join(f, "\x00")
	}
	take := func(m map[string]float64) {
		for k := range m {
			f := strings.Split(k, "\x00")
			if len(f) != len(by)+1 || !want[f[0]] {
				continue
			}
			l := map[string]string{"serial_hex": f[0]}
			for i, b := range by {
				l[b] = f[i+1]
			}
			found[f[0]] = true
			out = append(out, l)
		}
	}
	// Every label that may name a LUN, whatever this site's template calls it.
	grp := strings.Join(uniq(append(append([]string(nil), by...), "cluster", "svm", "vserver", "volume", "qtree", "lun", "path")), ", ")
	take(try("max by ("+grp+", serial_hex) (last_over_time(lun_labels{serial_hex=~\"(?i)"+strings.Join(hx, "|")+"\"}[2h]))", key))
	var raw []string
	for _, sr := range hx {
		if found[sr] {
			continue
		}
		if b, err := hex.DecodeString(sr); err == nil && len(b) == 12 {
			raw = append(raw, string(b))
		}
	}
	if len(raw) > 0 {
		take(try("max by ("+grp+", serial) (last_over_time(lun_labels{serial_hex=\"\",serial=~"+metricRE(raw)+"}[2h]))", key))
	}
	return out
}
