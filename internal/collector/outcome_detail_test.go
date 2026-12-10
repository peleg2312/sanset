package collector

import "testing"

func TestStableDetail(t *testing.T) {
	for _, c := range []struct{ a, b string }{
		{`Get "https://x/api": read tcp 10.9.9.9:51234->10.1.2.3:443: i/o timeout`, `Get "https://x/api": read tcp 10.9.9.9:60001->10.1.2.3:443: i/o timeout`},
		{`Client.Timeout exceeded while awaiting headers after 37.2s`, `Client.Timeout exceeded while awaiting headers after 1m3s`},
		{`read tcp [fd00::1]:5555->[fd00::2]:443: reset`, `read tcp [fd00::1]:5556->[fd00::2]:443: reset`},
	} {
		if StableDetail(c.a) != StableDetail(c.b) {
			t.Errorf("not stable:\n%s\n%s", StableDetail(c.a), StableDetail(c.b))
		}
	}
	if got := StableDetail("dial tcp 10.1.2.3:443: connection refused"); got != "dial tcp 10.1.2.3:443: connection refused" {
		t.Errorf("changed a stable text: %s", got)
	}
}
