// Package brain connects SANset to the storage team's Claude Code brain: a
// team repository in the site's GitLab with the paas-brain-<team> plugin
// (skills, agents, hooks, .mcp.json, team.json), the team's knowledge/ (notes,
// runbooks, incidents the brain's hooks keep writing) and rules/.
//
// The active collector reads the repository (sync.go: one call per check, one
// archive per new commit) and keeps only text: Markdown and the few JSON files
// that describe the plugin. Nothing in it ever runs in SANset: hooks are
// listed, not executed. The api replicas take the result from the collector
// (runtime.go) and give Ask SANset the skills, the notes and the brain's
// read-only MCP servers (mcp.go). See docs/brain.md.
package brain

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Caps on what one archive may hold. A team repository is a few MB of
// Markdown; anything far bigger is not one.
const (
	maxFileBytes  = 512 << 10 // one kept file
	maxKeptBytes  = 24 << 20  // all kept files
	maxReadBytes  = 256 << 20 // uncompressed archive read before giving up
	maxKeptFiles  = 6000
	maxArchiveGzB = 128 << 20 // compressed download
)

// File is one text file kept from the repository.
type File struct {
	Path        string `json:"path"`           // repository path
	Kind        string `json:"kind"`           // skill, skill-file, agent, knowledge, rules
	Name        string `json:"name,omitempty"` // skill or agent name
	Description string `json:"desc,omitempty"` // front matter description
	Text        string `json:"text"`           // the body (front matter included)
	Bytes       int    `json:"bytes"`          // size in the repository
	Off         bool   `json:"off,omitempty"`  // a skill the team switched off for the model (disable-model-invocation)
}

// Server is one MCP server from the plugin's .mcp.json.
type Server struct {
	Name        string            `json:"name"`
	Type        string            `json:"type"` // http, sse, stdio
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Description string            `json:"description,omitempty"`
	// Why SANset cannot use it, if it cannot ("" = usable).
	Unusable string `json:"unusable,omitempty"`
}

// Hook is one hook command from the plugin's hooks/hooks.json. SANset never
// runs them; it lists them and applies its own read-only guard (guard.go).
type Hook struct {
	Event   string `json:"event"`
	Matcher string `json:"matcher,omitempty"`
	Command string `json:"command"`
}

// Bundle is the brain as SANset keeps it.
type Bundle struct {
	Project     string    `json:"project"`
	Ref         string    `json:"ref"`
	Commit      string    `json:"commit"`
	CommittedAt time.Time `json:"committed_at"`
	Message     string    `json:"message,omitempty"`
	Author      string    `json:"author,omitempty"`

	Plugin      string `json:"plugin"` // folder in the repository
	Name        string `json:"name"`   // plugin.json name
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	TeamTitle   string `json:"team_title,omitempty"`

	Files   []File   `json:"files"`
	Servers []Server `json:"servers"`
	Pending []string `json:"pending,omitempty"` // team.json mcp_pending: servers still without an address or token
	Hooks   []Hook   `json:"hooks"`
	Layout  Layout   `json:"layout"`  // where each part was found
	Skipped int      `json:"skipped"` // files in the archive SANset does not keep (code, wheels, images...)
	Bytes   int64    `json:"bytes"`   // kept bytes
}

// Count returns how many files of a kind the bundle holds.
func (b *Bundle) Count(kind string) int {
	n := 0
	for _, f := range b.Files {
		if f.Kind == kind {
			n++
		}
	}
	return n
}

// File returns the kept file at p, or nil.
func (b *Bundle) File(p string) *File {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	for i := range b.Files {
		if b.Files[i].Path == p {
			return &b.Files[i]
		}
	}
	return nil
}

// Skill returns the SKILL.md of the named skill, or nil.
func (b *Bundle) Skill(name string) *File {
	for i := range b.Files {
		if f := &b.Files[i]; f.Kind == "skill" && strings.EqualFold(f.Name, name) {
			return f
		}
	}
	return nil
}

