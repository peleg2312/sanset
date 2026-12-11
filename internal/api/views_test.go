package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/auth"
	"github.com/peleg2312/sanset/internal/demo"
)

func TestViewInput(t *testing.T) {
	for _, c := range []struct {
		name, path, query string
		ok                bool
	}{
		{"Slow VMs", "/vms", "slow=1&sort=-lat", true},
		{"  two   spaces ", "/luns", "?kind=unused", true},
		{"Switch", "/fabric/mds-a-01", "", true},
		{"", "/vms", "", false},
		{strings.Repeat("x", 81), "/vms", "", false},
		{"bell\a", "/vms", "", false},
		{"Out", "//evil.example/x", "", false},
		{"Out", "https://evil.example", "", false},
		{"Out", "vms", "", false},
		{"Out", "/vms/../settings", "", false},
		{"Long", "/vms", strings.Repeat("a=1&", 600), false},
		{"Bad", "/vms", "q=%zz", false},
	} {
		v, err := viewInput(c.name, c.path, c.query)
		if (err == nil) != c.ok {
			t.Errorf("%q %q %q: err %v, want ok=%v", c.name, c.path, c.query, err, c.ok)
		}
		if err == nil && (strings.HasPrefix(v.Query, "?") || strings.Contains(v.Name, "  ")) {
			t.Errorf("not tidied: %+v", v)
		}
	}
}

// Any signed-in user saves; only the owner or an admin deletes; the list
// filters by page; the same name on the same page replaces.
func TestTeamViewsHTTP(t *testing.T) {
	s, h, sess := authServer(t)
	s.Views = &ViewBook{Store: &MemStore{}}
	dana, _ := sess.IssueRole("dana", "Dana", false)
	omer, _ := sess.IssueRole("omer", "Omer", false)
	admin, _ := sess.IssueRole("gilad", "Gilad", true)
	do := func(method, path, cookie, body string, out any) int {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: cookie})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if out != nil {
			json.Unmarshal(rec.Body.Bytes(), out)
		}
		return rec.Code
	}
	type saved struct{ View SavedView }
	var a, b saved
	if code := do("POST", "/api/views", dana, `{"Name":"Slow VMs","Path":"/vms","Query":"slow=1"}`, &a); code != 200 || a.View.By != "dana" || a.View.ID == "" {
		t.Fatalf("save: %d %+v", code, a)
	}
	if code := do("POST", "/api/views", omer, `{"Name":"Unused","Path":"/luns","Query":"kind=unused"}`, &b); code != 200 {
		t.Fatalf("save 2: %d", code)
	}
	if code := do("POST", "/api/views", "", `{"Name":"x","Path":"/vms"}`, nil); code != http.StatusUnauthorized {
		t.Errorf("no session: %d", code)
	}
	if code := do("POST", "/api/views", dana, `{"Name":"x","Path":"https://evil"}`, nil); code != http.StatusBadRequest {
		t.Errorf("bad path: %d", code)
	}
	// Same name, same page, same person: replaced, not added.
	var a2 saved
	do("POST", "/api/views", dana, `{"Name":"slow vms","Path":"/vms","Query":"slow=1&sort=-lat"}`, &a2)
	var list struct {
		Views []ViewRow
		Total int
	}
	if do("GET", "/api/views", dana, "", &list); list.Total != 2 {
		t.Fatalf("total %d, want 2: %+v", list.Total, list.Views)
	}
	if do("GET", "/api/views?path=/vms", dana, "", &list); len(list.Views) != 1 || list.Views[0].Open != "/vms?slow=1&sort=-lat" || !list.Views[0].CanDelete {
		t.Fatalf("path filter: %+v", list.Views)
	}
	if do("GET", "/api/views?path=/luns", dana, "", &list); len(list.Views) != 1 || list.Views[0].CanDelete {
		t.Fatalf("someone else's view deletable: %+v", list.Views)
	}
	if code := do("DELETE", "/api/views/"+b.View.ID, dana, "", nil); code != http.StatusForbidden {
		t.Errorf("delete someone else's: %d, want 403", code)
	}
	if code := do("DELETE", "/api/views/"+b.View.ID, admin, "", nil); code != 200 {
		t.Errorf("admin delete: %d", code)
	}
	if code := do("DELETE", "/api/views/"+a2.View.ID, dana, "", nil); code != 200 {
		t.Errorf("owner delete: %d", code)
	}
	if code := do("DELETE", "/api/views/"+a2.View.ID, dana, "", nil); code != http.StatusNotFound {
		t.Errorf("delete twice: %d", code)
	}
}

// The book keeps at most maxViews, newest first, and retries a conflict.
func TestViewBookCap(t *testing.T) {
	b := &ViewBook{Store: &MemStore{}}
	ctx := t.Context()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	err := b.update(ctx, func(vs []SavedView) ([]SavedView, error) {
		for i := range maxViews + 20 {
			vs = append(vs, SavedView{ID: fmt.Sprint(i), Name: fmt.Sprint("v", i), Path: "/vms", Saved: t0.Add(time.Duration(i) * time.Minute)})
		}
		return vs, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	vs, _, _ := b.load(ctx)
	if len(vs) != maxViews || vs[0].ID != fmt.Sprint(maxViews+19) {
		t.Errorf("%d views, first %s", len(vs), vs[0].ID)
	}
}

// The demo starts with three team views whose pages exist.
func TestDemoTeamViews(t *testing.T) {
	vs := (&demo.Estate{}).SampleViews()
	if len(vs) != 3 {
		t.Fatalf("%d demo views", len(vs))
	}
	for _, v := range vs {
		if _, err := viewInput(v.Name, v.Path, v.Query); err != nil {
			t.Errorf("%+v: %v", v, err)
		}
	}
	s := &Server{Views: &ViewBook{Store: &MemStore{}, Seed: func() []SavedView {
		var out []SavedView
		for _, v := range vs {
			out = append(out, SavedView{ID: v.ID, Name: v.Name, Path: v.Path, Query: v.Query, By: v.By})
		}
		return out
	}}}
	h := s.Handler()
	var list struct{ Views []ViewRow }
	if code := get(t, h, "/api/views", &list); code != 200 || len(list.Views) != 3 || !list.Views[0].CanDelete {
		t.Errorf("%d %+v", code, list.Views)
	}
}
