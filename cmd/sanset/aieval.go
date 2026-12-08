package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/ai"
	"github.com/peleg2312/sanset/internal/aieval"
	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/config"
)

// runAIEval: sanset ai-eval. Scores the configured model (or several) on
// the scenario suite over the demo estate (docs/ai-guardrails.md). Nothing
// is read from any source; the only outbound calls go to the model gateway.
func runAIEval(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("ai-eval", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file (api.ai: the gateway)")
	models := fs.String("model", "", "model names to compare, comma-separated (default: api.ai.model); none = SANset's own answers, selftest = scripted, no gateway")
	scen := fs.String("scenarios", "", "scenario file (default: the shipped suite)")
	only := fs.String("only", "", "run only these scenario ids, comma-separated")
	jsonOut := fs.String("out", "ai-eval.json", "write the reports here as JSON (empty: do not write)")
	baseURL := fs.String("base-url", "", "gateway URL (overrides api.ai.base_url)")
	minPass := fs.Int("min-pass", 0, "exit 1 when a model passes fewer scenarios than this")
	if err := fs.Parse(args); err != nil {
		return err
	}
	suite, err := aieval.Load(*scen)
	if err != nil {
		return err
	}
	if err := suite.Only(*only); err != nil {
		return err
	}
	var gw config.AI
	if c, err := config.Load(*cfgPath); err == nil {
		gw = c.API.AI
	} else if *baseURL == "" && !onlyOffline(*models) {
		return fmt.Errorf("read %s: %w (or give -base-url, or -model none/selftest)", *cfgPath, err)
	}
	if *baseURL != "" {
		gw.BaseURL = *baseURL
	}
	names := strings.Split(*models, ",")
	if *models == "" {
		if gw.BaseURL == "" {
			return errors.New("no AI gateway in the config (api.ai.base_url): give -base-url, or -model none or selftest")
		}
		names = []string{gw.Model}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil))) // the scorecard only
	fmt.Fprintf(out, "Building the demo estate (%d VMs)…\n", suite.Estate.VMs)
	t0 := time.Now()
	env, err := aieval.NewEnv(ctx, suite.Estate)
	if err != nil {
		return err
	}
	defer env.Close()
	fmt.Fprintf(out, "Ready in %.1fs. %d scenarios.\n", time.Since(t0).Seconds(), len(suite.Scenarios))
	var reps []aieval.Report
	for _, name := range names {
		name = strings.TrimSpace(name)
		var m api.ModelClient
		label := name
		switch name {
		case "none":
			label = "none (SANset's own answers)"
		case "selftest":
			m = aieval.Selftest(suite)
		default:
			c := gw
			c.Model = name
			if c.BaseURL == "" {
				return fmt.Errorf("model %s: no gateway URL", name)
			}
			cl, err := ai.New(c)
			if err != nil {
				return err
			}
			m = cl
			if name == "" {
				label = cl.Name()
			}
		}
		fmt.Fprintf(out, "\n%s:\n", label)
		rep := aieval.Run(ctx, env, env.Handler(m), label, suite, func(r aieval.Result) {
			mark := "ok  "
			if !r.Pass {
				mark = "FAIL"
			}
			fmt.Fprintf(out, "  %s %-30s %6d ms\n", mark, r.ID, r.Ms)
		})
		reps = append(reps, rep)
	}
	fmt.Fprintln(out)
	aieval.Scorecard(out, reps)
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(map[string]any{"Reports": reps}, "", "  ")
		if err := os.WriteFile(*jsonOut, b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(out, "\nWrote %s\n", *jsonOut)
	}
	for _, r := range reps {
		if r.Summary.Pass < *minPass {
			return fmt.Errorf("%s passed %d of %d scenarios, fewer than -min-pass %d", r.Model, r.Summary.Pass, r.Summary.Total, *minPass)
		}
	}
	return ctx.Err()
}

func onlyOffline(models string) bool {
	if models == "" {
		return false
	}
	for _, m := range strings.Split(models, ",") {
		if m = strings.TrimSpace(m); m != "none" && m != "selftest" {
			return false
		}
	}
	return true
}
