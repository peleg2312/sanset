package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/brain"
	"github.com/peleg2312/sanset/internal/config"
)

// runProbeBrain is `sanset probe brain`: one read of the team brain in
// GitLab (the branch head and one archive, as the collector's sync does)
// and one initialize + tools/list on each usable MCP server. It prints the
// layout SANset found, so the site day confirms the real repository's
// layout (docs/site-day.md). Read only; tokens are never printed.
func runProbeBrain(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("probe brain", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file")
	noMCP := fs.Bool("no-mcp", false, "skip the MCP servers (GitLab only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	return probeBrain(ctx, cfg.Brain, out, !*noMCP)
}

func probeBrain(ctx context.Context, c config.Brain, out io.Writer, mcp bool) error {
	if c.Demo {
		return errors.New("brain: demo is on; nothing to probe")
	}
	if !c.On() {
		return errors.New("brain: no gitlab_url and project in the config (docs/brain.md)")
	}
	c = c.WithDefaults()
	p := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	p("brain: %s project %s ref %s", c.GitLabURL, c.Project, c.Ref)

	tok, err := os.ReadFile(c.TokenFile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		p("  token: no file %s; asking without a token", c.TokenFile)
	case err != nil:
		return fmt.Errorf("brain: token file: %w", err)
	default:
		p("  token: %s (%s header)", c.TokenFile, c.TokenHeader)
	}
	hc, err := brain.HTTPClient(c.CAFile, c.Insecure, 2*time.Minute)
	if err != nil {
		return err
	}
	g := brain.NewGitLab(c, string(tok), hc)
	t0 := time.Now()
	head, err := g.Head(ctx)
	var b *brain.Bundle
	if err == nil {
		b, err = g.Archive(ctx, head.ID, c.Plugin, c.Docs)
	}
	p("  GitLab: %v, %d calls, %d bytes", time.Since(t0).Round(time.Millisecond), g.Calls, g.Bytes)
	if err != nil {
		p("  FAIL: %v", err)
		return fmt.Errorf("probe of brain %s failed", c.Project)
	}
	b.Project, b.Ref, b.Commit = c.Project, c.Ref, head.ID
	p("  commit: %s %s (%s, %s)", head.ID, head.Title, head.AuthorName, head.CommittedAt.UTC().Format(time.RFC3339))

	l := b.Layout
	or := func(s string) string {
		if s == "" {
			return "(none)"
		}
		return s
	}
	list := func(s []string) string {
		if len(s) == 0 {
			return "(none)"
		}
		return strings.Join(s, ", ")
	}
	p("")
	p("layout")
	p("  plugin folder: %s", or(cmp.Or(l.Plugin, "(repository root)")))
	p("  plugin.json:   %s (name %s, version %s)", or(l.PluginJSON), or(b.Name), or(b.Version))
	p("  .mcp.json:     %s", or(l.MCPJSON))
	p("  hooks.json:    %s", or(l.HooksJSON))
	p("  team.json:     %s", or(l.TeamJSON))
	p("  skill folders: %s", list(l.SkillDirs))
	p("  agent folders: %s", list(l.AgentDirs))
	p("  doc folders:   %s", list(l.DocDirs))
	for _, n := range l.Notes {
		p("  note: %s", n)
	}

	kinds := map[string]int{}
	off := 0
	for _, f := range b.Files {
		kinds[f.Kind]++
		if f.Off {
			off++
		}
	}
	names := make([]string, 0, len(kinds))
	for k := range kinds {
		names = append(names, k)
	}
	sort.Strings(names)
	var counts []string
	for _, k := range names {
		counts = append(counts, fmt.Sprintf("%s %d", k, kinds[k]))
	}
	p("")
	p("files: %s; %d bytes kept, %d skipped (code, images...), skills switched off for the model: %d", list(counts), b.Bytes, b.Skipped, off)
	for _, h := range b.Hooks {
		p("  hook %s %s: %s", h.Event, cmp.Or(h.Matcher, "*"), clipLine(h.Command, 100))
	}
	if len(b.Pending) > 0 {
		p("  team.json mcp_pending: %s", strings.Join(b.Pending, ", "))
	}

	rt := brain.NewRuntime(c, version)
	rt.Set(&brain.State{Status: brain.Status{On: true}, Bundle: b})
	p("")
	p("MCP servers")
	failed := 0
	for _, v := range rt.Servers() {
		where := safeURL(v.URL)
		if v.Type == "stdio" {
			where = "(stdio, runs on a laptop)"
		}
		if !v.Use {
			p("  %-14s %-5s %s: not used: %s", v.Name, v.Type, where, v.Why)
			continue
		}
		p("  %-14s %-5s %s: usable (%d calls/min for this replica, %d at once)", v.Name, v.Type, where, v.PerMin, v.Policy.MaxConcurrent)
		if !mcp {
			continue
		}
		cl, err := rt.Client(v.Name)
		if err != nil {
			p("    FAIL: %v", err)
			failed++
			continue
		}
		t1 := time.Now()
		tools, err := cl.Tools(ctx)
		if err != nil {
			p("    FAIL: %v", err)
			failed++
			continue
		}
		var offered, hidden []string
		for _, t := range tools {
			if t.Hidden == "" {
				offered = append(offered, t.Name)
			} else {
				hidden = append(hidden, fmt.Sprintf("%s (%s)", t.Name, t.Hidden))
			}
		}
		p("    initialize + tools/list: %v", time.Since(t1).Round(time.Millisecond))
		p("    offered: %s", list(offered))
		p("    hidden:  %s", list(hidden))
	}
	if failed > 0 {
		return fmt.Errorf("probe of brain %s: %d MCP servers failed", c.Project, failed)
	}
	return nil
}

// safeURL drops the query and any user info (a token could hide there).
func safeURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "(no usable url)"
	}
	q := ""
	if u.RawQuery != "" {
		q = "?…"
	}
	return u.Scheme + "://" + u.Host + u.Path + q
}

func clipLine(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
