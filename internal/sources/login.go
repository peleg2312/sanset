package sources

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// The sign-in guard: a refused sign-in (wrong password, locked or disabled
// account) is never tried again with the same password for LoginHold. The
// accounts are Active Directory accounts; AD locks one after a few failed
// tries (often 5 in 30 minutes), and a locked service account stops every
// tool that uses it, not only SANset. Before, a wrong password was tried
// every cycle (every 5 minutes, per instance, plus a re-login per parallel
// batch after a mid-cycle 401), which locks the account within the hour.
//
// The guard is keyed by account, not by instance: several Aria instances
// signing in with the same AD account share one hold, so three instances do
// not make three failed tries. A changed password (the Secret was updated:
// it is read on every sign-in) is tried at once.

// LoginHold is how long a refused sign-in is not tried again with the same
// password: at most two tries an hour per account.
var LoginHold = 30 * time.Minute

type loginState struct {
	mu     sync.Mutex
	pwSum  [32]byte
	at     time.Time // when it was refused; zero: not held
	reason string
}

var (
	loginMu    sync.Mutex
	loginByKey = map[string]*loginState{}
	loginNow   = time.Now // tests move it
)

func loginFor(key string) *loginState {
	loginMu.Lock()
	defer loginMu.Unlock()
	s := loginByKey[key]
	if s == nil {
		s = &loginState{}
		loginByKey[key] = s
	}
	return s
}

// AccountKey names the account a source signs in with, for the guard: the
// directory account (shared by every instance that uses it) when the source
// signs in through a directory, else the local account of that one server.
func AccountKey(typ, url, directory, user string) string {
	u := strings.ToLower(strings.TrimSpace(user))
	if d := strings.TrimSpace(directory); d != "" || strings.ContainsAny(u, `@\`) {
		return "dir|" + u
	}
	return typ + "|" + strings.ToLower(strings.TrimSpace(url)) + "|" + u
}

// LoginHeldError is returned instead of trying a sign-in the guard holds.
type LoginHeldError struct {
	User   string
	Since  time.Time
	Until  time.Time
	Reason string // the refusal that started the hold
}

func (e *LoginHeldError) Error() string {
	return fmt.Sprintf("sign-in not tried: the last one as %s was refused %s ago (%s); SANset tries again at %s or as soon as the password changes, so the account is not locked out",
		e.User, loginNow().Sub(e.Since).Round(time.Second), e.Reason, e.Until.Local().Format("15:04"))
}

// Explain gives httpx.Explain the kind and sentence of a held sign-in.
func (e *LoginHeldError) Explain() (kind, plain string) {
	return httpx.KindAuthPaused, "sign-in held after a refused one (AD lockout protection): " + e.Error()
}

// IsLoginHeld reports whether err is (or wraps) a LoginHeldError.
func IsLoginHeld(err error) bool {
	var h *LoginHeldError
	return errors.As(err, &h)
}

// GuardedLogin runs login unless the account's last sign-in with this
// password was refused less than LoginHold ago. refused tells a refusal of
// the credentials (401, 403, "locked") from any other failure (network,
// 503), which does not start a hold. Sign-ins of one account run one at a
// time, so parallel callers after a refusal see the hold, not the server.
func GuardedLogin(source, instance, key, user, password string, login func() error, refused func(error) bool) error {
	s := loginFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := sha256.Sum256([]byte(password))
	now := loginNow()
	if !s.at.IsZero() && s.pwSum == sum && now.Sub(s.at) < LoginHold {
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_source_login_held_total{source=%q,instance=%q}`, source, instance)).Inc()
		return &LoginHeldError{User: user, Since: s.at, Until: s.at.Add(LoginHold), Reason: s.reason}
	}
	if !s.at.IsZero() && s.pwSum != sum {
		slog.Info("sign-in: the password changed since the refused sign-in; trying it", "source", source, "instance", instance, "user", user)
	}
	err := login()
	switch {
	case err == nil:
		s.at, s.reason = time.Time{}, ""
	case refused(err):
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_source_login_refused_total{source=%q,instance=%q}`, source, instance)).Inc()
		first := s.at.IsZero() || s.pwSum != sum
		s.at, s.pwSum, s.reason = now, sum, short(err.Error(), 200)
		if first {
			slog.Error("sign-in refused; not trying this password again for a while (AD lockout)", "source", source, "instance", instance,
				"user", user, "hold", LoginHold, "err", err)
		}
	}
	return err
}

// resetLogins forgets every hold (tests).
func resetLogins() {
	loginMu.Lock()
	loginByKey = map[string]*loginState{}
	loginMu.Unlock()
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
