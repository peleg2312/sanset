package api

import "testing"

func TestVCenterLink(t *testing.T) {
	s := &Server{VCenterHosts: map[string]string{"vc08": "vcsa-vc08.corp.example.local"}}
	for _, tc := range []struct{ vc, in, want string }{
		{"vc08", "https://vc08/host/esx0113.corp.local", "https://vcsa-vc08.corp.example.local/ui/"},
		{"vc09", "https://vc09/host/esx1", "https://vc09/ui/"},
		{"vc09", "https://vc09.corp.local/vm/app01", "https://vc09.corp.local/ui/"},
		{"vc08", "https://vc08/ui/app/host;nav=h/urn:vmomi:HostSystem:host-12:abc/summary", "https://vcsa-vc08.corp.example.local/ui/app/host;nav=h/urn:vmomi:HostSystem:host-12:abc/summary"},
		{"vc09", "", ""},
		{"vc09", "not a url", "https://vc09/ui/"},
	} {
		if got := s.vcenterLink(tc.vc, tc.in); got != tc.want {
			t.Errorf("%s %q: got %q, want %q", tc.vc, tc.in, got, tc.want)
		}
	}
}
