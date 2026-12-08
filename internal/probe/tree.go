package probe

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"strings"
)

// Body kinds.
const (
	KindJSON = "json"
	KindXML  = "xml"
	KindText = "text"
)

// ParseBody turns an answer into a tree of map[string]any, []any, string,
// json.Number, bool and nil. JSON and XML that stop early (an answer cut at
// the observe cap, a dropped connection) are closed where they stop, so the
// part that came is still checked and captured. XML becomes the same shape:
// attributes and child elements are keys, a repeated child is an array, a
// leaf element is its text. Anything else is KindText with the text as tree.
func ParseBody(b []byte) (tree any, kind string, complete bool) {
	t := bytes.TrimSpace(b)
	if len(t) == 0 {
		return nil, KindText, true
	}
	switch t[0] {
	case '{', '[', '"':
		tree, complete = parseJSON(t)
		return tree, KindJSON, complete
	case '<':
		tree, complete = parseXML(t)
		return tree, KindXML, complete
	}
	var n json.Number
	if json.Unmarshal(t, &n) == nil {
		return n, KindJSON, true
	}
	return string(t), KindText, true
}

func parseJSON(b []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	type frame struct {
		obj     map[string]any
		arr     []any
		isObj   bool
		key     string
		haveKey bool
	}
	var (
		stack []*frame
		root  any
		done  bool
	)
	put := func(v any) {
		if len(stack) == 0 {
			root, done = v, true
			return
		}
		f := stack[len(stack)-1]
		if f.isObj {
			f.obj[f.key] = v
			f.haveKey = false
			return
		}
		f.arr = append(f.arr, v)
	}
	closeTop := func() {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if f.isObj {
			put(f.obj)
		} else {
			if f.arr == nil {
				f.arr = []any{}
			}
			put(f.arr)
		}
	}
	for !done {
		tok, err := dec.Token()
		if err != nil {
			for len(stack) > 0 {
				closeTop()
			}
			return root, false
		}
		if len(stack) > 0 {
			if f := stack[len(stack)-1]; f.isObj && !f.haveKey {
				if k, ok := tok.(string); ok {
					f.key, f.haveKey = k, true
					continue
				}
			}
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				stack = append(stack, &frame{obj: map[string]any{}, isObj: true})
			case '[':
				stack = append(stack, &frame{})
			default:
				closeTop()
			}
		default:
			put(v)
		}
	}
	return root, true
}

func parseXML(b []byte) (any, bool) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = false
	type frame struct {
		name  string
		attrs map[string]any
		text  strings.Builder
	}
	root := map[string]any{}
	var stack []*frame
	add := func(parent map[string]any, name string, v any) {
		switch prev := parent[name].(type) {
		case nil:
			parent[name] = v
		case []any:
			parent[name] = append(prev, v)
		default:
			parent[name] = []any{prev, v}
		}
	}
	closeTop := func() {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		var v any = f.attrs
		txt := strings.TrimSpace(f.text.String())
		if len(f.attrs) == 0 {
			v = txt
		} else if txt != "" {
			f.attrs["#text"] = txt
		}
		parent := root
		if len(stack) > 0 {
			parent = stack[len(stack)-1].attrs
		}
		add(parent, f.name, v)
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			complete := err == io.EOF && len(stack) == 0
			for len(stack) > 0 {
				closeTop()
			}
			return root, complete
		}
		switch t := tok.(type) {
		case xml.StartElement:
			f := &frame{name: t.Name.Local, attrs: map[string]any{}}
			for _, a := range t.Attr {
				f.attrs[a.Name.Local] = a.Value
			}
			stack = append(stack, f)
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.Write(t)
			}
		case xml.EndElement:
			if len(stack) > 0 {
				closeTop()
			}
		}
	}
}
