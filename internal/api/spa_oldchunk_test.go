package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// A chunk of an older build is a 404 (the UI reloads), not index.html
// served as JavaScript; client routes still get index.html.
func TestSPAOldChunk(t *testing.T) {
	ui := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}, "assets/app-new.js": {Data: []byte("1")}}
	for path, want := range map[string]int{"/assets/app-old.js": 404, "/assets/app-new.js": 200, "/vms/vc1/web-01": 200} {
		w := httptest.NewRecorder()
		spa(ui).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}
