package kuparashit

// Reading the kuparashit HTTP API. It has three downloads (esx, vm, ds), each
// covering every vCenter. Their exact shape is not known yet, so the parser
// accepts the likely ones and says which it saw:
//
//	by-vcenter: {"<vc>": {"<name>": {...}}}  (also {"<vc>": {"esx": {...}}} and {"<vc>": [rows]})
//	rows:       [{"vc": "<vc>", "name": "<name>", ...}]
//	by-name:    {"<name>": {"vc": "<vc>", ...}}
//
// any of them inside {"data"|"items"|"results"|"value": ...}. Each item has
// the same fields as in today's export files (Host, VM, Datastore).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Download kinds, as the API names them.
const (
	KindESX = "esx"
	KindVM  = "vm"
	KindDS  = "ds"
)

// Kinds are the three downloads, in fetch order.
var Kinds = []string{KindESX, KindVM, KindDS}

// Shapes the parser recognises.
const (
	ShapeByVC   = "by-vcenter"
	ShapeRows   = "rows"
	ShapeByName = "by-name"
)

// VCKeys name the vCenter in a row or item, tried in order.
var VCKeys = []string{"vc", "vcenter", "vCenter", "vc_name", "vcenter_name", "vcName"}

// NameKeys name the object in a row, per kind, tried in order. A VM row's
// "hostname" is its ESXi host, so it is never a VM's name.
var NameKeys = map[string][]string{
	KindESX: {"name", "hostname", "esx", "host", "esx_name"},
	KindVM:  {"name", "vm", "vm_name", "vmname"},
	KindDS:  {"name", "ds", "datastore", "ds_name"},
}

// ItemFields are the per-item fields the parser uses (Host, VM, Datastore tags).
var ItemFields = map[string][]string{
	KindESX: {"pwwns", "luns", "cluster", "fi"},
	KindVM:  {"hostname", "datastore", "naas"},
	KindDS:  {"naa", "size", "cluster"},
}

// section is the export file's key for a kind.
var section = map[string]string{KindESX: "esx", KindVM: "vms", KindDS: "ds"}

// sectionAliases are keys a per-vCenter object may use for its section.
var sectionAliases = map[string][]string{
	KindESX: {"esx", "hosts", "esxi"},
	KindVM:  {"vms", "vm", "virtual_machines"},
	KindDS:  {"ds", "datastores"},
}

var wrapperKeys = []string{"data", "items", "results", "value", "result"}

// Download is one parsed download: raw items by vCenter and name.
type Download struct {
	Kind     string
	Shape    string                                // ShapeByVC, ShapeRows, ShapeByName, or "a+b" when mixed
	Wrapper  string                                // "data", "items"... when the answer was wrapped
	Items    map[string]map[string]json.RawMessage // vCenter -> name -> item
	Keys     map[string]int                        // item key -> items carrying a non-empty value
	TopKeys  []string                              // top-level keys of the answer
	Problems []string                              // rows without vCenter or name, duplicates
	// Paging, when the answer has it at its top (or in its wrapper or a
	// links/meta/paging object): the next page's URL, the total number of
	// items, the number of pages. The client follows Next and fails on a
	// total it did not reach, so a paged answer is never taken as all.
	Next  string
	Total int
	Pages int
	count int
	rows  int // items read, with the ones left out
	// Unchanged: the server answered 304 Not Modified to "changed since the
	// last good sync?"; the download carries no items.
	Unchanged bool
}

type fullKey struct{}

// FullFetch marks ctx so that a fetch asks for the whole download, without
// "changed since?" validators: the Syncer needs every item of a kind when
// another kind changed.
func FullFetch(ctx context.Context) context.Context { return context.WithValue(ctx, fullKey{}, true) }

// IsFullFetch says whether ctx asks for the whole download.
func IsFullFetch(ctx context.Context) bool { v, _ := ctx.Value(fullKey{}).(bool); return v }

// Count is the number of items.
func (d *Download) Count() int { return d.count }

// VCs are the vCenters in the download, sorted.
func (d *Download) VCs() []string {
	out := make([]string, 0, len(d.Items))
	for vc := range d.Items {
		out = append(out, vc)
	}
	sort.Strings(out)
	return out
}

