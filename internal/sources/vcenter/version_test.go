package vcenter

import (
	"testing"

	"github.com/vmware/govmomi/vim25"
)

// vCenter 6.7, 7.0, 8.0 and 9.0 are spoken in their own API version; a
// vCenter newer than the library is spoken to in the library's newest.
func TestSpeakVersion(t *testing.T) {
	for _, c := range []struct{ server, lib, want string }{
		{"6.7.3", "9.1.0.0", "6.7.3"},
		{"7.0.3.0", "9.1.0.0", "7.0.3.0"},
		{"8.0.3.0", "9.1.0.0", "8.0.3.0"},
		{"9.0.0.0", "9.1.0.0", "9.0.0.0"},
		{"9.1.0.0", "9.1.0.0", "9.1.0.0"},
		{"9.2.0.0", "9.1.0.0", "9.1.0.0"},
		{"10.0.0.0", "9.1.0.0", "9.1.0.0"},
		{"9.0.0.0.1", "9.0.0.0", "9.0.0.0"},
		{"weird", "9.1.0.0", "weird"},
	} {
		if got := speakVersion(c.server, c.lib); got != c.want {
			t.Errorf("speakVersion(%q, %q) = %q, want %q", c.server, c.lib, got, c.want)
		}
	}
	if cmpVersion(vim25.Version, "9.0.0.0") < 0 {
		t.Fatalf("govmomi knows API %s; vCenter 9.0 needs 9.0.0.0 or later", vim25.Version)
	}
}
