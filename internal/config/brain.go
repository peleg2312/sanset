package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Brain connects SANset to the storage team's Claude Code brain: the team
// repository in the site's GitLab (paas-brain-<team> plugin, knowledge/,
// rules/). The active collector pulls it (read only, one call per check,
// one archive download per new commit); the api replicas get it from the
// collector and give Ask SANset the brain's skills, notes and read-only MCP
// tools (docs/brain.md). Empty gitlab_url: off.
type Brain struct {
	GitLabURL string `yaml:"gitlab_url" json:"gitlab_url"` // https://gitlab.corp.local
	Project   string `yaml:"project" json:"project"`       // group/name (or the numeric id), e.g. storage/brain-san
	Ref       string `yaml:"ref,omitempty" json:"ref"`     // branch or tag; default main
	// Plugin is the plugin folder in the repository; empty = the folder with
	// .claude-plugin/plugin.json (paas-brain-<team>; brain/claude in the seed repo).
	Plugin string `yaml:"plugin,omitempty" json:"plugin"`
	// Docs limits the notes and docs SANset keeps to these folders, e.g.
	// [knowledge, rules]; empty = every Markdown file outside skills/agents.
	Docs []string `yaml:"docs,omitempty" json:"docs"`
	// TokenFile holds a read-only GitLab token (project access token, Reporter,
	// read_api + read_repository). The Settings screen writes it into the
	// <release>-brain Secret mounted here; it is never in the overlay.
	TokenFile   string   `yaml:"token_file,omitempty" json:"-"`
	TokenHeader string   `yaml:"token_header,omitempty" json:"token_header"` // private-token (default) | bearer
	CAFile      string   `yaml:"ca_file,omitempty" json:"ca_file"`           // the site CA, for GitLab and the brain's MCP servers
	Insecure    bool     `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify"`
	Every       Duration `yaml:"every,omitempty" json:"every"` // how often to ask GitLab for a new commit; default 15m, at least 5m
	// Ask: Ask SANset may use the brain (skills, notes, MCP servers). Default on.
	Ask *bool `yaml:"ask,omitempty" json:"ask"`
	// Servers tune or switch off the brain's MCP servers by name. A server
	// in the brain and not listed here is used with the defaults.
	Servers []BrainServer `yaml:"servers,omitempty" json:"servers"`
	// Live maps what SANset shows (a storage group, an array port, a switch
	// port) to a brain server tool that reads it live, for the "Check live"
	// buttons. Empty: the defaults for the brain's own servers (powermax
	// get_storage_group / get_port, mds show_interface_for).
	Live []BrainLive `yaml:"live,omitempty" json:"live"`
	// Demo serves a built-in sample team brain (browser demo, sanset-demo).
	Demo bool `yaml:"demo,omitempty" json:"-"`
}

// BrainServer is SANset's policy for one MCP server named in the brain's
// .mcp.json. Calls go to live systems (Unisphere, switches), so each server
// gets its own small budget, on top of its tools being read only.
type BrainServer struct {
	Name           string   `yaml:"name" json:"name"`
	Disabled       bool     `yaml:"disabled,omitempty" json:"disabled"`
	CallsPerMinute int      `yaml:"calls_per_minute,omitempty" json:"calls_per_minute"` // whole SANset (split over the api replicas); default 30
	MaxConcurrent  int      `yaml:"max_concurrent,omitempty" json:"max_concurrent"`     // per api replica; default 2
	Deny           []string `yaml:"deny,omitempty" json:"deny"`                         // tool names to hide; * matches any run of characters
}

// BrainLive is one "Check live" mapping. Args values may hold {name},
// {array}, {director}, {port}, {switch}, {interface}, {wwpn}.
type BrainLive struct {
	On     string            `yaml:"on" json:"on"` // sg, array_port, switch_port, wwpn
	Server string            `yaml:"server" json:"server"`
	Tool   string            `yaml:"tool" json:"tool"`
	Args   map[string]string `yaml:"args" json:"args"`
}

// DefaultBrainLive fits the brain's own servers (storage-mcp-servers).
var DefaultBrainLive = []BrainLive{
	{On: "sg", Server: "powermax", Tool: "get_storage_group", Args: map[string]string{"storage_group": "{name}", "array_id": "{array}", "include_volumes": "false"}},
	{On: "array_port", Server: "powermax", Tool: "get_port", Args: map[string]string{"director": "{director}", "port": "{port}", "array_id": "{array}"}},
	{On: "switch_port", Server: "mds", Tool: "show_interface_for", Args: map[string]string{"interface": "{interface}", "switch": "{switch}"}},
	{On: "wwpn", Server: "powermax", Tool: "find_wwpn", Args: map[string]string{"wwpn": "{wwpn}"}},
}

// LiveFor returns the live mappings for a kind (config first, else defaults).
func (b Brain) LiveFor(on string) []BrainLive {
	src := b.Live
	if len(src) == 0 {
		src = DefaultBrainLive
	}
	var out []BrainLive
	for _, l := range src {
		if l.On == on {
			out = append(out, l)
		}
	}
	return out
}