// ParseDownload stream-decodes one download. It fails on a shape it does not
// know, naming the top-level keys it saw, and on an empty download.
func ParseDownload(kind string, r io.Reader) (*Download, error) {
	if NameKeys[kind] == nil {
		return nil, fmt.Errorf("unknown download kind %q", kind)
	}
	d := &Download{Kind: kind, Items: map[string]map[string]json.RawMessage{}, Keys: map[string]int{}}
	shapes := map[string]bool{}
	noVC, noName, dup, notObj := 0, 0, 0, 0
	add := func(vc, name string, item json.RawMessage, fields map[string]json.RawMessage) {
		d.rows++
		vc, name = strings.TrimSpace(vc), strings.TrimSpace(name)
		if vc == "" {
			noVC++
			return
		}
		if name == "" {
			noName++
			return
		}
		m := d.Items[vc]
		if m == nil {
			m = map[string]json.RawMessage{}
			d.Items[vc] = m
		}
		if _, ok := m[name]; ok {
			dup++
		} else {
			d.count++
		}
		m[name] = item
		for k, v := range fields {
			if nonEmpty(v) {
				d.Keys[k]++
			}
		}
	}
	// row: one object carrying its vCenter (or vc given) and its name (or name given).
	row := func(raw json.RawMessage, vc, name string) error {
		var f map[string]json.RawMessage
		if b := bytes.TrimSpace(raw); len(b) == 0 || b[0] != '{' || json.Unmarshal(b, &f) != nil {
			// null, a string, a number in the list: one bad row, not a
			// bad download (before, it failed every vCenter).
			d.rows++
			notObj++
			return nil
		}
		if vc == "" {
			vc = pick(f, VCKeys)
		}
		if name == "" {
			name = pick(f, NameKeys[kind])
		}
		add(vc, name, raw, f)
		return nil
	}

	var walk func(dec *json.Decoder, depth int) error
	walk = func(dec *json.Decoder, depth int) error {
		t, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return fmt.Errorf("%s download is empty", kind)
			}
			return fmt.Errorf("%s download: %w", kind, err)
		}
		switch t {
		case json.Delim('['):
			shapes[ShapeRows] = true
			for dec.More() {
				var raw json.RawMessage
				if err := dec.Decode(&raw); err != nil {
					return fmt.Errorf("%s download: %w", kind, err)
				}
				if err := row(raw, "", ""); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case json.Delim('{'):
		default:
			return fmt.Errorf("%s download is not a JSON object or array", kind)
		}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%s download: %w", kind, err)
			}
			key, _ := kt.(string)
			if depth == 0 {
				d.TopKeys = append(d.TopKeys, key)
			}
			if depth < 2 && isPaging(key) {
				var raw json.RawMessage
				if err := dec.Decode(&raw); err != nil {
					return fmt.Errorf("%s download: %w", kind, err)
				}
				d.paging(key, raw)
				continue
			}
			if depth < 2 && isWrapper(key) {
				// Look at the next byte: a wrapper holds an object or array.
				var raw json.RawMessage
				if err := dec.Decode(&raw); err != nil {
					return fmt.Errorf("%s download: %w", kind, err)
				}
				if b := bytes.TrimSpace(raw); len(b) > 0 && (b[0] == '{' || b[0] == '[') {
					d.Wrapper = key
					if err := walk(json.NewDecoder(bytes.NewReader(raw)), depth+1); err != nil {
						return err
					}
				}
				continue
			}
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return fmt.Errorf("%s download: %w", kind, err)
			}
			b := bytes.TrimSpace(raw)
			if len(b) == 0 {
				continue
			}
			switch b[0] {
			case '[': // {"<vc>": [rows]}
				var rows []json.RawMessage
				if err := json.Unmarshal(b, &rows); err != nil {
					return fmt.Errorf("%s download, %q: %w", kind, key, err)
				}
				shapes[ShapeByVC] = true
				for _, x := range rows {
					if err := row(x, key, ""); err != nil {
						return err
					}
				}
			case '{':
				f, fdup, err := objMap(b)
				if err != nil {
					return fmt.Errorf("%s download, %q: %w", kind, key, err)
				}
				if !hasSection(kind, f) && isItem(kind, f) { // {"<name>": {"vc": ...}}
					shapes[ShapeByName] = true
					add(pick(f, VCKeys), key, raw, f)
					continue
				}
				shapes[ShapeByVC] = true
				// {"<vc>": {"esx": {...}}}: today's file under its vCenter.
				for _, s := range sectionAliases[kind] {
					if sec, ok := f[s]; ok && len(bytes.TrimSpace(sec)) > 0 && bytes.TrimSpace(sec)[0] == '{' {
						inner, idup, err := objMap(sec)
						if err != nil {
							return fmt.Errorf("%s download, %q.%s: %w", kind, key, s, err)
						}
						f, fdup = inner, idup
						break
					}
				}
				// A map with a name twice: json.Unmarshal keeps the last
				// silently; count them as the other shapes do.
				dup += fdup
				for name, item := range f {
					var fields map[string]json.RawMessage
					if json.Unmarshal(item, &fields) != nil {
						continue // a scalar beside the items (a count, a timestamp)
					}
					add(key, name, item, fields)
				}
			}
		}
		_, err = dec.Token()
		return err
	}
	cr := CleanReader(r)
	if err := notJSON(kind, cr); err != nil {
		return nil, err
	}
	nr := NaNReader(cr)
	if err := walk(json.NewDecoder(nr), 0); err != nil {
		if errors.Is(err, io.EOF) {
			// The answer stopped before its last bracket: a cut download.
			err = fmt.Errorf("%s download is cut short: %w", kind, io.ErrUnexpectedEOF)
		}
		return nil, err
	}
	var sh []string
	for _, s := range []string{ShapeByVC, ShapeRows, ShapeByName} {
		if shapes[s] {
			sh = append(sh, s)
		}
	}
	d.Shape = strings.Join(sh, "+")
	if n := nr.Fixed(); n > 0 {
		d.Problems = append(d.Problems, fmt.Sprintf("%d bare NaN/Infinity values in the %s download (not JSON; Python writes them): read as empty", n, kind))
	}
	if noVC > 0 {
		d.Problems = append(d.Problems, fmt.Sprintf("%d %s items without a vCenter (looked for %s); left out", noVC, kind, strings.Join(VCKeys, ", ")))
	}
	if notObj > 0 {
		d.Problems = append(d.Problems, fmt.Sprintf("%d %s rows that are not objects (null, text); left out", notObj, kind))
	}
	if noName > 0 {
		d.Problems = append(d.Problems, fmt.Sprintf("%d %s items without a name (looked for %s); left out", noName, kind, strings.Join(NameKeys[kind], ", ")))
	}
	if dup > 0 {
		d.Problems = append(d.Problems, fmt.Sprintf("%d duplicate %s names in one vCenter (last one kept)", dup, kind))
	}
	if d.count == 0 {
		top := d.TopKeys
		if len(top) > 12 {
			top = append(top[:12:12], "...")
		}
		why := "no items"
		if noVC > 0 {
			why = fmt.Sprintf("%d items but none names its vCenter (looked for %s)", noVC, strings.Join(VCKeys, ", "))
		} else if noName > 0 {
			why = fmt.Sprintf("%d items but none has a name (looked for %s)", noName, strings.Join(NameKeys[kind], ", "))
		}
		return nil, fmt.Errorf("%s download: unknown shape or empty: %s; top-level keys seen: [%s]", kind, why, strings.Join(top, " "))
	}
	return d, nil
}

