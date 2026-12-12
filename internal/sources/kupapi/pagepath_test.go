package kupapi

import (
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

func TestPagePath(t *testing.T) {
	for _, tc := range []struct {
		name, src, cur, next, want string
		fail                       bool
	}{
		{"relative", "https://kup.example/api", "/esx", "/api/esx?page=2", "/esx?page=2", false},
		{"absolute same host", "https://kup.example/api", "/esx", "https://kup.example/api/esx?page=2", "/esx?page=2", false},
		{"explicit default port", "https://kup.example/api", "/esx", "https://kup.example:443/api/esx?page=2", "/esx?page=2", false},
		{"source URL has the port", "https://KUP.example:443/api", "/esx", "https://kup.example/api/esx?page=2", "/esx?page=2", false},
		{"other port", "https://kup.example/api", "/esx", "https://kup.example:8443/api/esx?page=2", "", true},
		{"other host", "https://kup.example/api", "/esx", "https://evil.example/api/esx?page=2", "", true},
		{"http downgrade", "https://kup.example/api", "/esx", "http://kup.example/api/esx?page=2", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{src: config.Source{URL: tc.src}}
			got, err := c.pagePath(tc.cur, tc.next)
			if (err != nil) != tc.fail || got != tc.want {
				t.Fatalf("pagePath = %q, %v; want %q fail=%v", got, err, tc.want, tc.fail)
			}
		})
	}
}
