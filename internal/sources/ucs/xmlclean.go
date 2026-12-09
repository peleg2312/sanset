package ucs

import (
	"bufio"
	"encoding/xml"
	"io"
	"strconv"
	"unicode/utf8"
)

// DecodeStream reads an XML API answer leniently. encoding/xml refuses a
// whole answer for one byte it cannot read: a Latin-1 or Windows-1252
// character in a description ("caf\xe9"), a control character, an HTML
// entity (&nbsp;) or an ISO-8859-1 declaration. One such service profile
// or domain description then failed the class, and with computeSystem or
// lsServer the whole hourly read. Such bytes are read as Latin-1, control
// characters as spaces, and the count is reported (callFilter).
func (a *answer) DecodeStream(r io.Reader) error {
	cr := &cleanReader{r: bufio.NewReaderSize(r, 64<<10)}
	dec := xml.NewDecoder(cr)
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		return in, nil // cleanReader already gives UTF-8
	}
	err := dec.Decode(a)
	a.cleaned = cr.fixed
	return err
}

// cleanReader passes XML through as valid UTF-8 without characters XML 1.0
// forbids. fixed counts the characters it changed.
type cleanReader struct {
	r       *bufio.Reader
	pending []byte
	fixed   int
}

func (c *cleanReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if len(c.pending) > 0 {
			k := copy(p[n:], c.pending)
			c.pending = c.pending[k:]
			n += k
			continue
		}
		r, size, err := c.r.ReadRune()
		if err != nil {
			if n > 0 {
				return n, nil
			}
			return 0, err
		}
		switch {
		case r == utf8.RuneError && size == 1:
			_ = c.r.UnreadRune()
			b, _ := c.r.ReadByte()
			r = rune(b) // Latin-1
			c.fixed++
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r', r == 0xFFFE, r == 0xFFFF:
			r = ' '
			c.fixed++
		}
		if r < utf8.RuneSelf {
			p[n] = byte(r)
			n++
			continue
		}
		c.pending = utf8.AppendRune(c.pending[:0], r)
	}
	return n, nil
}

// cleanedNote says what DecodeStream changed in one class answer.
func cleanedNote(class string, n int) string {
	return class + ": " + strconv.Itoa(n) + " characters that are not valid XML (non-UTF-8 or control characters) read as Latin-1 or spaces"
}