// notJSON fails an answer that is plainly not JSON, saying what it is: an
// HTML page sent with 200 by a proxy, a sign-in or maintenance page. Before,
// the error was "invalid character '<'", which named nothing.
func notJSON(kind string, r io.Reader) error {
	br, ok := r.(*bufio.Reader)
	if !ok {
		return nil
	}
	head, _ := br.Peek(512)
	t := bytes.TrimSpace(head)
	if len(t) == 0 || t[0] == '{' || t[0] == '[' {
		return nil
	}
	if t[0] == '<' {
		what := "an HTML or XML page"
		if m := htmlTitle.FindSubmatch(head); m != nil {
			what += fmt.Sprintf(" titled %q", strings.TrimSpace(string(m[1])))
		}
		return fmt.Errorf("%s download is %s, not JSON (a proxy, sign-in or error page sent with 200?); last files kept: %w", kind, what, httpx.ErrHTMLAnswer)
	}
	return fmt.Errorf("%s download is not JSON: starts %q", kind, string(t[:min(len(t), 40)]))
}

var htmlTitle = regexp.MustCompile(`(?is)<title[^>]*>([^<]{0,80})`)

// Paging keys, matched without case.
var (
	nextKeys   = []string{"next", "nextlink", "@odata.nextlink", "next_link", "next_page", "nextpage", "next_url", "nexturl", "nextpageurl", "next_page_url"}
	totalKeys  = []string{"total", "totalcount", "total_count", "totalitems", "total_items", "totalresults", "total_results", "@odata.count", "totalrecords", "total_records"}
	pagesKeys  = []string{"pages", "totalpages", "total_pages", "pagecount", "page_count", "num_pages"}
	tokenKeys  = []string{"nextpagetoken", "next_page_token", "cursor", "next_cursor", "nextcursor", "continuation", "continuationtoken", "continuation_token"}
	pagingObjs = []string{"links", "_links", "meta", "paging", "pagination", "page_info", "pageinfo"}
)

