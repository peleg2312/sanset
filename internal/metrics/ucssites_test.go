package metrics

import "testing"

func TestUCSSameNameQuery(t *testing.T) {
	defer SetUCSShared(nil)
	q := `max by (instance, fi, port) (rate(sanset_ucs_fc_port_rx_bytes_total{instance="ucs-01@fn"}[15m]))`
	if got := ucsSiteQuery(q); got != q {
		t.Errorf("no shared names: query changed: %s", got)
	}
	SetUCSShared([][3]string{{"ucs-01", "ucs-01@fn", "c2"}, {"ucs-01", "ucs-01@maof", "c1"}})
	want := `max by (instance, fi, port, source) (rate(sanset_ucs_fc_port_rx_bytes_total{instance="ucs-01",source="c2"}[15m]))`
	if got := ucsSiteQuery(q); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if got := ucsSiteQuery(`max by (instance) (up)`); got != `max by (instance) (up)` {
		t.Errorf("other metric changed: %s", got)
	}
	ser := []Series{
		{Labels: map[string]string{"instance": "ucs-01", "source": "c2"}},
		{Labels: map[string]string{"instance": "ucs-02", "source": "c1"}}, // unique name: source dropped
		{Labels: map[string]string{"instance": "ucs-02"}},                 // old series
	}
	qualifyUCSSeries(ser)
	if ser[0].Labels["instance"] != "ucs-01@fn" || ser[1].Labels["source"] != "" || ser[1].Labels["instance"] != "ucs-02" || ser[2].Labels["instance"] != "ucs-02" {
		t.Errorf("series: %v", ser)
	}
}
