package kuparashit

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"unicode/utf16"
	"unicode/utf8"
)

// Exports made on Windows often start with a byte order mark: PowerShell 5
// writes UTF-8 with a BOM (Out-File -Encoding utf8) and UTF-16 by default
// (Out-File, ">"). encoding/json reads neither, and VM names on site are in
// Hebrew as well as English, so the text is turned into plain UTF-8 first.

var (
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
	gzipMagic  = []byte{0x1f, 0x8b, 0x08}
)

// CleanText returns b as UTF-8 without a byte order mark. UTF-16 with a
// BOM is converted; anything else is returned as it is.
func CleanText(b []byte) []byte {
	switch {
	case bytes.HasPrefix(b, bomUTF8):
		return b[len(bomUTF8):]
	case bytes.HasPrefix(b, bomUTF16LE):
		return fromUTF16(b[2:], false)
	case bytes.HasPrefix(b, bomUTF16BE):
		return fromUTF16(b[2:], true)
	}
	return b
}

// CleanReader is CleanText for a stream. Plain UTF-8 and UTF-8 with a BOM
// stay streamed; UTF-16 (rare, and only from a file tool) is read whole.
func CleanReader(r io.Reader) io.Reader {
	br := bufio.NewReaderSize(r, 64<<10)
	head, _ := br.Peek(3)
	if bytes.HasPrefix(head, gzipMagic) {
		// A gzipped file served without Content-Encoding (a web server
		// handing out export.json.gz as it is): unzip it here.
		if gz, err := gzip.NewReader(br); err == nil {
			return CleanReader(gz)
		}
	}
	switch {
	case bytes.HasPrefix(head, bomUTF8):
		br.Discard(len(bomUTF8))
		return br
	case bytes.HasPrefix(head, bomUTF16LE), bytes.HasPrefix(head, bomUTF16BE):
		b, err := io.ReadAll(br)
		if err != nil {
			return io.MultiReader(bytes.NewReader(CleanText(b)), errReader{err})
		}
		return bytes.NewReader(CleanText(b))
	}
	return br
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func fromUTF16(b []byte, bigEndian bool) []byte {
	u := make([]uint16, len(b)/2)
	for i := range u {
		if bigEndian {
			u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		} else {
			u[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
		}
	}
	out := make([]byte, 0, len(u))
	for _, r := range utf16.Decode(u) {
		out = utf8.AppendRune(out, r)
	}
	return out
}

// nanReader turns the bare NaN, Infinity and -Infinity that Python's
// json.dumps writes (allow_nan is its default) into null, outside strings.
// encoding/json refuses them, so one such size failed the whole download
// every cycle.
type nanReader struct {
	r       *bufio.Reader
	inStr   bool
	esc     bool
	pending []byte
	fixed   int
}

// NaNReader wraps r (see nanReader). Fixed reports how many it replaced.
func NaNReader(r io.Reader) *nanReader {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(r, 64<<10)
	}
	return &nanReader{r: br}
}

// Fixed is how many NaN/Infinity values were read as null.
func (n *nanReader) Fixed() int { return n.fixed }

var nanWords = [][]byte{[]byte("NaN"), []byte("Infinity"), []byte("-Infinity")}

func (n *nanReader) Read(p []byte) (int, error) {
	i := 0
	for i < len(p) {
		if len(n.pending) > 0 {
			c := copy(p[i:], n.pending)
			n.pending = n.pending[c:]
			i += c
			continue
		}
		b, err := n.r.ReadByte()
		if err != nil {
			if i > 0 {
				return i, nil
			}
			return 0, err
		}
		switch {
		case n.inStr:
			switch {
			case n.esc:
				n.esc = false
			case b == '\\':
				n.esc = true
			case b == '"':
				n.inStr = false
			}
		case b == '"':
			n.inStr = true
		case b == 'N' || b == 'I' || b == '-':
			n.r.UnreadByte()
			if w := n.word(); w > 0 {
				n.r.Discard(w)
				n.fixed++
				n.pending = []byte("null")
				continue
			}
			n.r.ReadByte()
		}
		p[i] = b
		i++
	}
	return i, nil
}

// word is the length of the NaN/Infinity word at the reader, or 0.
func (n *nanReader) word() int {
	for _, w := range nanWords {
		if pk, _ := n.r.Peek(len(w)); bytes.Equal(pk, w) {
			return len(w)
		}
	}
	return 0
}
