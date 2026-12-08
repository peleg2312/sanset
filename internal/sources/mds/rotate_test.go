package mds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// A rotated password file is used on the next login, not after a restart
// (refusals with the old one count against the AAA account).
func TestPasswordReadPerRequest(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		got = append(got, pw)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	src := testSource(t, srv.URL)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Show(context.Background(), "show version")
	os.WriteFile(src.PasswordFile, []byte("new\n"), 0o600)
	c.Show(context.Background(), "show version")
	if len(got) < 2 || got[0] != "x" || got[len(got)-1] != "new" {
		t.Errorf("passwords sent %q, want x first and new last", got)
	}
}
