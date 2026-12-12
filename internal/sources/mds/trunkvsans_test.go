package mds

import (
	"reflect"
	"testing"
)

func TestTrunkVSANs(t *testing.T) {
	text := `port-channel10 is trunking
    Port WWN is 24:0a:00:3a:9c:00:00:01
    Port mode is TF
    Port vsan is 1
    Speed is 64 Gbps
    Trunk vsans (admin allowed and active) (1,10,20)
    Trunk vsans (up)                       (10,20)
    Trunk vsans (isolated)                 ()
    Trunk vsans (initializing)             ()
port-channel11 is trunking
    Port mode is TF
    Port vsan is 1
port-channel12 is up
    Port mode is F
    Port vsan is 30
fc1/1 is down (Link failure or not-connected)
    Port mode is F
    Port vsan is 30
`
	text2 := ParseInterfacesText(text)
	cases := []struct {
		name string
		body any // JSON form; nil: the text above
		port string
		vsan int
		car  bool
		know bool
		up   []int
	}{
		{"text trunk carries", nil, "port-channel10", 20, true, true, []int{10, 20}},
		{"text trunk not up", nil, "port-channel10", 1, false, true, []int{10, 20}},
		{"text trunk unlisted: not known", nil, "port-channel11", 10, false, false, nil},
		{"F port: port vsan", nil, "port-channel12", 30, true, true, nil},
		{"F port other vsan", nil, "port-channel12", 31, false, true, nil},
		{"down: not known", nil, "fc1/1", 30, false, false, nil},
		{"json 9.x", map[string]any{"TABLE_interface": map[string]any{"ROW_interface": []any{map[string]any{"interface": "san-port-channel 5", "state": "trunking", "oper_mode": "TF", "port_vsan": "1", "trunk_vsans_up": "10-12,20"}}}}, "san-port-channel5", 11, true, true, []int{10, 11, 12, 20}},
		{"json 8.4 spelling", map[string]any{"TABLE_interface": map[string]any{"ROW_interface": map[string]any{"interface": "port-channel7", "status": "trunking", "mode": "TF", "TrunkVsansUp": "(1,10)"}}}, "port-channel7", 20, false, true, []int{1, 10}},
		{"json bad list: not known", map[string]any{"TABLE_interface": map[string]any{"ROW_interface": map[string]any{"interface": "port-channel7", "state": "trunking", "oper_mode": "TF", "trunk_vsans_up": "n/a"}}}, "port-channel7", 20, false, false, nil},
	}
	for _, c := range cases {
		m := text2
		if c.body != nil {
			m = ParseInterfaces(c.body)
		}
		f := m[NormIface(c.port)]
		if f == nil {
			t.Fatalf("%s: no port %s in %v", c.name, c.port, m)
		}
		car, know := f.Port.Carries(c.vsan)
		if car != c.car || know != c.know || !reflect.DeepEqual(f.Port.TrunkUp, c.up) {
			t.Errorf("%s: Carries(%d) = %v,%v up %v; want %v,%v up %v", c.name, c.vsan, car, know, f.Port.TrunkUp, c.car, c.know, c.up)
		}
	}
}
