package httpx

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
)

// decompress undoes the answer's Content-Encoding. gzip is what we ask for;
// deflate (zlib-wrapped, or raw as some servers send it) is read too. An
// empty body with a Content-Encoding (a 204, a 200 with nothing in it) is
// read as empty, not as a broken gzip stream.
func decompress(r io.Reader, resp *http.Response) (io.Reader, error) {
	ce := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch ce {
	case "", "identity":
		return r, nil
	case "gzip", "x-gzip", "deflate":
	default:
		return nil, fmt.Errorf("answer encoded as %q, which SANset does not read", ce)
	}
	br := bufio.NewReader(r)
	head, err := br.Peek(2)
	if len(head) == 0 && errors.Is(err, io.EOF) {
		return br, nil // empty body
	}
	if ce == "deflate" {
		// zlib: CMF byte with method 8, and CMF*256+FLG divisible by 31.
		if len(head) == 2 && head[0]&0x0f == 8 && (uint16(head[0])<<8|uint16(head[1]))%31 == 0 {
			zr, err := zlib.NewReader(br)
			if err != nil {
				return nil, fmt.Errorf("deflate answer: %w", err)
			}
			return zr, nil
		}
		return flate.NewReader(br), nil
	}
	gz, err := gzip.NewReader(br)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF // a gzip header cut short
		}
		return nil, fmt.Errorf("gzip answer: %w", err)
	}
	return gz, nil
}

// sniff keeps the first bytes read through it, to say what an answer that
// would not decode was.
type sniff struct {
	r    io.Reader
	head []byte
}

const sniffLen = 512

func (s *sniff) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if room := sniffLen - len(s.head); room > 0 && n > 0 {
		s.head = append(s.head, p[:min(n, room)]...)
	}
	return n, err
}

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>\s*(.*?)\s*</title>`)

// notData explains an answer that is not the JSON (or XML) asked for: an
// HTML page (a login page after a redirect, a load balancer or proxy error
// page) is the usual one on site, and says more than "invalid character '<'".
// "" when the answer looks like data that is merely malformed.
func notData(resp *http.Response, head []byte, asked string, isXML bool) string {
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	trim := bytes.TrimSpace(head)
	html := ct == "text/html" || bytes.HasPrefix(bytes.ToLower(trim), []byte("<!doctype html")) || bytes.HasPrefix(bytes.ToLower(trim), []byte("<html"))
	if !html && (isXML || len(trim) == 0 || trim[0] != '<') {
		return ""
	}
	what := "an HTML page instead of data"
	if m := titleRe.FindSubmatch(head); m != nil && len(m[1]) > 0 {
		what += fmt.Sprintf(" titled %q", strings.TrimSpace(string(m[1])))
	}
	if resp.Request != nil && resp.Request.URL != nil && stripQuery(asked) != resp.Request.URL.Path {
		return what + " after a redirect to " + resp.Request.URL.Path + ": the session or token is not accepted (a login page), or url points at a portal instead of the API"
	}
	return what + ": a login page, or a proxy or load balancer error page; check url and the account"
}

// certErr: a certificate verification failure, which a retry meets again.
func certErr(err error) bool {
	var (
		unknown  x509.UnknownAuthorityError
		hostname x509.HostnameError
		invalid  x509.CertificateInvalidError
	)
	return errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid)
}