func inFold(k string, list []string) bool {
	for _, x := range list {
		if strings.EqualFold(k, x) {
			return true
		}
	}
	return false
}

func isPaging(k string) bool {
	return inFold(k, nextKeys) || inFold(k, totalKeys) || inFold(k, pagesKeys) || inFold(k, tokenKeys) || inFold(k, pagingObjs)
}

// paging reads one paging key of the answer.
func (d *Download) paging(key string, raw json.RawMessage) {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || string(b) == "null" {
		return
	}
	switch {
	case inFold(key, pagingObjs):
		var f map[string]json.RawMessage
		if json.Unmarshal(b, &f) == nil {
			for k, v := range f {
				if isPaging(k) && !inFold(k, pagingObjs) {
					d.paging(k, v)
				}
			}
		}
	case inFold(key, nextKeys):
		var s string
		if json.Unmarshal(b, &s) == nil {
			d.Next = strings.TrimSpace(s)
			return
		}
		var o struct{ Href string } // {"next": {"href": "..."}}
		if json.Unmarshal(b, &o) == nil {
			d.Next = strings.TrimSpace(o.Href)
		}
	case inFold(key, tokenKeys):
		var s string
		if json.Unmarshal(b, &s) == nil && strings.TrimSpace(s) != "" {
			d.Problems = append(d.Problems, fmt.Sprintf("the %s answer is paged by %q, which SANset cannot follow: only the first page was read", d.Kind, key))
			d.Pages = max(d.Pages, 2)
		}
	case inFold(key, totalKeys):
		if n, ok := intOf(b); ok {
			d.Total = n
		}
	case inFold(key, pagesKeys):
		if n, ok := intOf(b); ok {
			d.Pages = n
		}
	}
}

func intOf(b []byte) (int, bool) {
	var f float64
	if json.Unmarshal(b, &f) == nil {
		return int(f), true
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		var n int
		if _, err := fmt.Sscan(strings.TrimSpace(s), &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

// Merge adds the next page of the same download to d.
func (d *Download) Merge(p *Download) {
	dup := 0
	for vc, items := range p.Items {
		m := d.Items[vc]
		if m == nil {
			m = map[string]json.RawMessage{}
			d.Items[vc] = m
		}
		for n, it := range items {
			if _, ok := m[n]; ok {
				dup++
			} else {
				d.count++
			}
			m[n] = it
		}
	}
	for k, n := range p.Keys {
		d.Keys[k] += n
	}
	d.rows += p.rows
	d.Problems = append(d.Problems, p.Problems...)
	if dup > 0 {
		d.Problems = append(d.Problems, fmt.Sprintf("%d %s names on two pages in one vCenter (last one kept)", dup, d.Kind))
	}
	d.Next = p.Next
	if p.Total > 0 {
		d.Total = p.Total
	}
	if p.Pages > 0 {
		d.Pages = p.Pages
	}
}

// Incomplete says why d is not the whole download, or "" when it is (or
// when the answer says nothing about paging).
func (d *Download) Incomplete(pagesRead int) string {
	if d.Total > 0 && d.rows < d.Total {
		return fmt.Sprintf("%s download has %d of the %d items it announces (a paged answer?)", d.Kind, d.rows, d.Total)
	}
	if d.Pages > pagesRead {
		return fmt.Sprintf("%s download is paged (%d pages) and only %d was read", d.Kind, d.Pages, pagesRead)
	}
	return ""
}

// objMap decodes a JSON object into its members, raw, in one pass, and
// counts the keys it holds twice (json.Unmarshal keeps the last silently).
func objMap(raw []byte) (map[string]json.RawMessage, int, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	t, err := d.Token()
	if err != nil {
		return nil, 0, err
	}
	if t != json.Delim('{') {
		return nil, 0, fmt.Errorf("not an object")
	}
	m, n := map[string]json.RawMessage{}, 0
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, 0, err
		}
		k, _ := t.(string)
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, 0, err
		}
		if _, ok := m[k]; ok {
			n++
		}
		m[k] = v
	}
	return m, n, nil
}

