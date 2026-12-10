package metrics

import "testing"

func TestAddHarvestMatchers(t *testing.T) {
	m := `sanset_source="ontap-rest",cluster=~"a|b"`
	cases := []struct{ in, want string }{
		{`lun_total_ops`, `lun_total_ops{` + m + `}`},
		{`avg_over_time(lun_total_ops[15m])`, `avg_over_time(lun_total_ops{` + m + `}[15m])`},
		{`max by (cluster, svm, volume) (volume_size{cluster="x"})`, `max by (cluster, svm, volume) (volume_size{` + m + `,cluster="x"})`},
		{`volume_size{}`, `volume_size{` + m + `}`},
		{`count by (cluster) (last_over_time(node_labels[6h]) or last_over_time(cluster_new_status[6h]))`,
			`count by (cluster) (last_over_time(node_labels{` + m + `}[6h]) or last_over_time(cluster_new_status{` + m + `}[6h]))`},
		{`max_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",cluster="c"}[15m])`,
			`max_over_time({` + m + `,__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",cluster="c"}[15m])`},
		{`sum(lun_read_ops{lun="lun_x"}) / on(cluster) group_left(node_x) sum(lun_write_ops)`,
			`sum(lun_read_ops{` + m + `,lun="lun_x"}) / on(cluster) group_left(node_x) sum(lun_write_ops{` + m + `})`},
		{`ems_events{message=~"(?i)lun[._].*"}`, `ems_events{` + m + `,message=~"(?i)lun[._].*"}`},
		{`sanset_vm_read_latency_ms{vm="lun_a"}`, `sanset_vm_read_latency_ms{vm="lun_a"}`},
	}
	for _, c := range cases {
		if got := AddHarvestMatchers(c.in, m); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}
