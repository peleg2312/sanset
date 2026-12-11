package api

import (
	"context"
	"fmt"
	"net/url"

	"github.com/peleg2312/sanset/internal/topology"
)

// objOCPUsers is the "Used by OpenShift" table of an array object whose
// users are OpenShift claims, not VMs (WP8 F61, F86): a PowerFlex volume,
// pool or SDC, a NetApp Trident volume. where picks ocp_pvs rows (alias p).
// The LUN page shows the same claims; this is the same list on the array side.
func objOCPUsers(ctx context.Context, t *topology.Snapshot, where string, args ...any) ObjTable {
	tb := ObjTable{Key: "ocp", Title: "Used by OpenShift", Open: true, Tab: "vms", // the "who uses it" tab
		Cols: []ObjCol{{Key: "claim", Label: "Claim"}, {Key: "cluster", Label: "Cluster"}, {Key: "pods", Label: "Pods"}, {Key: "size", Label: "Size", Unit: "bytes"}}}
	var n int
	cnt, err := t.Rows(ctx, `SELECT count(*) AS n FROM ocp_pvs p WHERE `+where, args...)
	if err != nil || len(cnt) == 0 {
		return tb
	}
	n = int(rowInt(cnt[0], "n"))
	rows, err := t.Rows(ctx, `SELECT p.cluster, p.name, COALESCE(p.claim,'') AS claim, p.pods, COALESCE(p.size_bytes,0) AS size,
 COALESCE((SELECT group_concat(o.pod, ', ') FROM ocp_pods o WHERE o.pv = p.id),'') AS podlist
 FROM ocp_pvs p WHERE `+where+` ORDER BY p.cluster, COALESCE(p.claim, p.name) LIMIT 200`, args...)
	if err != nil {
		return tb
	}
	for _, r := range rows {
		cl, pv, claim := rowStr(r, "cluster"), rowStr(r, "name"), rowStr(r, "claim")
		pods := rowStr(r, "podlist")
		if pods == "" {
			pods = fmt.Sprintf("%d", rowInt(r, "pods"))
			if rowInt(r, "pods") == 0 {
				pods = "none"
			}
		}
		sz := rowFloat(r, "size")
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(orStr(claim, pv), objHref("ocp-pvc", "cluster", cl, "pv", pv)),
			cLink(cl, "/ocp?cluster="+url.QueryEscape(cl)), cText(pods), {Text: objBytes(sz), Num: &sz}}})
	}
	tb.Total = n
	return tb
}

// withOCPUsers adds the OpenShift users after the VM table and, when no VM
// uses the object, says why the VM table is empty.
func withOCPUsers(tables []ObjTable, users ObjTable) []ObjTable {
	if users.Total == 0 {
		return tables
	}
	for i := range tables {
		if tables[i].Key == "vms" && len(tables[i].Rows) == 0 {
			if tables[i].Note != "" {
				tables[i].Note += " "
			}
			tables[i].Note += fmt.Sprintf("No VM uses it: its users are %d OpenShift claims (Used by OpenShift).", users.Total)
			tables[i].Open = false
		}
	}
	return append(tables, users)
}
