// Command sanset is the single SANset binary: collector | api | probe.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

const usage = `sanset %s: offline SAN path and latency explorer

Usage:
  sanset probe     -config FILE [-source NAME] [-format text|markdown|json]
  sanset collector -config FILE   (build step 2)
  sanset api       -config FILE   (build step 3)
  sanset version
`

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "probe":
		err = runProbe(ctx, os.Args[2:], os.Stdout)
	case "collector", "api":
		err = fmt.Errorf("%s mode is not built yet (see build order in CLAUDE.md)", os.Args[1])
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("sanset failed", "mode", os.Args[1], "err", err)
		os.Exit(1)
	}
}

type prober interface {
	Probe(ctx context.Context, now time.Time) *probe.Report
}

func runProbe(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/sanset/config.yaml", "config file")
	only := fs.String("source", "", "probe only this source name")
	format := fs.String("format", "text", "text | markdown | json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}

	// One goroutine per source: sources are independent systems, and each
	// one's own budget limits the load on it.
	var (
		mu      sync.Mutex
		reports []*probe.Report
		wg      sync.WaitGroup
	)
	for _, src := range cfg.Sources {
		if *only != "" && src.Name != *only {
			continue
		}
		var p prober
		var perr error
		switch src.Type {
		case config.TypeAria:
			p, perr = aria.New(src, nil)
		case config.TypeUnisphere:
			p, perr = unisphere.New(src, nil)
		}
		if perr != nil {
			reports = append(reports, &probe.Report{Source: src.Type, Instance: src.Name, Err: perr.Error()})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slog.Info("probing", "source", src.Type, "instance", src.Name)
			r := p.Probe(ctx, time.Now())
			mu.Lock()
			reports = append(reports, r)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(reports) == 0 {
		return errors.New("no sources matched")
	}

	switch *format {
	case "json":
		if err := probe.WriteJSON(out, reports); err != nil {
			return err
		}
	case "markdown":
		probe.WriteMarkdown(out, reports)
	default:
		probe.WriteText(out, reports)
	}
	for _, r := range reports {
		if r.Err != "" {
			return fmt.Errorf("probe of %s failed", r.Instance)
		}
	}
	return nil
}
