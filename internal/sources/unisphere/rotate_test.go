package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A rotated password file is used on the next request, not after a
// restart (many refusals with the old one can lock the monitor account).
func TestPasswordReadPerRequest(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		got = append(got, pw)
		w.Write([]byte(`{"version":"T10.1.0.468","api_version":"101"}`))
	}))
	defer srv.Close()
	pwFile := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pwFile, []byte("old\n"), 0o600)
	src := testSource(srv.URL)
	src.PasswordEnv, src.PasswordFile = "", pwFile
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.GetVersion(context.Background())
	os.WriteFile(pwFile, []byte("new\n"), 0o600)
	c.GetVersion(context.Background())
	os.Remove(pwFile) // mid-rotation: keep the last one read
	c.GetVersion(context.Background())
	if len(got) != 3 || got[0] != "old" || got[1] != "new" || got[2] != "old" {
		t.Errorf("passwords sent %q, want old, new, old (last read at start)", got)
	}
}
