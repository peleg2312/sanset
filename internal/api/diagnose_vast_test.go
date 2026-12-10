package api

import (
	"strings"
	"testing"
)

// TestVASTVerdict: nodes down beats a slow cluster, a slow cluster beats the
// volume alone, and a VAST volume at its normal names nothing.
func TestVASTVerdict(t *testing.T) {
	m := func(kv ...any) map[string]float64 {
		out := map[string]float64{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1].(float64)
		}
		return out
	}
	base := func() *platformData {
		return &platformData{vs: []vsRef{{source: "vast1", cluster: "vast-dc1", volume: "esx-02", view: "/blk"}},
			vsW: m("vast1|v|esx-02", 9.0), vsWNorm: m("vast1|v|esx-02", 0.6), vsR: m("vast1|v|esx-02", 0.5), vsRNorm: m("vast1|v|esx-02", 0.4),
			vsIO: m("vast1|v|esx-02", 800.0), vsIONorm: m("vast1|v|esx-02", 700.0),
			vsCW: m("vast1", 0.5), vsCWNorm: m("vast1", 0.5), vsDown: m("vast1", 0.0)}
	}
	tests := []struct {
		name string
		mod  func(p *platformData)
		want string
	}{
		{"volume alone", func(p *platformData) {}, "vast-volume"},
		{"cluster slow", func(p *platformData) { p.vsCW["vast1"] = 8 }, "vast-cluster"},
		{"nodes down", func(p *platformData) { p.vsCW["vast1"] = 8; p.vsDown["vast1"] = 2 }, "vast-nodes-down"},
		{"node down, cluster fine: the volume", func(p *platformData) { p.vsDown["vast1"] = 1 }, "vast-volume"},
		{"healthy", func(p *platformData) { p.vsW["vast1|v|esx-02"] = 0.6 }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := base()
			tc.mod(p)
			hops := p.vastHops(&Diagnosis{})
			find := func(k, label string, states ...string) (*DiagItem, *Check) {
				for h := range hops {
					if hops[h].Key != k {
						continue
					}
					for i := range hops[h].Items {
						for j := range hops[h].Items[i].Checks {
							c := &hops[h].Items[i].Checks[j]
							if strings.HasPrefix(c.Label, label) {
								for _, s := range states {
									if c.State == s {
										return &hops[h].Items[i], c
									}
								}
							}
						}
					}
				}
				return nil, nil
			}
			got := ""
			set := func(key, code, title, detail string, next ...string) {
				if got == "" {
					got = code
				}
			}
			vastVerdict(find, set, func(c *Check) bool { return c != nil })
			if got != tc.want {
				t.Errorf("verdict %q, want %q", got, tc.want)
			}
		})
	}
}
