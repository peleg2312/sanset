package httpx

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// AuthPause is how long a client sends nothing with credentials the source
// refused (401). A wrong password does not get right by trying again, but
// every try counts towards the account's lockout (Unisphere and PowerFlex
// accounts are often AD accounts: the site locks after 5 wrong passwords).
// A changed password (rotated Secret) is a new key and is tried at once.
var AuthPause = 30 * time.Minute

// AuthPausedError: the call was not sent, because the same credentials were
// refused (401) a short while ago.
type AuthPausedError struct {
	Method, Path string
	Until        time.Time
}

func (e *AuthPausedError) plain() string {
	return kindText[KindAuthPaused] + " at " + e.Until.Format("15:04")
}

func (e *AuthPausedError) Error() string {
	return fmt.Sprintf("%s %s: not sent: %s", e.Method, e.Path, e.plain())
}

// IsAuthPaused reports whether err is a call held back by the 401 pause.
func IsAuthPaused(err error) bool {
	var ap *AuthPausedError
	return errors.As(err, &ap)
}

// authLatch remembers refused credentials (by hash, never the secret itself).
type authLatch struct {
	mu     sync.Mutex
	until  map[[32]byte]time.Time
	probed map[[32]byte]time.Time
}

func (l *authLatch) paused(k [32]byte, now time.Time) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	u, ok := l.until[k]
	if ok && now.Before(u) {
		return u, true
	}
	return time.Time{}, false
}

func (l *authLatch) set(k [32]byte, now time.Time) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.until == nil {
		l.until = map[[32]byte]time.Time{}
	}
	u := now.Add(AuthPause)
	l.until[k] = u
	return u
}

func (l *authLatch) clear(k [32]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.until, k)
	delete(l.probed, k)
}

// probeOnce reports whether a check of these credentials is due (one per AuthPause).
func (l *authLatch) probeOnce(k [32]byte, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.probed == nil {
		l.probed = map[[32]byte]time.Time{}
	}
	if t, ok := l.probed[k]; ok && now.Sub(t) < AuthPause {
		return false
	}
	l.probed[k] = now
	return true
}

// credKey identifies the credentials a request carries: its Authorization
// header and, on a login path (credentials in the body), the body.
func (c *Client) credKey(r *http.Request, path string, body []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(r.Header.Get("Authorization")))
	if c.authPath(path) && len(body) > 0 { // a login POST: the credentials are the body
		h.Write([]byte{0})
		h.Write([]byte(stripQuery(path)))
		h.Write([]byte{0})
		h.Write(body)
	}
	var k [32]byte
	copy(k[:], h.Sum(nil))
	return k
}

func (c *Client) authPath(path string) bool {
	p := stripQuery(path)
	for _, a := range c.opt.AuthPaths {
		if a == p {
			return true
		}
	}
	return false
}

// keyFor builds the credential key a call to path would carry.
func (c *Client) keyFor(method, path string, body []byte) [32]byte {
	r, _ := http.NewRequest(method, c.opt.BaseURL+path, nil)
	if r == nil {
		r = &http.Request{Header: http.Header{}}
	}
	if c.opt.Auth != nil {
		c.opt.Auth(r)
	}
	return c.credKey(r, path, body)
}

// noteAuth acts on a 401 to a call that is not a credential check: when an
// AuthProbe path is set, it is asked once (per AuthPause) with the same
// credentials. A 401 there pauses them; an answer there means only this
// object is refused (a role missing on one array), and nothing is paused.
func (c *Client) noteAuth(ctx context.Context, method, path string, body []byte) {
	if c.opt.AuthProbe == "" || c.authPath(path) {
		return
	}
	k := c.keyFor(method, path, body)
	if !c.latch.probeOnce(k, time.Now()) {
		return
	}
	_, _ = c.once(ctx, http.MethodGet, c.opt.AuthProbe, nil, nil, false)
}

func (c *Client) logPause(path string, until time.Time) {
	slog.Error("source refused the user name or password (HTTP 401): sign-ins paused so the account is not locked out",
		"source", c.opt.Source, "instance", c.opt.Instance, "path", stripQuery(path), "until", until.Format(time.RFC3339),
		"fix", "correct the password in the source's Secret: SANset uses it at once")
	c.count("sanset_source_auth_paused_total")
}
