package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A redirect to another host must not carry a token in a header of its own
// (Go strips only Authorization and Cookie).
func TestCheckRedirectDropsCredentials(t *testing.T) {
	got := make(chan http.Header, 1)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
	}))
	defer other.Close()
	same := 0
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			if r.Header.Get("X-Api-Key") == "k" {
				same++
			}
			return
		}
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "/same", http.StatusFound)
			return
		}
		http.Redirect(w, r, other.URL+"/x", http.StatusFound)
	}))
	defer src.Close()
	hc := &http.Client{CheckRedirect: CheckRedirect}
	for _, tc := range []struct{ path string }{{"/away"}, {"/hop"}} {
		req, _ := http.NewRequest(http.MethodGet, src.URL+tc.path, nil)
		req.Header.Set("PRIVATE-TOKEN", "secret")
		req.Header.Set("X-API-Key", "k")
		req.Header.Set("User-Agent", "sanset")
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	h := <-got
	for _, k := range []string{"Private-Token", "X-Api-Key"} {
		if h.Get(k) != "" {
			t.Errorf("%s reached the other host", k)
		}
	}
	if h.Get("User-Agent") != "sanset" {
		t.Errorf("User-Agent dropped: %v", h)
	}
	if same != 1 {
		t.Errorf("a redirect on the same host should keep the headers")
	}
}

func TestCheckRedirectRefusesDowngrade(t *testing.T) {
	from, _ := http.NewRequest(http.MethodGet, "https://gitlab.corp/api", nil)
	to, _ := http.NewRequest(http.MethodGet, "http://gitlab.corp/api", nil)
	if CheckRedirect(to, []*http.Request{from}) == nil {
		t.Fatal("https to http was followed")
	}
}
