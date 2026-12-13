// Package mcpplugin builds the SANset Claude Code plugin: a local
// marketplace holding one plugin, "sanset", with SANset's MCP server in
// .mcp.json, skills for common SAN tasks and read-only agents
// (docs/mcp-plugin.md). Settings > MCP downloads it with this site's URL and,
// when asked, a token filled in.
//
// The skills and agents live as files under plugin/sanset/ (embedded): edit
// them there. plugin.json, .mcp.json, marketplace.json, README.md and the
// tool reference are written here, per download.
package mcpplugin

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"
)

//go:embed all:plugin
var files embed.FS

// Root is the folder the zip unpacks to (the marketplace root).
const Root = "sanset-claude-plugin"

// Plugin and server names. Claude Code names the tools
// mcp__plugin_sanset_sanset__<tool>.
const (
	PluginName      = "sanset"
	ServerName      = "sanset"
	MarketplaceName = "sanset-local"
	TokenEnv        = "SANSET_MCP_TOKEN"
)

// Tool is one MCP tool, for the reference file.
type Tool struct{ Name, Title, Description string }

// Prompt is one MCP prompt (recipe).
type Prompt struct{ Name, Description string }

// Options say what goes into one download.
type Options struct {
	URL     string // SANset's base URL, e.g. https://sanset.corp.local (the /mcp path is added)
	Token   string // filled into .mcp.json; empty: read from $SANSET_MCP_TOKEN
	Client  string // the token's client name, for the README
	Version string // SANset version: the plugin's version
	CA      bool   // the URL is https with an internal CA: README says NODE_EXTRA_CA_CERTS
	Tools   []Tool
	Prompts []Prompt
	Now     time.Time
}

// MCPURL is the /mcp endpoint for a base URL.
func MCPURL(base string) string {
	return strings.TrimRight(base, "/") + "/mcp"
}

// CheckURL accepts an http(s) URL with a host and no credentials.
func CheckURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("give SANset's address as http(s)://host[:port]")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the address takes no user, query or #fragment")
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/mcp")
	return strings.TrimRight(u.String(), "/"), nil
}

