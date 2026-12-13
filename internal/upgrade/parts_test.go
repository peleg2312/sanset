package upgrade

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
)

// An upload in parts: a part tried again at an old offset is refused with
// the size held, a cut part is not kept, and finish starts the upgrade.
func TestUploadInParts(t *testing.T) {
	h := newHarness(t)
	file, err := os.ReadFile(h.bundle("v1.2.0", bundleOpts{}))
	if err != nil {
		t.Fatal(err)
	}
	base := h.client("node-1").BaseURL + "/v1/upload/parts/0123456789abcdef"
	call := func(method, path string, body []byte) (int, map[string]any) {
		t.Helper()
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, _ := http.NewRequest(method, base+path, r)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := h.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	part := len(file)/3 + 1
	for off := 0; off < len(file); off += part {
		end := min(off+part, len(file))
		if c, m := call("PUT", "?offset="+strconv.Itoa(off), file[off:end]); c != 200 || int(m["size"].(float64)) != end {
			t.Fatalf("part at %d: %d %v", off, c, m)
		}
		if off == 0 { // the same part again (its answer was lost): refused, size told
			if c, m := call("PUT", "?offset=0", file[:end]); c != 409 || int(m["size"].(float64)) != end {
				t.Fatalf("again: %d %v", c, m)
			}
		}
	}
	if c, m := call("GET", "", nil); c != 200 || int(m["size"].(float64)) != len(file) {
		t.Fatalf("size: %d %v", c, m)
	}
	if c, _ := call("POST", "/finish?size="+strconv.Itoa(len(file)+1), nil); c != 409 {
		t.Fatalf("finish with wrong size: %d", c)
	}
	if c, m := call("POST", "/finish?by=gilad&size="+strconv.Itoa(len(file)), nil); c != 202 {
		t.Fatalf("finish: %d %v", c, m)
	}
	if st := h.wait("node-1"); st.State != StateDone || st.Installed != "v1.2.0" {
		t.Fatalf("%+v", st)
	}
	if c, m := call("GET", "", nil); c != 200 || m["size"].(float64) != 0 {
		t.Fatalf("parts left: %d %v", c, m)
	}
	if c, _ := call("GET", "x", nil); c != 404 && c != 400 {
		t.Fatalf("bad id: %d", c)
	}
}

// A finish that is refused for a reason that can pass (a downgrade not yet
// allowed) keeps the assembled file: the second finish needs no re-upload.
func TestPartsFinishRefusedKeepsFile(t *testing.T) {
	h := newHarness(t)
	file, err := os.ReadFile(h.bundle("v0.9.0", bundleOpts{}))
	if err != nil {
		t.Fatal(err)
	}
	base := h.client("node-1").BaseURL + "/v1/upload/parts/0123456789abcdef"
	call := func(method, path string, body []byte) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := h.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	if c, m := call("PUT", "?offset=0", file); c != 200 {
		t.Fatalf("part: %d %v", c, m)
	}
	sz := strconv.Itoa(len(file))
	if c, m := call("POST", "/finish?size="+sz, nil); c != 400 {
		t.Fatalf("downgrade should be refused: %d %v", c, m)
	}
	if c, m := call("GET", "", nil); c != 200 || int(m["size"].(float64)) != len(file) {
		t.Fatalf("file was thrown away after a refusal: %d %v", c, m)
	}
	if c, m := call("POST", "/finish?allow_downgrade=true&size="+sz, nil); c != 202 {
		t.Fatalf("second finish: %d %v", c, m)
	}
}
