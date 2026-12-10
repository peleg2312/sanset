package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/brain"
)

// The brain as tools for the model. Five meta tools instead of every tool
// of every brain server: the prompt stays small, and the model lists a
// server's tools only when it needs that server.
var brainToolList = []Tool{
	{
		Name: "brain_skill", Title: "Read a team skill",
		Description: "Read one of the storage team's skills (step-by-step playbook) from the brain by name, with the names of its reference files. Read the skill before following it.",
		Schema:      obj(map[string]any{"name": pStr("skill name, as listed in the system prompt")}, "name"),
		run: func(ctx context.Context, s *Server, a args) (any, error) {
			b := s.brainBundle()
			if b == nil {
				return nil, toolErr{"the brain is not synced"}
			}
			f := b.Skill(a.str("name"))
			if f == nil {
				return nil, toolErr{fmt.Sprintf("no skill %q in the brain; brain_search finds skills by topic", a.str("name"))}
			}
			var refs []string
			for _, x := range b.Files {
				if x.Kind == "skill-file" && x.Name == f.Name {
					refs = append(refs, x.Path)
				}
			}
			out := "Skill " + f.Name + " (" + f.Path + ")\n\n" + brain.Body(f.Text)
			if len(refs) > 0 {
				out += "\n\nReference files (brain_read): " + strings.Join(refs, ", ")
			}
			return textAnswer(out), nil
		},
	},
	{
		Name: "brain_search", Title: "Search the team's notes",
		Description: "Search the storage team's brain: notes, runbooks, past incidents, what the brain learned, rules, skills and agents. Returns paths and the best matching line; read one with brain_read.",
		Schema: obj(map[string]any{"query": pStr("words to find, e.g. 'slow drain esx-r07' or 'LUN removal'"),
			"kind":  pEnum("only this kind (default all)", "knowledge", "rules", "skill", "agent"),
			"limit": pInt("results, default 8, at most 20")}, "query"),
		run: func(ctx context.Context, s *Server, a args) (any, error) {
			rt := s.brainRuntime()
			if rt == nil || rt.Bundle() == nil {
				return nil, toolErr{"the brain is not synced"}
			}
			var kinds []string
			if k := a.str("kind"); k != "" {
				kinds = []string{k}
			}
			hits := rt.Search(a.str("query"), kinds, a.num("limit", 8, 20))
			if hits == nil {
				hits = []brain.Hit{}
			}
			return map[string]any{"Hits": hits, "Note": "Cite the path when you use a note."}, nil
		},
	},
	{
		Name: "brain_read", Title: "Read a brain file",
		Description: "Read one file of the storage team's brain by path (a note, runbook, incident, rule, agent or skill reference), as brain_search or brain_skill named it.",
		Schema:      obj(map[string]any{"path": pStr("the file's path in the repository"), "offset": pInt("start at this byte, for long files")}, "path"),
		run: func(ctx context.Context, s *Server, a args) (any, error) {
			b := s.brainBundle()
			if b == nil {
				return nil, toolErr{"the brain is not synced"}
			}
			f := b.File(a.str("path"))
			if f == nil {
				return nil, toolErr{fmt.Sprintf("no file %q in the brain; use a path brain_search gave", a.str("path"))}
			}
			text := f.Text
			if off := a.num("offset", 0, len(text)); off > 0 {
				text = text[off:]
			}
			if len(text) > 40<<10 {
				text = text[:40<<10] + fmt.Sprintf("\n…[more: brain_read with offset %d]", a.num("offset", 0, len(f.Text))+40<<10)
			}
			return textAnswer(f.Path + "\n\n" + text), nil
		},
	},
	{
		Name: "brain_tools", Title: "List a brain server's tools",
		Description: "List the read-only tools of one of the brain's MCP servers (powermax, mds, docs-search...), with their arguments. Tools that change anything are never offered.",
		Schema:      obj(map[string]any{"server": pStr("server name, as listed in the system prompt")}, "server"),
		run: func(ctx context.Context, s *Server, a args) (any, error) {
			rt := s.brainRuntime()
			if rt == nil {
				return nil, toolErr{"the brain is off"}
			}
			c, err := rt.Client(a.str("server"))
			if err != nil {
				return nil, toolErr{err.Error()}
			}
			tools, err := c.Tools(ctx)
			if err != nil {
				return nil, toolErr{err.Error()}
			}
			type tv struct {
				Name, Description string
				Arguments         json.RawMessage `json:",omitempty"`
			}
			out := []tv{}
			hidden := 0
			for _, t := range tools {
				if t.Hidden != "" {
					hidden++
					continue
				}
				out = append(out, tv{t.Name, clipText(t.Description, 300), t.InputSchema})
			}
			return map[string]any{"Server": c.Name, "Tools": out, "Hidden": hidden, "BudgetPerMinute": c.PerMinute()}, nil
		},
	},
	{
		Name: "brain_call", Title: "Call a brain server's tool",
		Description: "Call one read-only tool of one of the brain's MCP servers. It reads a live system now, so call it only to confirm or add what SANset's own tools cannot show, a few times per question.",
		Schema: obj(map[string]any{"server": pStr("server name"), "tool": pStr("tool name from brain_tools"),
			"arguments": map[string]any{"type": "object", "description": "the tool's arguments"}}, "server", "tool"),
		run: func(ctx context.Context, s *Server, a args) (any, error) {
			rt := s.brainRuntime()
			if rt == nil {
				return nil, toolErr{"the brain is off"}
			}
			c, err := rt.Client(a.str("server"))
			if err != nil {
				return nil, toolErr{err.Error()}
			}
			cargs, _ := a["arguments"].(map[string]any)
			t0 := time.Now()
			text, isErr, err := c.Call(ctx, a.str("tool"), cargs)
			countCall("brain-"+c.Name, a.str("tool"), err != nil || isErr)
			if err != nil {
				return nil, toolErr{err.Error()}
			}
			head := fmt.Sprintf("From brain server %s, tool %s, read live at %s (%d ms):\n", c.Name, a.str("tool"), time.Now().UTC().Format("15:04:05Z"), time.Since(t0).Milliseconds())
			if isErr {
				return nil, toolErr{head + text}
			}
			return textAnswer(head + text), nil
		},
	},
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (s *Server) brainBundle() *brain.Bundle {
	if rt := s.brainRuntime(); rt != nil {
		return rt.Bundle()
	}
	return nil
}

// brainReady says whether Ask may use the brain now.
func (s *Server) brainReady() bool {
	rt := s.brainRuntime()
	return rt != nil && rt.Ready()
}

// aiTools are the tools the model gets: SANset's own, plus the brain's
// when it is synced and Ask may use it.
func (s *Server) aiTools() []Tool {
	if !s.brainReady() {
		return toolList
	}
	out := make([]Tool, 0, len(toolList)+len(brainToolList))
	out = append(out, toolList...)
	if len(s.brainRuntime().UsableServers()) > 0 {
		return append(out, brainToolList...)
	}
	return append(out, brainToolList[:3]...) // notes and skills only
}

// brainPrompt is the system prompt's part about the brain ("" = none).
func (s *Server) brainPrompt() string {
	if !s.brainReady() {
		return ""
	}
	return s.brainRuntime().Prompt()
}

// runAITool runs one of aiTools.
func (s *Server) runAITool(ctx context.Context, name string, raw map[string]any) (string, bool, error) {
	if !strings.HasPrefix(name, "brain_") {
		return s.RunTool(ctx, name, raw)
	}
	if !s.brainReady() {
		return "the brain is not connected", true, nil
	}
	for _, t := range brainToolList {
		if t.Name != name {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		v, err := t.run(ctx, s, args(raw))
		var te toolErr
		if errors.As(err, &te) {
			return te.msg, true, nil
		}
		if err != nil {
			return "", true, err
		}
		var b []byte
		if txt, ok := v.(textAnswer); ok {
			b = []byte(txt)
		} else if b, err = json.Marshal(v); err != nil {
			return "", true, err
		}
		if len(b) > maxToolBytes {
			b = append(cutBytes(b, maxToolBytes), []byte("\n…[cut at 48 KB]")...)
		}
		return string(b), false, nil
	}
	return "unknown tool " + name, true, nil
}

// brainPlain answers from the team's notes without a model: the best
// matching notes, runbooks and incidents, with the line that matched.
func (s *Server) brainPlain(ctx context.Context, q string, out *askResp) string {
	t0 := time.Now()
	hits := s.brainRuntime().Search(q, nil, 5)
	out.Steps = append(out.Steps, Step{Tool: "brain_search", Args: map[string]any{"query": q}, Ms: time.Since(t0).Milliseconds()})
	if len(hits) == 0 {
		return "The team's brain has no note that matches. Try other words, or ask about a VM, host, LUN or switch."
	}
	var b strings.Builder
	b.WriteString("From the team's brain (" + s.brainBundle().Project + "):\n")
	for _, h := range hits {
		fmt.Fprintf(&b, "\n- **%s** (`%s`): %s", h.Title, h.Path, h.Snippet)
	}
	return b.String()
}
