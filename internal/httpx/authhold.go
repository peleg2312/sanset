package httpx

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// AuthHold is how long credentials refused with 401 are not sent again
// (unless they change). An AD account policy commonly locks after 5-10
// failed binds within 15-30 minutes; one try per hold stays well below.
var AuthHold = 15 * time.Minute

type authHold struct {
	cred      [32]byte
	at, until time.Time
	refused   *StatusError
}

// AuthHeldError is a call not sent because the same credentials were
// refused moments ago. It unwraps to that 401, so callers treat it as one.
type AuthHeldError struct {
	Refused   *StatusError
	At, Until time.Time
}

func (e *AuthHeldError) Error() string {
	return fmt.Sprintf("not sent: the source refused these credentials (HTTP 401) at %s; SANset sends them again at %s, or as soon as the password changes, so the account is not locked out",
		e.At.Format("15:04:05"), e.Until.Format("15:04:05"))
}

func (e *AuthHeldError) Unwrap() error { return e.Refused }

// credentials fingerprints what a password-carrying request presents: its
// Authorization header and body (a login POST carries the password there).
func credentials(r *http.Request, body []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(r.Header.Get("Authorization")))
	h.Write([]byte{0})
	h.Write(body)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (c *Client) heldErr(cred [32]byte, method, path string) error {
	h := c.held.Load()
	if h == nil || h.cred != cred || !time.Now().Before(h.until) {
		return nil
	}
	return &AuthHeldError{Refused: &StatusError{Method: method, Path: stripQuery(path), Code: http.StatusUnauthorized, Body: h.refused.Body}, At: h.at, Until: h.until}
}

func (c *Client) noteAuth(cred [32]byte, code int, method, path string) {
	switch {
	case code == http.StatusUnauthorized:
		now := time.Now()
		c.held.Store(&authHold{cred: cred, at: now, until: now.Add(AuthHold),
			refused: &StatusError{Method: method, Path: stripQuery(path), Code: code}})
		c.count("sanset_source_auth_refused_total")
		slog.Warn("source refused the account's credentials: not sending them again until the hold ends or the password changes",
			"source", c.opt.Source, "instance", c.opt.Instance, "path", stripQuery(path), "hold", AuthHold)
	case code >= 200 && code <= 299:
		c.held.Store(nil)
	}
}
