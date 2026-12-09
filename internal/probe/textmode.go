package probe

import "strings"

// textModeFields: an MDS command whose JSON this release refuses or answers
// with other keys is read as printed text (the probe's "text mode" note,
// docs/mds.md). Its JSON keys are then MISSING in the field check, and the
// verdict said CHECK for a switch SANset reads completely (site 9.4(2a):
// 12 MISSING on every 9.4 switch). Those fields are marked found, with the
// detail saying the JSON keys differ and the text was read.
func textModeFields(r *Report) {
	note := r.Notes["text mode"]
	if r.Source != "mds" || note == "" {
		return
	}
	list, _, _ := strings.Cut(note, ": ")
	for _, cmd := range strings.Split(list, ", ") {
		prefix := "mds:" + strings.TrimSpace(cmd) + ": "
		for i := range r.Fields {
			f := &r.Fields[i]
			if f.Status == Missing && strings.HasPrefix(f.Field, prefix) {
				f.Status, f.Detail = Found, "not in the JSON on this release; read as printed text"
			}
		}
	}
}
