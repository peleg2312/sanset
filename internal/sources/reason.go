package sources

import (
	"strings"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Explain is the plain reason for a cycle error followed by the error
// itself (cut to a readable length), for a probe line. The reason is
// httpx.Why (httpx.Explain's sentence; a held sign-in included, via
// LoginHeldError.Explain). "" for nil.
func Explain(err error) string {
	if err == nil {
		return ""
	}
	msg := httpx.ErrDetail(err)
	why := httpx.Why(err)
	switch {
	case why == "" || strings.Contains(msg, why):
		return msg
	case strings.Contains(why, msg):
		return why
	}
	return why + " (" + msg + ")"
}
