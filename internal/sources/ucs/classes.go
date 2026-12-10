package ucs

// Classes and endpoints a UCS release does not have (docs/vendor/ucs.md).
//
// A class this release does not know, or one the central-mgr data manager
// does not hold, answers an error (the repo's fixtures use errorCode 103
// "unknown class"; the exact text per release is to be confirmed on site, so
// the words below are matched loosely), or a proxy answers 404/405/501 or a
// web page. All of those mean "not on this version". SANset then:
//   - on UCS Central asks the other data managers with the same session
//     cookie, as ucscsdk does with its dme argument (resource-mgr,
//     operation-mgr, stats-mgr, policy-mgr; ucscsdk ucschandle.query_classid);
//   - remembers per server for an hour which endpoint answered, or that no
//     one has the class, so a 5-minute cycle does not ask again;
//   - leaves the part out with one plain line, never failing the source.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// classMemory is how long "this class is on that endpoint" or "not on this
// server" is believed.
const classMemory = time.Hour

// centralDMEs are the data managers tried, in order, after the configured
// endpoint, when a class is not on it (Central only).
var centralDMEs = []string{"/xmlIM/resource-mgr", "/xmlIM/operation-mgr", "/xmlIM/stats-mgr", "/xmlIM/policy-mgr"}

// ErrClassAbsent: no endpoint of this server has the class.
var ErrClassAbsent = errors.New("class not on this UCS version")

type classState struct {
	path   string // endpoint that answered; "" when absent
	absent bool
	until  time.Time
}

type classMem struct {
	mu sync.Mutex
	m  map[string]classState
}

func (c *classMem) get(class string) (classState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.m[class]
	if !ok || !time.Now().Before(s.until) {
		delete(c.m, class)
		return classState{}, false
	}
	return s, true
}

func (c *classMem) set(class string, s classState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]classState{}
	}
	s.until = time.Now().Add(classMemory)
	c.m[class] = s
}

func (c *classMem) forget(class string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, class)
}

// notHere: the answer says this endpoint does not have the class or the
// path: a 404, 405 or 501, a redirect that was not followed (303 without
// Location), a web page or other non-UCS answer, or an error answer whose
// words (or code 103, the repo's "unknown class") say the class is unknown.
func notHere(err error) bool {
	if err == nil {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		d := strings.ToLower(ae.Descr)
		if sessionExpired(err) || sessionLimit(err) || ae.Code == "551" || ae.Code == "552" {
			return false
		}
		for _, w := range []string{"unknown class", "no such class", "class not found", "invalid class", "unsupported class", "not a valid class", "no class", "classid"} {
			if strings.Contains(d, w) {
				return true
			}
		}
		return ae.Code == "103" && !strings.Contains(d, "too large")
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
	return errors.Is(err, ErrNotUCS)
}

// alternatives are the endpoints to try for a class after path.
func (c *Client) alternatives(path string) []string {
	if c.src.UCS.Mode == "manager" || !strings.HasPrefix(c.path, "/xmlIM/") {
		return nil
	}
	var out []string
	for _, p := range append([]string{c.path}, centralDMEs...) {
		if p != path {
			out = append(out, p)
		}
	}
	return out
}

// resolveClass asks for a class at the remembered or configured endpoint and
// falls back to the others; see the file comment.
func (c *Client) resolveClass(ctx context.Context, attrs [][2]string, class string, f *filter) (*answer, error) {
	if st, ok := c.mem.get(class); ok && st.absent {
		c.absentLine(class)
		return nil, fmt.Errorf("%w (%s was not found earlier this hour)", ErrClassAbsent, class)
	}
	path := c.path
	if st, ok := c.mem.get(class); ok {
		path = st.path
	}
	a, err := c.callFilterAt(ctx, path, "configResolveClass", attrs, f)
	if err == nil {
		return a, nil
	}
	if !notHere(err) {
		return nil, err
	}
	if path != c.path {
		c.mem.forget(class) // the remembered endpoint stopped answering: start over
	}
	for _, alt := range c.alternatives(path) {
		a, aerr := c.callFilterAt(ctx, alt, "configResolveClass", attrs, f)
		if aerr == nil {
			c.mem.set(class, classState{path: alt})
			c.issue("class_endpoint", c.src.Name, fmt.Sprintf("%s is not on %s here: read from %s instead (remembered for an hour)", class, path, alt))
			return a, nil
		}
		if !notHere(aerr) {
			return nil, aerr // auth, timeout...: not an answer about the class
		}
	}
	c.mem.set(class, classState{absent: true})
	c.absentLine(class)
	return nil, fmt.Errorf("%w: %w", ErrClassAbsent, err)
}

// absentLine says once per inventory read that a class is not on this
// server (the 5-minute reads do not add lines).
func (c *Client) absentLine(class string) {
	switch class {
	case "adaptorHostFcIf", "fcPIo", "fabricFcSanEp", "extpolClient":
		return // these have their own line (fallback or refused)
	}
	if c.inventory {
		c.issue("class_absent", c.src.Name, class+" is not on this UCS version (no data manager has it): that part is left out, the rest is read")
	}
}