func isWrapper(k string) bool {
	for _, w := range wrapperKeys {
		if strings.EqualFold(k, w) {
			return true
		}
	}
	return false
}

// isItem says whether an object is one item (has a vCenter key or a field
// of its kind) rather than a map of items.
func isItem(kind string, f map[string]json.RawMessage) bool {
	if pick(f, VCKeys) != "" {
		return true
	}
	for _, k := range ItemFields[kind] {
		if v, ok := f[k]; ok {
			if b := bytes.TrimSpace(v); len(b) == 0 || b[0] != '{' {
				return true
			}
		}
	}
	return false
}

// hasSection says whether a per-vCenter object holds its items under a
// section key, like today's file ({"vc": ..., "esx": {...}}).
func hasSection(kind string, f map[string]json.RawMessage) bool {
	for _, s := range sectionAliases[kind] {
		if b := bytes.TrimSpace(f[s]); len(b) > 0 && b[0] == '{' {
			return true
		}
	}
	return false
}

// pick returns the first of keys that holds a non-empty string.
func pick(f map[string]json.RawMessage, keys []string) string {
	for _, k := range keys {
		if v, ok := f[k]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func nonEmpty(v json.RawMessage) bool {
	switch s := string(bytes.TrimSpace(v)); s {
	case "", "null", `""`, "[]", "{}":
		return false
	}
	return true
}

// vcGroups maps each vCenter (first spelling seen) to its spellings in the
// downloads. One vCenter spelled two ways ("VC01.corp" in one download,
// "vc01.corp" in another) is one vCenter: its hosts and VMs must meet in one
// file.
func vcGroups(dl map[string]*Download) map[string][]string {
	canon := map[string]string{}
	out := map[string][]string{}
	order := map[string]int{} // canonical name -> when first seen
	for _, kind := range Kinds {
		d := dl[kind]
		if d == nil {
			continue
		}
		for _, vc := range d.VCs() {
			low := strings.ToLower(vc)
			c, ok := canon[low]
			if !ok {
				c = vc
				canon[low] = vc
				order[vc] = len(order)
			}
			if !slices.Contains(out[c], vc) {
				out[c] = append(out[c], vc)
			}
		}
	}
	// "vc01" in one download and "vc01.corp.local" in another are one
	// vCenter too, when no other vCenter shares the first label. The
	// spelling seen first (esx download first) names it.
	long := map[string][]string{} // first label -> canonical names with a dot
	for c := range out {
		if l := strings.ToLower(c); strings.Contains(l, ".") && net.ParseIP(l) == nil {
			first, _, _ := strings.Cut(l, ".")
			long[first] = append(long[first], c)
		}
	}
	for c := range out {
		l := strings.ToLower(c)
		if strings.Contains(l, ".") || len(long[l]) != 1 {
			continue
		}
		keep, drop := long[l][0], c
		if order[drop] < order[keep] {
			keep, drop = drop, keep
		}
		for _, x := range out[drop] {
			if !slices.Contains(out[keep], x) {
				out[keep] = append(out[keep], x)
			}
		}
		delete(out, drop)
	}
	for _, sp := range out {
		sort.Strings(sp)
	}
	return out
}

// writeDoc writes one vCenter's export document ({"vc", "esx", "vms",
// "ds"}, names sorted, items compacted) to w as it goes: a vCenter's file is
// never built whole in memory.
func writeDoc(w io.Writer, vc string, spellings []string, dl map[string]*Download) error {
	bw := bufio.NewWriterSize(w, 256<<10)
	vcj, _ := json.Marshal(vc)
	bw.WriteString(`{"vc":`)
	bw.Write(vcj)
	var item bytes.Buffer
	for _, kind := range Kinds {
		bw.WriteString(`,"` + section[kind] + `":{`)
		merged := map[string]json.RawMessage{}
		if d := dl[kind]; d != nil {
			for _, sp := range spellings { // sorted, as d.VCs(): the last spelling wins a shared name
				for n, it := range d.Items[sp] {
					merged[n] = it
				}
			}
		}
		names := make([]string, 0, len(merged))
		for n := range merged {
			names = append(names, n)
		}
		sort.Strings(names)
		for i, n := range names {
			if i > 0 {
				bw.WriteByte(',')
			}
			nj, _ := json.Marshal(n)
			bw.Write(nj)
			bw.WriteByte(':')
			item.Reset()
			if err := json.Compact(&item, merged[n]); err != nil {
				return fmt.Errorf("%s item %q: %w", kind, n, err)
			}
			bw.Write(item.Bytes())
		}
		bw.WriteByte('}')
	}
	bw.WriteByte('}')
	return bw.Flush()
}

// Split joins the three downloads into one export document per vCenter, in
// the format of the export files. A vCenter missing from one download gets
// an empty map there. Everything is in memory: Sync writes each file as it
// goes instead.
func Split(dl map[string]*Download) map[string][]byte {
	out := map[string][]byte{}
	for vc, sp := range vcGroups(dl) {
		var b bytes.Buffer
		if writeDoc(&b, vc, sp, dl) == nil {
			out[vc] = b.Bytes()
		}
	}
	return out
}

// ParseEach builds each vCenter's export document from the downloads, as
// Sync writes it, and parses it (Parse), one vCenter at a time, so the
// probe can say what the topology job will leave out. Sorted by vCenter.
func ParseEach(dl map[string]*Download, fn func(vc string, e *Export, err error)) {
	groups := vcGroups(dl)
	vcs := make([]string, 0, len(groups))
	for vc := range groups {
		vcs = append(vcs, vc)
	}
	sort.Strings(vcs)
	var b bytes.Buffer
	for _, vc := range vcs {
		b.Reset()
		if err := writeDoc(&b, vc, groups[vc], dl); err != nil {
			fn(vc, nil, err)
			continue
		}
		e, err := Parse(b.Bytes(), vc)
		fn(vc, e, err)
	}
}

var unsafeFile = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// FileName is the export file of a vCenter in the folder. A name with
// other characters (Hebrew, spaces) gets a short hash of the full name, so
// two such vCenters never share one file.
func FileName(vc string) string {
	n := strings.Trim(unsafeFile.ReplaceAllString(vc, "_"), "._")
	if n == "" {
		n = "vcenter"
	}
	if n != vc {
		sum := sha256.Sum256([]byte(vc))
		n += "-" + hex.EncodeToString(sum[:4])
	}
	return n + ".json"
}

// WriteFileAtomic writes b to path through a temporary file, fsync and rename.
func WriteFileAtomic(path string, b []byte) error {
	_, err := writeIfChanged(path, func(w io.Writer) error { _, err := w.Write(b); return err }, false)
	return err
}

// writeIfChanged streams write's output into a temporary file next to path.
// When onlyChanged is set and path already holds the same bytes (by
// SHA-256), the temporary file is dropped and path is left alone; otherwise
// it is fsynced and renamed over path. A failed write never touches path.
func writeIfChanged(path string, write func(io.Writer) error, onlyChanged bool) (changed bool, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	defer func() {
		if err != nil || !changed {
			os.Remove(tmp)
		}
	}()
	h := sha256.New()
	err = write(io.MultiWriter(f, h))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	if onlyChanged {
		if old, oerr := fileSHA256(path); oerr == nil && bytes.Equal(old, h.Sum(nil)) {
			return false, nil
		}
	}
	if err = os.Chmod(tmp, 0o644); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return false, err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return true, nil
}

func fileSHA256(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// Section is the export file's key for a download kind (esx, vms, ds).
func Section(kind string) string { return section[kind] }
