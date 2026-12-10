// Package logx builds SANset's logger: JSON or text by environment, a level
// by environment, secrets removed from every line, and identical lines
// summarised instead of repeated.
//
//	SANSET_LOG_FORMAT  json (default) | text
//	SANSET_LOG_LEVEL   debug | info (default) | warn | error
//
// Why a handler and not care at each call site: errors from the HTTP client
// carry the full URL (query included), config values carry user:pass@ and
// token= pieces, and one new log line written next year must not be the one
// that leaks. The redaction is a net under the code, not a replacement for it.
package logx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Redacted replaces a secret in a line.
const Redacted = "[redacted]"

var (
	// scheme://user:pass@host and scheme://token@host
	reUserinfo = regexp.MustCompile(`(://)[^/\s@"']+@`)
	// Authorization: Bearer xyz / Cookie: a=b / Set-Cookie ... (header lines and Go's map dumps)
	reHeader = regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|set-cookie|cookie|x-auth-token|x-api-key|x-csrf-token)\b(["']?\s*[:=]\s*\[?["']?)[^\r\n"'\]]*`)
	// Bearer abc.def (Basic only ever appears in an Authorization header, handled above)
	reScheme = regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{6,}`)
	// ?token=..&password=.. and password=.. in a message
	reKV = regexp.MustCompile(`(?i)\b((?:[a-z_]*_)?(?:password|passwd|pwd|token|secret|apikey|api_key|sessionid|jsessionid|sid|access_key|private_key))=[^&\s"',;)]+`)
	// "password":"x" in a JSON body echoed into an error
	reJSON = regexp.MustCompile(`(?i)("(?:[a-z_]*_)?(?:password|passwd|secret|token|apikey|api_key|client_secret|credential|passphrase)"\s*:\s*")[^"]*"`)
	// A PEM block
	rePEM = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`)
)

// Redact removes credentials from s: userinfo in URLs, Authorization and
// Cookie headers, Bearer and Basic values, password=/token= pairs, JSON
// password fields and private keys.
func Redact(s string) string {
	if len(s) < 6 {
		return s
	}
	if strings.Contains(s, "-----BEGIN") {
		s = rePEM.ReplaceAllString(s, Redacted)
	}
	s = reUserinfo.ReplaceAllString(s, "${1}"+Redacted+"@")
	s = reHeader.ReplaceAllString(s, "${1}${2}"+Redacted)
	s = reScheme.ReplaceAllString(s, "${1} "+Redacted)
	s = reKV.ReplaceAllString(s, "${1}="+Redacted)
	s = reJSON.ReplaceAllString(s, "${1}"+Redacted+`"`)
	return s
}

// secretKey reports an attribute name whose value is a secret whatever it
// looks like.
func secretKey(k string) bool {
	k = strings.ToLower(k)
	for _, suf := range []string{"password", "passwd", "secret", "token", "authorization", "cookie", "api_key", "apikey", "private_key", "passphrase"} {
		if strings.HasSuffix(k, suf) {
			return true
		}
	}
	return false
}

func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey) {
		return a
	}
	if secretKey(a.Key) && a.Value.Kind() != slog.KindGroup {
		return slog.String(a.Key, Redacted)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(Redact(a.Value.String()))
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case error:
			a.Value = slog.StringValue(Redact(v.Error()))
		case interface{ String() string }:
			a.Value = slog.StringValue(Redact(v.String()))
		}
	}
	return a
}

// Options are the limiter's knobs (tests shrink them).
type Options struct {
	Burst  int           // identical lines let through per Window; default 3
	Window time.Duration // default 1 minute
	Now    func() time.Time
}

// New returns the logger for the process.
func New(w io.Writer, getenv func(string) string) *slog.Logger {
	return NewWith(w, getenv, Options{})
}

