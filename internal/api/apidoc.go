package api

// The API reference (docs/api.md): an OpenAPI 3.1 document built from the
// routes registered on the mux and the description table in routes_doc.go.
// Answer shapes come from the Go types where the table names one
// (reflection), else from a shape captured from the demo estate
// (apidoc_shapes.json). Served at GET /api/openapi.json; the UI's /api-docs
// page lists it with a search box.

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// routeDoc describes one route (routes_doc.go).
type routeDoc struct {
	Pat   string // "GET /api/vms", as registered
	Sum   string // one plain line
	Query string // query parameters it reads, space separated
	Body  any    // request body type: (*T)(nil)
	Resp  any    // answer type: (*T)(nil); nil: the captured shape
}

// routeDocs is routeDocList by pattern.
var routeDocs = func() map[string]routeDoc {
	m := make(map[string]routeDoc, len(routeDocList))
	for _, d := range routeDocList {
		m[d.Pat] = d
	}
	return m
}()

//go:embed apidoc_shapes.json
var apiShapesJSON []byte

var apiShapes = sync.OnceValue(func() map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	_ = json.Unmarshal(apiShapesJSON, &m)
	return m
})

// queryDocs are the common query parameters' descriptions.
var queryDocs = map[string]string{
	"q":      "text filter",
	"limit":  "rows per page",
	"offset": "rows to skip",
	"sort":   "sort key; a leading - sorts descending",
	"site":   "only objects of this site (Settings > Sites)",
	"vc":     "vCenter name",
	"array":  "array name",
	"range":  "time range, such as 1h, 6h, 24h, 7d",
	"window": "time window, such as 30m, 1h, 24h, 90d",
	"format": "md for Markdown instead of JSON",
}

var apiPathVar = regexp.MustCompile(`\{([^}.]+)(\.\.\.)?\}`)

// apiTags groups a path by its first part after /api/.
func apiTag(path string) string {
	p := strings.TrimPrefix(path, "/api/")
	if p == path {
		return "system"
	}
	tag, _, _ := strings.Cut(p, "/")
	return tag
}

// registered reports whether pattern is a route of mux (a route that is
// off here, such as sign-in without auth, is left out of the document).
func registered(mux *http.ServeMux, pattern string) bool {
	method, path, _ := strings.Cut(pattern, " ")
	target := apiPathVar.ReplaceAllString(path, "x")
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		return false
	}
	_, got := mux.Handler(req)
	return got == pattern
}

