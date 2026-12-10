package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Real-site fixes of 2026-12-10 (Unisphere 10.0 to 10.3, exact minor unknown):
//
//  1. A path a release does not have may answer 404, 405, 501, or 303 (a
//     redirect with no usable Location: Unisphere's own "Couldn't find
//     resource for full path"), or a redirect to an HTML page. All of them
//     mean "not on this version": the next way to read it is tried.
//  2. A select list (storage groups, volumes, ports) a release refuses with
//     400 is asked again without the refused optional fields.
//  3. What worked is remembered per server (and array) for an hour.

// learnTTL is how long a learned answer (a missing path, a dropped field) is used.
const learnTTL = time.Hour

type learned struct {
	mu sync.Mutex
	m  map[string]learnEntry
}

type learnEntry struct {
	at     time.Time
	fields []string // a working select; nil for a flag
}

func (l *learned) get(key string) (learnEntry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.m[key]
	if ok && time.Since(e.at) > learnTTL {
		delete(l.m, key)
		return learnEntry{}, false
	}
	return e, ok
}

func (l *learned) set(key string, fields []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string]learnEntry{}
	}
	l.m[key] = learnEntry{at: time.Now(), fields: fields}
}

func (l *learned) has(key string) bool { _, ok := l.get(key); return ok }

// errNotHere is not an error of the source: a path this server answered "not
// on this version" for earlier this hour, so it was not asked again.
var errNotHere = errors.New("not on this Unisphere version (learned earlier this hour)")

// isMissingPath: the answer means "this path does not exist on this version":
// 404, 405, 501, 303 (any redirect that was not followed, or whose target is an
// error page), or a 2xx page that is not JSON (a redirect to the sign-in or
// error page).
func isMissingPath(err error) bool {
	if err == nil {
		return false
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented,
			http.StatusSeeOther, http.StatusMovedPermanently, http.StatusFound,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			return true
		}
		return false
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		return true
	}
	return strings.Contains(err.Error(), "invalid character '<'")
}

// isMissingOrRefused adds 400 (a path that exists with other arguments on
// another release, as the port details do).
func isMissingOrRefused(err error) bool {
	var se *httpx.StatusError
	return isMissingPath(err) || errors.As(err, &se) && se.Code == http.StatusBadRequest
}

func isBadRequest(err error) (*httpx.StatusError, bool) {
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest {
		return se, true
	}
	return nil, false
}

// namedFields returns the fields (full name or the part before the first
// dot) a refusal message names, as whole words.
func namedFields(body string, fields []string) []string {
	body = strings.ToLower(body)
	var out []string
	for _, f := range fields {
		for _, name := range []string{strings.ToLower(f), strings.ToLower(strings.SplitN(f, ".", 2)[0])} {
			if name != "" && wholeWord(body, name) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

var wordChar = regexp.MustCompile(`[a-z0-9_.]`)

func wholeWord(s, w string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], w)
		if j < 0 {
			return false
		}
		a, b := i+j, i+j+len(w)
		okL := a == 0 || !wordChar.MatchString(s[a-1:a])
		okR := b >= len(s) || !wordChar.MatchString(s[b:b+1])
		if okL && okR {
			return true
		}
		i = a + 1
	}
}

// selectList reads an enhanced list with select=required+optional. A 400 is
// answered by dropping the optional fields its text names (else all optional
// ones) and asking again; the select that worked is remembered for this array
// for an hour. dropped is what was left out ("" none). A list still refused
// with only the required fields comes back as the 400.
func (c *Client) selectList(ctx context.Context, base, key string, required, optional []string, out *json.RawMessage) (dropped []string, err error) {
	cur := append(append([]string{}, required...), optional...)
	if e, ok := c.sels.get(key); ok {
		cur = e.fields
		dropped = diffFields(append(append([]string{}, required...), optional...), cur)
	}
	for tries := 0; ; tries++ {
		q := base
		if len(cur) > 0 {
			q = base + "?" + url.Values{"select": {strings.Join(cur, ",")}}.Encode()
		}
		*out = nil
		err = c.getList(ctx, q, out)
		se, bad := isBadRequest(err)
		if !bad || tries >= 4 {
			break
		}
		var opt []string
		for _, f := range cur {
			if !containsStr(required, f) {
				opt = append(opt, f)
			}
		}
		if len(opt) == 0 {
			break
		}
		drop := namedFields(se.Body, opt)
		if len(drop) == 0 {
			drop = opt
		}
		dropped = append(dropped, drop...)
		cur = diffFields(cur, drop)
	}
	if err == nil {
		c.sels.set(key, cur)
	}
	return dropped, err
}

func diffFields(all, minus []string) []string {
	var out []string
	for _, f := range all {
		if !containsStr(minus, f) {
			out = append(out, f)
		}
	}
	return out
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