// Brain defaults.
const (
	BrainTokenFile     = "/etc/sanset/brain/gitlab-token"
	BrainEveryDefault  = 15 * time.Minute
	BrainEveryMin      = 5 * time.Minute
	BrainCallsPerMin   = 30
	BrainMaxConcurrent = 2
)

// On says whether a brain repository is set.
func (b Brain) On() bool { return b.Demo || (b.GitLabURL != "" && b.Project != "") }

// UseInAsk says whether Ask SANset may use the brain.
func (b Brain) UseInAsk() bool { return b.On() && (b.Ask == nil || *b.Ask) }

// WithDefaults fills the empty fields.
func (b Brain) WithDefaults() Brain {
	if b.Ref == "" {
		b.Ref = "main"
	}
	if b.TokenFile == "" {
		b.TokenFile = BrainTokenFile
	}
	if b.TokenHeader == "" {
		b.TokenHeader = "private-token"
	}
	if b.Every.Duration == 0 {
		b.Every.Duration = BrainEveryDefault
	}
	b.GitLabURL = strings.TrimRight(b.GitLabURL, "/")
	b.Project = strings.Trim(b.Project, "/")
	return b
}

// Server is the policy for the named server (defaults filled in).
func (b Brain) Server(name string) BrainServer {
	s := BrainServer{Name: name}
	for _, x := range b.Servers {
		if x.Name == name {
			s = x
		}
	}
	if s.CallsPerMinute <= 0 {
		s.CallsPerMinute = BrainCallsPerMin
	}
	if s.MaxConcurrent <= 0 {
		s.MaxConcurrent = BrainMaxConcurrent
	}
	return s
}

var reProject = regexp.MustCompile(`^([0-9]+|[A-Za-z0-9_.\-]+(/[A-Za-z0-9_.\-]+)+)$`)
var reRef = regexp.MustCompile(`^[A-Za-z0-9_.\-/]+$`)

// Validate checks a brain section.
func (b Brain) Validate() error {
	if b.GitLabURL == "" && b.Project == "" {
		return nil
	}
	var errs []error
	u, err := url.Parse(b.GitLabURL)
	switch {
	case b.GitLabURL == "":
		errs = append(errs, errors.New("brain: gitlab_url is required with project"))
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "":
		errs = append(errs, fmt.Errorf("brain: gitlab_url %q must be the GitLab base URL, like https://gitlab.corp.local", b.GitLabURL))
	}
	if p := strings.Trim(b.Project, "/"); !reProject.MatchString(p) {
		errs = append(errs, fmt.Errorf("brain: project %q must be group/name (as in the GitLab URL) or the project's number", b.Project))
	}
	if b.Ref != "" && (!reRef.MatchString(b.Ref) || strings.Contains(b.Ref, "..")) {
		errs = append(errs, fmt.Errorf("brain: ref %q is not a branch or tag name", b.Ref))
	}
	if p := b.Plugin; p != "" && (strings.Contains(p, `\`) || strings.Contains(p, "..") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, ".")) {
		errs = append(errs, fmt.Errorf("brain: plugin %q must be a folder in the repository, like paas-brain-san", p))
	}
	if h := b.TokenHeader; h != "" && h != "private-token" && h != "bearer" {
		errs = append(errs, fmt.Errorf("brain: token_header %q must be private-token or bearer", h))
	}
	if d := b.Every.Duration; d != 0 && d < BrainEveryMin {
		errs = append(errs, fmt.Errorf("brain: every %v is too often; at least %v", d, BrainEveryMin))
	}
	for _, d := range b.Docs {
		if strings.Contains(d, "..") || strings.HasPrefix(d, "/") {
			errs = append(errs, fmt.Errorf("brain: docs folder %q must be a folder in the repository", d))
		}
	}
	for _, l := range b.Live {
		if l.On == "" || l.Server == "" || l.Tool == "" {
			errs = append(errs, errors.New("brain: each live entry needs on, server and tool"))
		}
	}
	seen := map[string]bool{}
	for _, s := range b.Servers {
		switch {
		case s.Name == "":
			errs = append(errs, errors.New("brain: a server needs a name"))
		case seen[s.Name]:
			errs = append(errs, fmt.Errorf("brain: server %q is listed twice", s.Name))
		case s.CallsPerMinute < 0 || s.CallsPerMinute > 120:
			errs = append(errs, fmt.Errorf("brain: server %q calls_per_minute must be 0-120 (the live-read cap, docs/source-load.md)", s.Name))
		case s.MaxConcurrent < 0 || s.MaxConcurrent > 4:
			errs = append(errs, fmt.Errorf("brain: server %q max_concurrent must be 0-4", s.Name))
		}
		seen[s.Name] = true
	}
	return errors.Join(errs...)
}
