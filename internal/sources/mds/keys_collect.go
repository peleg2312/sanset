package mds

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
)

// textPrefFor: how long a switch whose JSON for a command parsed to nothing
// is asked for the printed form first (the JSON is tried again after that).
const textPrefFor = 24 * time.Hour

// textPrefCmds are the inventory commands with a printed-text reader.
var textPrefCmds = map[string]bool{cmdFLOGI: true, cmdZoneset: true, cmdAliases: true, cmdPortChannel: true, cmdTopology: true}

func (col *Collector) markText(cmd string, now time.Time) {
	if col.textPref == nil {
		col.textPref = map[string]time.Time{}
	}
	col.textPref[cmd] = now
	if col.textRead == nil {
		col.textRead = map[string]bool{}
	}
	col.textRead[cmd] = true
}

// splitTextPref takes the commands this switch is read as text out of cmds.
func (col *Collector) splitTextPref(cmds []string, now time.Time) (rest, text []string) {
	for _, c := range cmds {
		if t, ok := col.textPref[c]; ok && textPrefCmds[c] && now.Sub(t) < textPrefFor {
			text = append(text, c)
			continue
		}
		rest = append(rest, c)
	}
	return rest, text
}

// textOutput reads cmd as printed text, as an Output (Err set when it fails).
func (col *Collector) textOutput(ctx context.Context, cmd string) Output {
	t, err := col.c.ShowText(ctx, cmd)
	switch {
	case err != nil:
		return Output{Cmd: cmd, Err: err}
	case len(t) != 1:
		return Output{Cmd: cmd, Err: fmt.Errorf("mds: %q as text: %d outputs", cmd, len(t))}
	case t[0].Err != nil:
		return Output{Cmd: cmd, Err: t[0].Err}
	}
	return Output{Cmd: cmd, Body: t[0].Body, At: t[0].At}
}

// textIfEmpty: the JSON answer of cmd had table rows but the parser read none
// from it (another release's keys): ask the printed form once and, when that
// reads, remember it for this switch (JSON is tried again a day later). When
// neither reads, the problem lists the keys the JSON had.
func (col *Collector) textIfEmpty(ctx context.Context, cmd string, body any, now time.Time, count func(txt string) int) (string, bool) {
	if _, isText := body.(string); isText || !hasRows(body) {
		return "", false
	}
	name := col.c.src.Name
	if o := col.textOutput(ctx, cmd); o.Err == nil {
		if txt, _ := o.Body.(string); count(txt) > 0 {
			slog.Info("JSON gave no rows, read as printed text (JSON tried again in a day)", "switch", name, "cmd", cmd)
			col.markText(cmd, now)
			return txt, true
		}
	}
	sources.Problem(config.TypeMDS, name, "keys_unread",
		fmt.Sprintf("%s: the answer has rows but none could be read, JSON or text (keys seen: %s)", cmd, strings.Join(KeysSeen(15, body), ", ")))
	return "", false
}
