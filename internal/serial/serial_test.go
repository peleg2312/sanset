package serial

import "testing"

func TestResolve(t *testing.T) {
	known := []string{"000197900001", "000197900123", "000120000020", "000120010020"}
	cases := []struct {
		in   string
		want string
		res  Result
	}{
		{"000197900001", "000197900001", Full},
		{"0001", "000197900001", Matched},
		{"900123", "000197900123", Matched},
		{"197900123", "000197900123", Matched},
		{"0020", "", Ambiguous},
		{"120000020", "000120000020", Matched},
		{"9999", "", Unknown},
		{"123", "", NotSerial},
		{"abcd", "", NotSerial},
		{"", "", NotSerial},
	}
	for _, c := range cases {
		got, res := Resolve(c.in, known)
		if got != c.want || res != c.res {
			t.Errorf("%q: %q %v, want %q %v", c.in, got, res, c.want, c.res)
		}
	}
}