// keep says whether a repository path may be kept at all (before the plugin
// folder is known): Markdown, and the plugin's JSON descriptors.
func keep(p string) bool {
	base := path.Base(p)
	switch {
	case strings.HasSuffix(base, ".md"):
		return strings.Count(p, "/") <= 8
	case base == "plugin.json" && path.Base(path.Dir(p)) == ".claude-plugin",
		base == "marketplace.json" && path.Base(path.Dir(p)) == ".claude-plugin",
		base == ".mcp.json", base == "team.json", base == "hooks.json" && path.Base(path.Dir(p)) == "hooks":
		return strings.Count(p, "/") <= 5
	}
	return false
}

// ReadArchive reads a GitLab repository archive (.tar.gz, one top folder)
// into a Bundle. plugin names the plugin folder ("" = find it); docs limits
// the notes kept to these folders (empty = every Markdown file).
func ReadArchive(r io.Reader, plugin string, docs ...string) (*Bundle, error) {
	zr, err := gzip.NewReader(io.LimitReader(r, maxArchiveGzB))
	if err != nil {
		return nil, fmt.Errorf("brain archive: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	files := map[string][]byte{}
	var kept, read int64
	skipped := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("brain archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue // folders, links (never followed), pax headers
		}
		// GitLab puts everything under <project>-<ref>-<sha>/.
		name := h.Name
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		}
		clean := path.Clean(name)
		if name == "" || clean != name || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || strings.Contains(clean, "/.git/") || strings.HasPrefix(clean, ".git/") {
			skipped++
			continue
		}
		if !keep(clean) || h.Size > maxFileBytes || len(files) >= maxKeptFiles || kept+h.Size > maxKeptBytes {
			skipped++
			read += h.Size
			if read > maxReadBytes {
				return nil, fmt.Errorf("brain archive: more than %d MB; is this the team repository?", maxReadBytes>>20)
			}
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, maxFileBytes+1))
		if err != nil {
			return nil, fmt.Errorf("brain archive: %s: %w", clean, err)
		}
		files[clean] = b
		kept += int64(len(b))
	}
	return FromFiles(files, plugin, skipped, docs...)
}

// FindPlugin picks the plugin folder: the one asked for, else the folder
// with .claude-plugin/plugin.json, a paas-brain-* one first, the shallowest
// next. With no plugin.json anywhere it returns "" (the repository root):
// skills, agents, hooks and .mcp.json are then found wherever they are.
func FindPlugin(paths []string, want string) (string, error) {
	var found []string
	for _, p := range paths {
		if p == ".claude-plugin/plugin.json" {
			found = append(found, "")
		} else if strings.HasSuffix(p, "/.claude-plugin/plugin.json") {
			found = append(found, strings.TrimSuffix(p, "/.claude-plugin/plugin.json"))
		}
	}
	if want != "" {
		want = strings.Trim(want, "/")
		for _, p := range paths {
			if strings.HasPrefix(p, want+"/") {
				return want, nil // asked for by name: plugin.json or not
			}
		}
		return "", fmt.Errorf("folder %s is not in the repository (plugins found: %s)", want, strings.Join(found, ", "))
	}
	if len(found) == 0 {
		return "", nil
	}
	sort.Slice(found, func(i, j int) bool {
		pi, pj := strings.HasPrefix(path.Base(found[i]), "paas-brain-"), strings.HasPrefix(path.Base(found[j]), "paas-brain-")
		if pi != pj {
			return pi
		}
		if di, dj := strings.Count(found[i], "/"), strings.Count(found[j], "/"); di != dj {
			return di < dj
		}
		return found[i] < found[j]
	})
	return found[0], nil
}

// under says whether p is inside folder dir ("" = the whole repository).
func under(p, dir string) bool { return dir == "" || strings.HasPrefix(p, dir+"/") }

// pick returns the file named base closest to the plugin folder: inside
// it, shallowest first; else anywhere in the repository, shallowest first.
func pick(paths []string, plug string, strict bool, match func(string) bool) string {
	best, bestIn, bestDepth := "", false, 1<<30
	for _, p := range paths {
		if !match(p) || (strict && !under(p, plug)) {
			continue
		}
		in, d := under(p, plug), strings.Count(p, "/")
		if best == "" || (in && !bestIn) || (in == bestIn && d < bestDepth) {
			best, bestIn, bestDepth = p, in, d
		}
	}
	return best
}

// Layout says where each part of the brain was found, for Settings and
// `sanset probe brain`: the site's repository may differ from the seed.
type Layout struct {
	Plugin     string   `json:"plugin"`      // "" = repository root
	PluginJSON string   `json:"plugin_json"` // "" = none
	MCPJSON    string   `json:"mcp_json"`
	HooksJSON  string   `json:"hooks_json"`
	TeamJSON   string   `json:"team_json"`
	SkillDirs  []string `json:"skill_dirs"` // folders holding <name>/SKILL.md
	AgentDirs  []string `json:"agent_dirs"`
	DocDirs    []string `json:"doc_dirs"` // top folders of the notes and docs kept
	Notes      []string `json:"notes"`    // what is worth confirming on site
}

// FromFiles builds a Bundle from repository files (path -> content). It
// assumes as little as it can about the layout: skills are any
// <dir>/skills/<name>/SKILL.md, agents any <dir>/agents/<name>.md, the
// server list the .mcp.json nearest the plugin; every other Markdown file
// is a note the model can search. docs limits notes to these folders
// (empty = all).
func FromFiles(files map[string][]byte, plugin string, skipped int, docs ...string) (*Bundle, error) {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	plug, err := FindPlugin(paths, plugin)
	if err != nil {
		return nil, err
	}
	b := &Bundle{Plugin: plug, Files: []File{}, Servers: []Server{}, Hooks: []Hook{}}
	lay := &b.Layout
	lay.Plugin = plug
	join := func(name string) string {
		if plug == "" {
			return name
		}
		return plug + "/" + name
	}
	// With a plugin.json the plugin is a real Claude Code plugin: its own
	// skills, agents, hooks and servers are the brain, other plugins in the
	// repository are not. Without one, look everywhere.
	_, strict := files[join(".claude-plugin/plugin.json")]
	if raw, ok := files[join(".claude-plugin/plugin.json")]; ok {
		lay.PluginJSON = join(".claude-plugin/plugin.json")
		var pj struct{ Name, Version, Description string }
		if err := json.Unmarshal(raw, &pj); err != nil {
			lay.Notes = append(lay.Notes, lay.PluginJSON+" does not parse: "+err.Error())
		}
		b.Name, b.Version, b.Description = pj.Name, pj.Version, pj.Description
	} else {
		lay.Notes = append(lay.Notes, "no .claude-plugin/plugin.json: skills, agents and servers were looked for in the whole repository")
	}
	if b.Name == "" {
		b.Name = path.Base(plug)
		if plug == "" {
			b.Name = "brain"
		}
	}
	// team.json: the title and the servers still waiting for an address.
	if p := pick(paths, plug, strict, func(p string) bool { return path.Base(p) == "team.json" }); p != "" {
		lay.TeamJSON = p
		var team struct {
			Title   string   `json:"title"`
			Pending []string `json:"mcp_pending"`
		}
		if json.Unmarshal(files[p], &team) == nil {
			b.TeamTitle, b.Pending = team.Title, team.Pending
		}
	}
	if p := pick(paths, plug, strict, func(p string) bool { return path.Base(p) == ".mcp.json" }); p != "" {
		lay.MCPJSON = p
		s, err := parseMCPJSON(files[p])
		if err != nil {
			lay.Notes = append(lay.Notes, p+" does not parse: "+err.Error())
		} else {
			b.Servers = s
		}
	} else {
		lay.Notes = append(lay.Notes, "no .mcp.json: the brain's MCP servers are not known")
	}
	if p := pick(paths, plug, strict, func(p string) bool { return path.Base(p) == "hooks.json" }); p != "" {
		lay.HooksJSON = p
		b.Hooks = parseHooks(files[p])
	}
	skillDirs, agentDirs, docDirs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	inDocs := func(p string) bool {
		if len(docs) == 0 {
			return true
		}
		for _, d := range docs {
			if d = strings.Trim(d, "/"); d == "" || under(p, d) {
				return true
			}
		}
		return false
	}
	for _, p := range paths {
		if !strings.HasSuffix(p, ".md") {
			continue
		}
		kind, name := "", ""
		parts := strings.Split(p, "/")
		if strict && !under(p, plug) && (skillFile(parts) != "" || (len(parts) >= 2 && parts[len(parts)-2] == "agents")) {
			skipped++ // another plugin's skill or agent
			continue
		}
		switch n := len(parts); {
		case n >= 3 && parts[n-3] == "skills" && parts[n-1] == "SKILL.md":
			kind, name = "skill", parts[n-2]
			skillDirs[strings.Join(parts[:n-2], "/")] = true
		case skillFile(parts) != "":
			kind, name = "skill-file", skillFile(parts)
		case n >= 2 && parts[n-2] == "agents" && !strings.EqualFold(parts[n-1], "README.md"):
			kind, name = "agent", strings.TrimSuffix(parts[n-1], ".md")
			agentDirs[strings.Join(parts[:n-1], "/")] = true
		case !inDocs(p):
			skipped++
			continue
		case slicesHas(parts, "rules") || path.Base(p) == "CLAUDE.md" || path.Base(p) == "storage.md" || path.Base(p) == "persona.md":
			kind = "rules"
		default:
			kind = "knowledge"
		}
		if kind == "rules" || kind == "knowledge" {
			docDirs[parts[0]] = true
		}
		text := string(files[p])
		fm := frontMatter(text)
		if fm["name"] != "" && (kind == "skill" || kind == "agent") {
			name = fm["name"]
		}
		f := File{Path: p, Kind: kind, Name: name, Description: fm["description"], Text: text, Bytes: len(files[p])}
		f.Off = kind == "skill" && fm["disable-model-invocation"] == "true"
		if f.Description == "" && kind != "skill" && kind != "agent" {
			f.Description = firstLine(text)
		}
		b.Files = append(b.Files, f)
		b.Bytes += int64(len(text))
	}
	lay.SkillDirs, lay.AgentDirs, lay.DocDirs = keys(skillDirs), keys(agentDirs), keys(docDirs)
	if len(lay.SkillDirs) > 1 {
		lay.Notes = append(lay.Notes, "skills in more than one folder: "+strings.Join(lay.SkillDirs, ", ")+" (set the plugin folder to use one)")
	}
	if len(lay.SkillDirs) == 0 {
		lay.Notes = append(lay.Notes, "no skills found (looked for */skills/<name>/SKILL.md)")
	}
	b.Skipped = skipped
	return b, nil
}

// skillFile is the skill a file under skills/<name>/ belongs to ("" = none).
func skillFile(parts []string) string {
	for i := len(parts) - 3; i >= 0; i-- {
		if parts[i] == "skills" && i+2 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

func slicesHas(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// parseMCPJSON reads a Claude Code .mcp.json ({"mcpServers": {...}}, or the
// bare map).
func parseMCPJSON(raw []byte) ([]Server, error) {
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	m := doc.MCPServers
	if m == nil {
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
	}
	out := []Server{}
	for name, r := range m {
		var e struct {
			Type        string            `json:"type"`
			URL         string            `json:"url"`
			Command     string            `json:"command"`
			Headers     map[string]string `json:"headers"`
			Description string            `json:"description"`
		}
		if json.Unmarshal(r, &e) != nil {
			continue
		}
		s := Server{Name: name, Type: e.Type, URL: e.URL, Headers: e.Headers, Description: e.Description}
		if s.Type == "" {
			s.Type = map[bool]string{true: "stdio", false: "http"}[e.Command != ""]
		}
		switch {
		case s.Type == "stdio":
			s.Unusable = "runs a program on the brain's machine; SANset runs no program from the brain"
		case s.Type != "http" && s.Type != "streamable-http" && s.Type != "sse":
			s.Unusable = "type " + s.Type + " is not supported"
		case s.URL == "":
			s.Unusable = "no url"
		case reVar.MatchString(s.URL) || anyVar(s.Headers):
			s.Unusable = "address or token is a ${VARIABLE} set on the brain's machine, not in the repository"
		case strings.Contains(s.URL, "HOST") || anyPlaceholder(s.Headers):
			s.Unusable = "address or token not filled in yet (HOST / TOKEN placeholder)"
		}
		if s.Type == "sse" && s.Unusable == "" {
			s.Unusable = "legacy SSE transport; SANset speaks Streamable HTTP (the brain's own servers do)"
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

var reVar = regexp.MustCompile(`\$\{?[A-Za-z_][A-Za-z0-9_]*`)

func anyVar(h map[string]string) bool {
	for _, v := range h {
		if reVar.MatchString(v) {
			return true
		}
	}
	return false
}

func anyPlaceholder(h map[string]string) bool {
	for _, v := range h {
		if strings.HasSuffix(v, " TOKEN") || v == "TOKEN" {
			return true
		}
	}
	return false
}

func parseHooks(raw []byte) []Hook {
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	out := []Hook{}
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}
	for ev, groups := range doc.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				out = append(out, Hook{Event: ev, Matcher: g.Matcher, Command: h.Command})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Event != out[j].Event {
			return out[i].Event < out[j].Event
		}
		return out[i].Command < out[j].Command
	})
	return out
}

// frontMatter reads the simple "key: value" lines of a YAML front matter.
func frontMatter(text string) map[string]string {
	m := map[string]string{}
	if !strings.HasPrefix(text, "---") {
		return m
	}
	rest := strings.TrimPrefix(text, "---")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return m
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		m[strings.TrimSpace(k)] = v
	}
	return m
}

// Body is the text without its front matter.
func Body(text string) string {
	if !strings.HasPrefix(text, "---") {
		return text
	}
	rest := strings.TrimPrefix(text, "---")
	if end := strings.Index(rest, "\n---"); end >= 0 {
		return strings.TrimLeft(rest[end+4:], "\n")
	}
	return text
}

func firstLine(text string) string {
	for _, l := range strings.Split(Body(text), "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#"))
		if l != "" {
			if len(l) > 120 {
				l = l[:120] + "…"
			}
			return l
		}
	}
	return ""
}

// State is what the collector writes and the api replicas read: the last
// bundle and how the sync stands.
type State struct {
	Status Status  `json:"status"`
	Bundle *Bundle `json:"bundle,omitempty"`
}

// Status is the sync's health, for Settings > Brain.
type Status struct {
	On          bool      `json:"on"`
	GitLab      string    `json:"gitlab"`
	Project     string    `json:"project"`
	Ref         string    `json:"ref"`
	LastCheck   time.Time `json:"last_check"`
	LastSuccess time.Time `json:"last_success"`
	LastChange  time.Time `json:"last_change"` // when a new commit was last taken
	NextCheck   time.Time `json:"next_check"`
	Error       string    `json:"error,omitempty"`
	Calls       int64     `json:"calls"` // GitLab calls since the collector started
	Bytes       int64     `json:"bytes"` // downloaded since the collector started
	Demo        bool      `json:"demo,omitempty"`
}

// Save writes the state atomically.
func Save(p string, st *State) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Load reads a saved state.
func Load(p string) (*State, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return Decode(b)
}

// Decode parses a state.
func Decode(b []byte) (*State, error) {
	var st State
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&st); err != nil {
		return nil, fmt.Errorf("brain state: %w", err)
	}
	return &st, nil
}