// MCPJSON is the plugin's .mcp.json.
func MCPJSON(o Options) []byte {
	auth := "Bearer ${" + TokenEnv + "}"
	if o.Token != "" {
		auth = "Bearer " + o.Token
	}
	m := map[string]any{"mcpServers": map[string]any{ServerName: map[string]any{
		"type":    "http",
		"url":     MCPURL(o.URL),
		"headers": map[string]string{"Authorization": auth},
	}}}
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

func pluginJSON(o Options) []byte {
	m := map[string]any{
		"name":        PluginName,
		"displayName": "SANset",
		"version":     cleanVersion(o.Version),
		"description": "SANset's read-only SAN map as an MCP server, with skills for slow VMs, maintenance impact, LUN removal, capacity, change checks, fabric health and the morning check.",
		"author":      map[string]string{"name": "SANset"},
		"keywords":    []string{"san", "storage", "powermax", "powerflex", "netapp", "mds", "vmware"},
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

func marketplaceJSON(o Options) []byte {
	m := map[string]any{
		"name":        MarketplaceName,
		"owner":       map[string]string{"name": "SANset"},
		"description": "SANset's Claude Code plugin, from Settings > MCP.",
		"plugins": []map[string]any{{
			"name": PluginName, "source": "./" + PluginName,
			"description": "SANset MCP server, SAN skills and read-only agents",
			"version":     cleanVersion(o.Version),
		}},
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

// cleanVersion keeps a version Claude Code shows as is ("dev" for none).
func cleanVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return "0.0.0-dev"
	}
	return v
}

// Skill is one skill in the plugin, for Settings and the docs.
type Skill struct{ Name, Description, Args string }

// Agent is one agent in the plugin.
type Agent struct{ Name, Description string }

// Skills lists the plugin's skills (name, description, argument hint).
func Skills() []Skill {
	var out []Skill
	ents, _ := fs.ReadDir(files, "plugin/sanset/skills")
	for _, e := range ents {
		b, err := fs.ReadFile(files, "plugin/sanset/skills/"+e.Name()+"/SKILL.md")
		if err != nil {
			continue
		}
		fm := front(b)
		out = append(out, Skill{Name: cmpOr(fm["name"], e.Name()), Description: fm["description"], Args: strings.Trim(fm["argument-hint"], `"`)})
	}
	return out
}

// Agents lists the plugin's agents.
func Agents() []Agent {
	var out []Agent
	ents, _ := fs.ReadDir(files, "plugin/sanset/agents")
	for _, e := range ents {
		b, err := fs.ReadFile(files, "plugin/sanset/agents/"+e.Name())
		if err != nil {
			continue
		}
		fm := front(b)
		out = append(out, Agent{Name: cmpOr(fm["name"], strings.TrimSuffix(e.Name(), ".md")), Description: fm["description"]})
	}
	return out
}

// Bodies returns every skill and agent file (path -> text), for tests.
func Bodies() map[string]string {
	out := map[string]string{}
	fs.WalkDir(files, "plugin", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(files, p)
			out[strings.TrimPrefix(p, "plugin/")] = string(b)
		}
		return nil
	})
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// front reads simple "key: value" YAML front matter.
func front(b []byte) map[string]string {
	out := map[string]string{}
	s := string(b)
	if !strings.HasPrefix(s, "---\n") {
		return out
	}
	end := strings.Index(s[4:], "\n---")
	if end < 0 {
		return out
	}
	for _, line := range strings.Split(s[4:4+end], "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

func toolsMD(o Options) []byte {
	var b strings.Builder
	b.WriteString("# SANset MCP tools\n\nEvery tool is read-only. In Claude Code they show as `mcp__plugin_sanset_sanset__<tool>`.\n\n")
	b.WriteString("| Tool | What it answers |\n| --- | --- |\n")
	ts := append([]Tool(nil), o.Tools...)
	sort.Slice(ts, func(i, j int) bool { return ts[i].Name < ts[j].Name })
	for _, t := range ts {
		fmt.Fprintf(&b, "| `%s` | **%s.** %s |\n", t.Name, t.Title, cell(t.Description))
	}
	if len(o.Prompts) > 0 {
		b.WriteString("\n## Recipes (MCP prompts)\n\nIn Claude Code: `/mcp__plugin_sanset_sanset__<prompt>`.\n\n| Prompt | Use for |\n| --- | --- |\n")
		for _, p := range o.Prompts {
			fmt.Fprintf(&b, "| `%s` | %s |\n", p.Name, cell(p.Description))
		}
	}
	return []byte(b.String())
}

func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ").Replace(s)
}

func readme(o Options) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# SANset plugin for Claude Code\n\nDownloaded from SANset %s on %s. MCP endpoint: %s\n\n", o.Version, o.Now.UTC().Format("2006-01-02 15:04 UTC"), MCPURL(o.URL))
	if o.Token != "" {
		fmt.Fprintf(&b, "The token of client **%s** is inside `sanset/.mcp.json`. Keep this folder private; revoke the token on SANset > Settings > MCP if it leaks.\n\n", o.Client)
	} else {
		fmt.Fprintf(&b, "No token inside: `sanset/.mcp.json` reads it from the environment variable `%s`. Set it where Claude Code runs:\n\n    export %s=<token from Settings > MCP>\n\n", TokenEnv, TokenEnv)
	}
	b.WriteString(`## Install

One person, on the machine that runs Claude Code:

    claude plugin marketplace add /path/to/` + Root + `
    claude plugin install sanset@` + MarketplaceName + `

Or inside Claude Code: ` + "`/plugin marketplace add /path/to/" + Root + "`" + ` then ` + "`/plugin install sanset@" + MarketplaceName + "`" + `.
Try it without installing: ` + "`claude --plugin-dir /path/to/" + Root + "/sanset`" + `.

The team brain (paas-brain-<team> layout): copy the ` + "`sanset/`" + ` folder next to
the team plugin in the brain repository and add this entry to the brain's
` + "`.claude-plugin/marketplace.json`" + ` plugins list:

    {"name": "sanset", "source": "./sanset", "description": "SANset MCP server, SAN skills and read-only agents"}

For a repository, download the plugin **without** a token and set ` + TokenEnv + `
for the brain's users (the token stays out of git).

Check: run ` + "`/mcp`" + ` in Claude Code: ` + "`plugin:sanset:sanset`" + ` is connected. Then ask
"why is <vm> slow" or run ` + "`/sanset:slow-vm <vm>`" + `.
`)
	if o.CA {
		b.WriteString("\nSANset's certificate is from an internal CA: start Claude Code with `NODE_EXTRA_CA_CERTS=/path/to/corp-ca.pem` so it trusts it.\n")
	}
	b.WriteString("\n## What is inside\n\n- `sanset/.mcp.json`: the SANset MCP server (read-only tools, prompts, resources).\n- `sanset/skills/`: ")
	var names []string
	for _, s := range Skills() {
		names = append(names, "`/sanset:"+s.Name+"`")
	}
	b.WriteString(strings.Join(names, ", "))
	b.WriteString(".\n- `sanset/agents/`: ")
	names = names[:0]
	for _, a := range Agents() {
		names = append(names, "`"+a.Name+"`")
	}
	b.WriteString(strings.Join(names, ", "))
	b.WriteString(" (read-only: no Write or Edit).\n- `sanset/TOOLS.md`: every SANset MCP tool and prompt.\n\nNo hooks: SANset's tools are read-only by construction, so there is nothing to guard.\n")
	return []byte(b.String())
}

// Zip builds the download.
func Zip(o Options) ([]byte, error) {
	if o.URL == "" {
		return nil, errors.New("no SANset address")
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name string, data []byte) error {
		h := &zip.FileHeader{Name: path.Join(Root, name), Method: zip.Deflate, Modified: o.Now}
		h.SetMode(0o644)
		w, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	gen := map[string][]byte{
		"README.md":                         readme(o),
		"sanset/README.md":                  readme(o),
		".claude-plugin/marketplace.json":   marketplaceJSON(o),
		"sanset/.claude-plugin/plugin.json": pluginJSON(o),
		"sanset/.mcp.json":                  MCPJSON(o),
		"sanset/TOOLS.md":                   toolsMD(o),
	}
	keys := make([]string, 0, len(gen))
	for k := range gen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := add(k, gen[k]); err != nil {
			return nil, err
		}
	}
	err := fs.WalkDir(files, "plugin", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(files, p)
		if err != nil {
			return err
		}
		return add(strings.TrimPrefix(p, "plugin/"), b)
	})
	if err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
