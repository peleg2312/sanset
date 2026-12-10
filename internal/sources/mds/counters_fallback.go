package mds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

const cmdIfBrief = "show interface brief"

// portsFallback runs when the counter answers gave no port: first the same
// commands as printed text (cli_show_ascii), then "show interface brief"
// (JSON, then text) for at least the port list, state and speed. It returns
// the ports found and a note for the Sources page ("" when counters came).
// Bodies already read are only described (ShapeOf), never re-asked.
func (col *Collector) portsFallback(ctx context.Context, cmds []string, bodies []any) (map[string]*Iface, string) {
	name := col.c.src.Name
	seen := make([]string, 0, len(bodies))
	for _, b := range bodies {
		seen = append(seen, ShapeOf(b))
	}
	// 1. the counter commands as printed text, once per cycle
	var texts []any
	for _, c := range cmds {
		o, err := col.c.ShowText(ctx, c)
		if err != nil || len(o) != 1 || o[0].Err != nil {
			continue
		}
		if t, _ := o[0].Body.(string); strings.TrimSpace(t) != "" {
			texts = append(texts, t)
		} else if o[0].Body != nil {
			seen = append(seen, "text-ask "+ShapeOf(o[0].Body))
		}
	}
	if ifs := ParseInterfaces(texts...); len(ifs) > 0 {
		slog.Warn("mds: JSON counters gave no port, read the printed text", "switch", name, "ports", len(ifs), "json", strings.Join(seen, " | "))
		return ifs, ""
	}
	for _, t := range texts {
		seen = append(seen, ShapeOf(t))
	}
	// 2. show interface brief: ports and state, no counters
	var brief []any
	if o, err := col.c.Show(ctx, cmdIfBrief); err == nil && len(o) == 1 && o[0].Err == nil {
		brief = append(brief, o[0].Body)
		seen = append(seen, "brief "+ShapeOf(o[0].Body))
	} else if err == nil && len(o) == 1 && !errors.Is(o[0].Err, errNoJSON) {
		seen = append(seen, "brief json refused")
	}
	ifs := ParseInterfaces(brief...)
	if len(ifs) == 0 {
		if o, err := col.c.ShowText(ctx, cmdIfBrief); err == nil && len(o) == 1 && o[0].Err == nil {
			ifs = ParseInterfaces(o[0].Body)
		}
	}
	if len(ifs) > 0 {
		note := "port counters unreadable on this release, ports read from show interface brief (no counters)"
		slog.Warn("mds: no counters read, ports taken from show interface brief", "switch", name, "ports", len(ifs), "json", strings.Join(seen, " | "))
		return ifs, note
	}
	return nil, fmt.Sprintf("counters answered but no port read: check the show interface keys on this release (also tried text and show interface brief); keys seen: %s", strings.Join(seen, " | "))
}
