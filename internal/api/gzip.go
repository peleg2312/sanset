package api

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
)

// gzipMin is the smallest body worth compressing.
const gzipMin = 1024

var gzipPool = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

// compressible reports whether a Content-Type gains from gzip. Fonts
// (woff2), images and archives are already compressed.
func compressible(ct string) bool {
	ct, _, _ = strings.Cut(ct, ";")
	switch strings.TrimSpace(strings.ToLower(ct)) {
	case "application/json", "application/javascript", "text/javascript", "text/css", "text/html", "text/plain",
		"image/svg+xml", "application/manifest+json", "application/wasm", "text/csv":
		return true
	}
	return false
}

// gzipped compresses responses (API JSON and the UI's files) for clients
// that accept gzip, on the fly: list pages, flows and the UI bundle are
// mostly repeated text. Bodies under gzipMin, already-encoded responses,
// partial content and types that are already compressed pass through.
func gzipped(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if !acceptsGzip(r) || r.Method == http.MethodHead || r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			return strings.ReplaceAll(q, " ", "") != "q=0"
		}
	}
	return false
}

// gzipWriter holds the first gzipMin bytes to decide: small or
// incompressible bodies go out as they are, anything else through gzip.
type gzipWriter struct {
	http.ResponseWriter
	code    int
	buf     []byte
	decided bool
	gz      *gzip.Writer // nil: passing through
}

func (g *gzipWriter) WriteHeader(code int) {
	if code < 200 { // informational: not the response's status
		g.ResponseWriter.WriteHeader(code)
		return
	}
	if g.code == 0 {
		g.code = code
	}
	if code == http.StatusNoContent || code == http.StatusNotModified {
		g.decide(false)
	}
}

func (g *gzipWriter) Write(p []byte) (int, error) {
	if g.code == 0 {
		g.code = http.StatusOK
	}
	if g.decided {
		if g.gz != nil {
			return g.gz.Write(p)
		}
		return g.ResponseWriter.Write(p)
	}
	g.buf = append(g.buf, p...)
	if len(g.buf) >= gzipMin {
		if err := g.decide(true); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// decide sends the header, compressed if big is true and the response
// qualifies, then whatever was buffered.
func (g *gzipWriter) decide(big bool) error {
	if g.decided {
		return nil
	}
	g.decided = true
	h := g.ResponseWriter.Header()
	if g.code == 0 {
		g.code = http.StatusOK
	}
	ct := h.Get("Content-Type")
	if ct == "" && len(g.buf) > 0 {
		ct = http.DetectContentType(g.buf)
	}
	if big && g.code == http.StatusOK && h.Get("Content-Encoding") == "" && h.Get("Content-Range") == "" && compressible(ct) {
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		g.gz = gzipPool.Get().(*gzip.Writer)
		g.gz.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(g.code)
	if len(g.buf) == 0 {
		return nil
	}
	b := g.buf
	g.buf = nil
	var err error
	if g.gz != nil {
		_, err = g.gz.Write(b)
	} else {
		_, err = g.ResponseWriter.Write(b)
	}
	return err
}

// finish flushes a small body as it is, or closes the gzip stream.
func (g *gzipWriter) finish() {
	if !g.decided {
		if g.code == 0 && len(g.buf) == 0 {
			return // the handler wrote nothing: net/http sends its 200
		}
		g.decide(false)
	}
	if g.gz != nil {
		g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipPool.Put(g.gz)
		g.gz = nil
	}
}

// Flush sends what is buffered so far.
func (g *gzipWriter) Flush() {
	g.decide(len(g.buf) >= gzipMin)
	if g.gz != nil {
		g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }
