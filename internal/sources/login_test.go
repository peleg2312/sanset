package sources

import (
	"errors"
	"testing"
	"time"
)

var errRefused = errors.New("HTTP 401")

func TestGuardedLogin(t *testing.T) {
	resetLogins()
	clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	loginNow = func() time.Time { return clock }
	defer func() { loginNow = time.Now; resetLogins() }()
	calls := 0
	try := func(key, pw string, err error) error {
		return GuardedLogin("aria", "a", key, "svc", pw, func() error { calls++; return err }, func(e error) bool { return errors.Is(e, errRefused) })
	}
	steps := []struct {
		name      string
		advance   time.Duration
		key, pw   string
		answer    error
		wantCalls int
		wantHeld  bool
	}{
		{"refused", 0, "dir|svc", "old", errRefused, 1, false},
		{"same password held", time.Minute, "dir|svc", "old", nil, 1, true},
		{"another instance, same account, held", time.Minute, "dir|svc", "old", nil, 1, true},
		{"another account is not held", 0, "aria|https://x|admin", "old", nil, 2, false},
		{"a changed password is tried at once", 0, "dir|svc", "new", errRefused, 3, false},
		{"held again", 10 * time.Minute, "dir|svc", "new", nil, 3, true},
		{"after the hold, one try", LoginHold, "dir|svc", "new", nil, 4, false},
		{"a success clears it", 0, "dir|svc", "new", nil, 5, false},
		{"a network error starts no hold", 0, "dir|svc", "new", errors.New("connection refused"), 6, false},
		{"so the next one is tried", 0, "dir|svc", "new", nil, 7, false},
	}
	for _, s := range steps {
		clock = clock.Add(s.advance)
		err := try(s.key, s.pw, s.answer)
		if calls != s.wantCalls || IsLoginHeld(err) != s.wantHeld {
			t.Fatalf("%s: calls %d held %v (%v), want %d %v", s.name, calls, IsLoginHeld(err), err, s.wantCalls, s.wantHeld)
		}
	}
}

func TestAccountKey(t *testing.T) {
	if AccountKey("aria", "https://a", "corp", "SVC") != AccountKey("aria", "https://b", "CORP", "svc") {
		t.Error("one directory account on two instances must share a key")
	}
	if AccountKey("aria", "https://a", "", "admin") == AccountKey("aria", "https://b", "", "admin") {
		t.Error("local accounts of two servers are two accounts")
	}
	if AccountKey("aria", "https://a", "", `CORP\svc`) != AccountKey("aria", "https://b", "", `corp\svc`) {
		t.Error("a domain user name is a directory account")
	}
}
