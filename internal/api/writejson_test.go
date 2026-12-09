package api

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An answer with a NaN used to go out as a 200 with an empty body (the encode
// error was dropped after the header); it must be a 500 that says why.
func TestWriteJSONEncodeError(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    any
		code int
		body string
	}{
		{"ok", map[string]float64{"x": 1.5}, 200, `{"x":1.5}`},
		{"nan", map[string]float64{"x": math.NaN()}, 500, "cannot be encoded"},
		{"inf", []float64{math.Inf(1)}, 500, "cannot be encoded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeJSON(w, tc.v)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("got %d %q, want %d with %q", w.Code, w.Body.String(), tc.code, tc.body)
			}
			if tc.code == http.StatusOK && w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("Cache-Control lost")
			}
		})
	}
}
