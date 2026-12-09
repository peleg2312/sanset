package ucs

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrNotUCS: the answer is not a UCS XML API answer (an HTML login or error
// page of a proxy or load balancer, an empty body, another service on the
// port). Always an error, never "0 objects".
var ErrNotUCS = errors.New("not a UCS XML API answer")

// answerReader decodes one XML API answer as it arrives (httpx
// StreamDecoder), so a class with thousands of objects (adaptorHostFcIf at
// about 10,000 vHBAs on site) is never held as one byte slice next to its
// parsed form.
//
// The root element must be the method that was sent ("<configResolveClass
// ... response="yes">") or "<error>": both are what UCS answers, in a 200
// (ucscsdk ucscxmlcodec.from_xml_str: the root tag names the method, and a
// root "error" carries errorCode/errorDescr;
// https://github.com/CiscoUcs/ucscsdk/blob/master/ucscsdk/ucscxmlcodec.py).
// Anything else, for example the "<html>" of a proxy sign-in page that
// also answers 200, is ErrNotUCS: decoded as before it read as a valid
// answer with no objects, and an hourly read "succeeded" with 0 domains.
type answerReader struct {
	method string
	out    *answer
}

func (d *answerReader) DecodeStream(r io.Reader) error {
	*d.out = answer{}
	head := &headBuf{max: 160}
	// cleanReader (xmlclean.go): Latin-1 bytes, control characters and an
	// ISO-8859-1 declaration are read, not refused, and counted.
	cr := &cleanReader{r: bufio.NewReaderSize(io.TeeReader(r, head), 64<<10)}
	defer func() { d.out.cleaned = cr.fixed }()
	dec := xml.NewDecoder(cr)
	dec.Strict = true
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) { return in, nil }
	var root xml.StartElement
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if head.Len() == 0 {
				return fmt.Errorf("ucs %s: %w: empty answer", d.method, ErrNotUCS)
			}
			return fmt.Errorf("ucs %s: %w: no XML element in %q", d.method, ErrNotUCS, head.String())
		}
		if err != nil {
			return fmt.Errorf("ucs %s: %w (answer starts %q): %w", d.method, ErrNotUCS, head.String(), err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se
			break
		}
	}
	if root.Name.Local != d.method && root.Name.Local != "error" {
		hint := ""
		if strings.EqualFold(root.Name.Local, "html") {
			hint = " (an HTML page: a proxy, load balancer or sign-in page answered instead of UCS; check the source URL and ucs.endpoint)"
		}
		return fmt.Errorf("ucs %s: %w: root <%s>%s, answer starts %q", d.method, ErrNotUCS, root.Name.Local, hint, head.String())
	}
	d.out.XMLName = root.Name
	for _, a := range root.Attr {
		switch a.Name.Local {
		case "errorCode":
			d.out.ErrorCode = a.Value
		case "errorDescr":
			d.out.ErrorDescr = a.Value
		case "outCookie":
			d.out.OutCookie = a.Value
		case "outVersion":
			d.out.OutVersion = a.Value
		case "outRefreshPeriod":
			d.out.OutRefreshPeriod = a.Value
		}
	}
	if root.Name.Local == "error" && d.out.ErrorCode == "" {
		d.out.ErrorCode = "error"
	}
	// Children of the root: outConfigs holds the objects; anything else is
	// skipped. Each object's own children (none with inHierarchical=false)
	// are skipped too.
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return fmt.Errorf("ucs %s: answer cut before </%s>: %w", d.method, root.Name.Local, io.ErrUnexpectedEOF)
		}
		if err != nil {
			return fmt.Errorf("ucs %s: answer cut or broken after %d objects: %w", d.method, len(d.out.OutConfigs.Items), err)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return nil // the root closed
		case xml.StartElement:
			if t.Name.Local != "outConfigs" && t.Name.Local != "outConfig" {
				if err := dec.Skip(); err != nil {
					return fmt.Errorf("ucs %s: %w", d.method, err)
				}
				continue
			}
			if err := d.objects(dec); err != nil {
				return err
			}
		}
	}
}

// objects reads the managed objects inside outConfigs.
func (d *answerReader) objects(dec *xml.Decoder) error {
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return fmt.Errorf("ucs %s: answer cut after %d objects: %w", d.method, len(d.out.OutConfigs.Items), io.ErrUnexpectedEOF)
		}
		if err != nil {
			return fmt.Errorf("ucs %s: answer cut or broken after %d objects: %w", d.method, len(d.out.OutConfigs.Items), err)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return nil
		case xml.StartElement:
			d.out.OutConfigs.Items = append(d.out.OutConfigs.Items, mo{XMLName: t.Name, Attrs: t.Copy().Attr})
			if err := dec.Skip(); err != nil {
				return fmt.Errorf("ucs %s: answer cut or broken after %d objects: %w", d.method, len(d.out.OutConfigs.Items), err)
			}
		}
	}
}

// headBuf keeps the first max bytes that pass through it (for messages).
type headBuf struct {
	bytes.Buffer
	max int
}

func (h *headBuf) Write(p []byte) (int, error) {
	if room := h.max - h.Len(); room > 0 {
		h.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
