package topology

import "testing"

func TestWebURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://vc01.corp/ui/app/vm;nav=v/urn:vmomi:VirtualMachine:vm-1": "https://vc01.corp/ui/app/vm;nav=v/urn:vmomi:VirtualMachine:vm-1",
		" http://vc02/ui ":                  "http://vc02/ui",
		"HTTPS://VC03/ui":                   "HTTPS://VC03/ui",
		"javascript:alert(document.cookie)": "",
		"JavaScript:alert(1)":               "",
		"data:text/html,<script>x</script>": "",
		"vbscript:x":                        "",
		"//evil.corp/x":                     "",
		"https:///nohost":                   "",
		"":                                  "",
	} {
		if got := webURL(in); got != want {
			t.Errorf("webURL(%q) = %q, want %q", in, got, want)
		}
	}
}