// openAPI builds the document for the routes registered on mux.
func openAPI(mux *http.ServeMux, version string) map[string]any {
	g := &schemaGen{comps: map[string]any{}, names: map[reflect.Type]string{}}
	shapes := apiShapes()
	paths := map[string]map[string]any{}
	pats := make([]string, 0, len(routeDocs))
	for p := range routeDocs {
		pats = append(pats, p)
	}
	sort.Strings(pats)
	for _, pat := range pats {
		if mux != nil && !registered(mux, pat) {
			continue
		}
		d := routeDocs[pat]
		method, path, _ := strings.Cut(pat, " ")
		op := map[string]any{"summary": d.Sum, "tags": []string{apiTag(path)},
			"operationId": strings.ToLower(method) + strings.NewReplacer("/", "_", "{", "", "}", "", ".", "", "-", "_").Replace(path)}
		var params []map[string]any
		for _, m := range apiPathVar.FindAllStringSubmatch(path, -1) {
			desc := ""
			if m[2] != "" {
				desc = "the rest of the path, slashes included"
			}
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]any{"type": "string"}, "description": desc})
		}
		for _, q := range strings.Fields(d.Query) {
			params = append(params, map[string]any{"name": q, "in": "query", "schema": map[string]any{"type": "string"}, "description": queryDocs[q]})
		}
		if params != nil {
			op["parameters"] = params
		}
		if d.Body != nil {
			op["requestBody"] = map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": g.of(reflect.TypeOf(d.Body).Elem())}}}
		}
		media := map[string]any{}
		switch {
		case d.Resp != nil:
			media["schema"] = g.of(reflect.TypeOf(d.Resp).Elem())
		case shapes[pat] != nil:
			var sh struct {
				Schema  json.RawMessage
				Example json.RawMessage
			}
			if json.Unmarshal(shapes[pat], &sh) == nil {
				media["schema"] = sh.Schema
				if len(sh.Example) > 0 {
					media["example"] = sh.Example
				}
			}
		default:
			media["schema"] = map[string]any{"type": "object"}
		}
		op["responses"] = map[string]any{
			"200":     map[string]any{"description": "OK", "content": map[string]any{"application/json": media}},
			"default": map[string]any{"description": "Error", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}},
		}
		if paths[path] == nil {
			paths[path] = map[string]any{}
		}
		paths[path][strings.ToLower(method)] = op
	}
	g.comps["Error"] = map[string]any{"type": "object", "properties": map[string]any{"Error": map[string]any{"type": "string"}}}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{"title": "SANset API", "version": cmpOr(version, "dev"),
			"description": "Read-only API of SANset. Sign in with POST /api/login (session cookie). See docs/api.md."},
		"paths": paths,
		"components": map[string]any{
			"schemas":         g.comps,
			"securitySchemes": map[string]any{"session": map[string]any{"type": "apiKey", "in": "cookie", "name": "sanset_session"}},
		},
		"security": []map[string]any{{"session": []string{}}},
	}
}

func (s *Server) apiDocRoutes(mux *http.ServeMux) {
	var (
		once sync.Once
		doc  []byte
	)
	mux.HandleFunc("GET /api/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		// Built on the first request, when every route is registered.
		once.Do(func() { doc, _ = json.Marshal(openAPI(mux, s.Version)) })
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(doc)
	})
}

// ---- JSON schema from Go types ----

type schemaGen struct {
	comps map[string]any
	names map[reflect.Type]string
}

var (
	timeType    = reflect.TypeOf(time.Time{})
	durType     = reflect.TypeOf(time.Duration(0))
	rawType     = reflect.TypeOf(json.RawMessage(nil))
	marshalType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	compName    = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// of is the schema of t; named structs go to components and are referenced.
func (g *schemaGen) of(t reflect.Type) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case t == durType:
		return map[string]any{"type": "integer", "description": "nanoseconds"}
	case t == rawType:
		return map[string]any{}
	case t.Implements(marshalType) || reflect.PointerTo(t).Implements(marshalType):
		return map[string]any{} // its own JSON form
	}
	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "contentEncoding": "base64"}
		}
		return map[string]any{"type": "array", "items": g.of(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": g.of(t.Elem())}
	case reflect.Struct:
		if t.Name() == "" {
			return g.object(t)
		}
		name, ok := g.names[t]
		if !ok {
			name = compName.ReplaceAllString(t.String(), "_")
			name = strings.TrimPrefix(name, "api.")
			g.names[t] = name
			g.comps[name] = map[string]any{} // a placeholder stops recursion
			g.comps[name] = g.object(t)
		}
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	return map[string]any{}
}

// object lists a struct's JSON fields, embedded structs flattened like encoding/json does.
func (g *schemaGen) object(t reflect.Type) map[string]any {
	props := map[string]any{}
	g.fields(t, props, 0)
	return map[string]any{"type": "object", "properties": props}
}

func (g *schemaGen) fields(t reflect.Type, props map[string]any, depth int) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		ft := f.Type
		if f.Anonymous && name == "" {
			et := ft
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct && depth < 4 {
				g.fields(et, props, depth+1)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if _, dup := props[name]; dup {
			continue // the shallower field wins
		}
		sc := g.of(ft)
		if strings.Contains(opts, "string") {
			sc = map[string]any{"type": "string"}
		}
		props[name] = sc
	}
}