// NewWith is New with limiter options.
func NewWith(w io.Writer, getenv func(string) string, o Options) *slog.Logger {
	ho := &slog.HandlerOptions{Level: Level(getenv("SANSET_LOG_LEVEL")), ReplaceAttr: replaceAttr}
	var inner slog.Handler
	if strings.EqualFold(strings.TrimSpace(getenv("SANSET_LOG_FORMAT")), "text") {
		inner = slog.NewTextHandler(w, ho)
	} else {
		inner = slog.NewJSONHandler(w, ho)
	}
	if o.Burst <= 0 {
		o.Burst = 3
	}
	if o.Window <= 0 {
		o.Window = time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return slog.New(&limiter{inner: inner, st: &limState{seen: map[string]*lineState{}}, o: o})
}

// Level reads a level name; anything unknown is info.
func Level(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

type lineState struct {
	start      time.Time
	n          int // lines seen in this window
	suppressed int
}

type limState struct {
	mu   sync.Mutex
	seen map[string]*lineState
}

// limiter lets the first Burst identical lines of a window through and
// counts the rest; the first line of the next window says how many were held
// back. A source that is down for a night writes a handful of lines an hour
// per distinct failure, not one per call.
type limiter struct {
	inner slog.Handler
	st    *limState
	o     Options
	attrs []slog.Attr // from With, part of the identity
}

func (l *limiter) Enabled(ctx context.Context, lv slog.Level) bool { return l.inner.Enabled(ctx, lv) }

func (l *limiter) WithAttrs(as []slog.Attr) slog.Handler {
	return &limiter{inner: l.inner.WithAttrs(as), st: l.st, o: l.o, attrs: append(append([]slog.Attr(nil), l.attrs...), as...)}
}

func (l *limiter) WithGroup(n string) slog.Handler {
	return &limiter{inner: l.inner.WithGroup(n), st: l.st, o: l.o, attrs: l.attrs}
}

func (l *limiter) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < slog.LevelInfo {
		return l.inner.Handle(ctx, r)
	}
	var kb strings.Builder
	kb.WriteString(strconv.Itoa(int(r.Level)))
	kb.WriteByte('|')
	kb.WriteString(r.Message)
	add := func(a slog.Attr) {
		v := a.Value.Resolve()
		switch v.Kind() {
		case slog.KindString:
			kb.WriteString("|" + a.Key + "=" + trunc(v.String()))
		case slog.KindAny:
			if e, ok := v.Any().(error); ok {
				kb.WriteString("|" + a.Key + "=" + trunc(e.Error()))
			}
		}
	}
	for _, a := range l.attrs {
		add(a)
	}
	r.Attrs(func(a slog.Attr) bool { add(a); return true })
	key := kb.String()

	now := l.o.Now()
	l.st.mu.Lock()
	ls := l.st.seen[key]
	if ls == nil || now.Sub(ls.start) >= l.o.Window {
		held := 0
		if ls != nil {
			held = ls.suppressed
		}
		if len(l.st.seen) > 4096 {
			for k, v := range l.st.seen {
				if now.Sub(v.start) >= l.o.Window {
					delete(l.st.seen, k)
				}
			}
			if len(l.st.seen) > 4096 { // all live: start over rather than grow
				l.st.seen = map[string]*lineState{}
			}
		}
		l.st.seen[key] = &lineState{start: now, n: 1}
		l.st.mu.Unlock()
		if held > 0 {
			r.AddAttrs(slog.Int("repeated_since_last", held), slog.String("repeat_window", l.o.Window.String()))
		}
		return l.inner.Handle(ctx, r)
	}
	ls.n++
	if ls.n <= l.o.Burst {
		l.st.mu.Unlock()
		return l.inner.Handle(ctx, r)
	}
	ls.suppressed++
	l.st.mu.Unlock()
	return nil
}

func trunc(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// Stack is the current goroutine's stack as one string for a log line.
func Stack() string { return string(debug.Stack()) }

// Go runs f in a goroutine that logs a panic with its stack and ends, where
// an unrecovered panic would end the whole process.
func Go(name string, f func()) {
	go func() {
		defer Recover(name)
		f()
	}()
}

// Recover is deferred at the top of a goroutine.
func Recover(name string) {
	if p := recover(); p != nil {
		slog.Error("background task panicked; it has stopped", "task", name, "panic", Redact(strings.TrimSpace(sprint(p))), "stack", Stack())
	}
}

func sprint(p any) string {
	if e, ok := p.(error); ok {
		return e.Error()
	}
	if s, ok := p.(string); ok {
		return s
	}
	return fmt.Sprint(p)
}
