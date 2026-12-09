package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// memStore is the shared ConfigMap; down makes every call fail.
type memStore struct {
	mu     sync.Mutex
	data   map[string]int64
	down   bool
	forgot []string
}

var errDown = errors.New("kubernetes api unreachable")

func (m *memStore) Revoked(context.Context) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errDown
	}
	out := map[string]int64{}
	for k, v := range m.data {
		out[k] = v
	}
	return out, nil
}

func (m *memStore) Revoke(_ context.Context, ids map[string]int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errDown
	}
	if m.data == nil {
		m.data = map[string]int64{}
	}
	for k, v := range ids {
		m.data[k] = v
	}
	return nil
}

func (m *memStore) Forget(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errDown
	}
	for _, k := range ids {
		delete(m.data, k)
		m.forgot = append(m.forgot, k)
	}
	return nil
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// replica is one api pod: same session key, its own copy of the list.
func replica(t *testing.T, key string, st RevokeStore, clk *clock) *Handler {
	s, err := NewSessions(key, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	s.now = clk.now
	h := &Handler{Sessions: s, Check: stub{}, Revoked: &Revocations{Store: st, now: clk.now}}
	if err := h.Revoked.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h
}

func signIn(t *testing.T, h *Handler, admin bool) *http.Cookie {
	v, exp := h.Sessions.IssueRole("alice", "Alice", admin)
	return &http.Cookie{Name: CookieName, Value: v, Expires: exp}
}

func req(c *http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/api/vms", nil)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}

func logout(h *Handler, c *http.Cookie) {
	r := httptest.NewRequest("POST", "/api/logout", nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	h.Logout(w, r)
}

func TestSignOutHoldsOnEveryReplica(t *testing.T) {
	st := &memStore{}
	clk := &clock{t: time.Now()}
	key := keyFile(t)
	a, b := replica(t, key, st, clk), replica(t, key, st, clk)
	c := signIn(t, a, false)
	if _, ok := b.Session(req(c)); !ok {
		t.Fatal("B does not accept A's session")
	}
	logout(a, c)
	if _, ok := a.Session(req(c)); ok {
		t.Error("A still accepts the cookie right after sign-out")
	}
	// B sees it at its next read of the list (every RevokeRefresh).
	if err := b.Revoked.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Session(req(c)); ok {
		t.Error("B still accepts the signed-out cookie after one refresh")
	}
	// Another session of the same user is untouched.
	if _, ok := b.Session(req(signIn(t, b, false))); !ok {
		t.Error("a new session is refused")
	}
}

func TestSignOutPrunedAtExpiry(t *testing.T) {
	st := &memStore{}
	clk := &clock{t: time.Now()}
	a := replica(t, keyFile(t), st, clk)
	c := signIn(t, a, false)
	logout(a, c)
	if len(st.data) != 1 || a.Revoked.Len() != 1 {
		t.Fatalf("list %v, local %d", st.data, a.Revoked.Len())
	}
	clk.add(time.Hour + time.Minute) // the session's ttl is 1 h
	if err := a.Revoked.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.data) != 0 || a.Revoked.Len() != 0 || len(st.forgot) != 1 {
		t.Errorf("expired entry kept: store %v, local %d", st.data, a.Revoked.Len())
	}
	// A cookie that expired is refused anyway.
	if _, ok := a.Session(req(c)); ok {
		t.Error("expired cookie accepted")
	}
}

func TestSignOutStoreDown(t *testing.T) {
	st := &memStore{}
	clk := &clock{t: time.Now()}
	key := keyFile(t)
	a, b := replica(t, key, st, clk), replica(t, key, st, clk)
	mine, other := signIn(t, a, true), signIn(t, a, false)

	st.down = true
	// The list cannot be read: nobody is signed out because of it.
	for i := 0; i < 10; i++ {
		clk.add(time.Minute)
		a.Revoked.Refresh(context.Background())
		b.Revoked.Refresh(context.Background())
	}
	if _, ok := b.Session(req(other)); !ok {
		t.Fatal("store down signed people out")
	}
	// A's own sign-out still holds on A at once, and is sent when the store is back.
	logout(a, mine)
	if _, ok := a.Session(req(mine)); ok {
		t.Error("own sign-out not applied while the store is down")
	}
	// Settings rights stop while the list is stale (admins re-sign-in anyway after 15 min).
	fresh := signIn(t, a, true)
	if s, ok := b.Session(req(fresh)); !ok || s.Admin || s.AdminEnded == "" {
		t.Errorf("admin while the list is stale: %+v %v", s, ok)
	}
	st.down = false
	a.Revoked.Refresh(context.Background())
	b.Revoked.Refresh(context.Background())
	if _, ok := b.Session(req(mine)); ok {
		t.Error("pending sign-out not delivered after the store came back")
	}
	if s, ok := b.Session(req(fresh)); !ok || !s.Admin {
		t.Errorf("admin not back with the list: %+v", s)
	}
}

func TestAdminFlagLastsTheSession(t *testing.T) {
	clk := &clock{t: time.Now()}
	a := replica(t, keyFile(t), &memStore{}, clk)
	c := signIn(t, a, true)
	if s, _ := a.Session(req(c)); !s.Admin {
		t.Fatal("not admin right after sign-in")
	}
	clk.add(50 * time.Minute) // past the old 15-minute window, inside the 1 h test session
	a.Revoked.Refresh(context.Background())
	s, ok := a.Session(req(c))
	if !ok || !s.Admin || s.AdminEnded != "" {
		t.Errorf("admin ended after 50 min: %+v %v", s, ok)
	}
	// A cookie from before session ids (no issue time) is never admin.
	body := `{"u":"bob","n":"Bob","e":` + strconv.FormatInt(clk.now().Add(time.Hour).Unix(), 10) + `,"a":true}`
	v := base64.RawURLEncoding.EncodeToString([]byte(body)) + "." + a.Sessions.sign([]byte(body))
	if s, ok := a.Session(req(&http.Cookie{Name: CookieName, Value: v})); !ok || s.Admin {
		t.Errorf("old cookie: %+v %v", s, ok)
	}
}

func TestSignOutLocalOnly(t *testing.T) {
	// No store (dev, one pod): sign-out still ends the session here.
	h := &Handler{Sessions: sessions(t), Check: stub{}}
	c := signIn(t, h, false)
	logout(h, c)
	if _, ok := h.Session(req(c)); ok {
		t.Error("cookie accepted after sign-out")
	}
}

func keyFile(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "key")
	os.WriteFile(p, []byte(strings.Repeat("k", 40)+"\n"), 0o600)
	return p
}
