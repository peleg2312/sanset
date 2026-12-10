package mds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sources"
)

// A slow switch (one whose joined NX-API call timed out) still gives data
// every cycle. The hourly inventory is read in a "round": the counters go
// first in a call of their own (the 5-minute metric must never wait for
// FLOGI or zones), then the inventory commands one by one, as many as the
// cycle deadline has room for. The commands left are read in the next
// cycles (the round resumes where it stopped, like the PowerMax inventory
// per array). The last good inventory, optics and health are kept and
// re-sent meanwhile. One call at a time: never more than one NX-API session
// from SANset per switch.

// slowRound is an inventory read that is not finished.
type slowRound struct {
	cmds        []string          // the commands of the round, in order
	pending     []string          // not asked yet
	got         map[string]Output // answers so far
	joinedTried bool
	started     time.Time
}

// slowNote is what the Sources page says of a switch that answers slowly
// while its counters arrive: working in part, not failing.
const slowNote = "slow switch: inventory read over several cycles"

// fits: whether cmd can be asked now without running past the cycle
// deadline. A command that took a while last time needs 1.5 times that
// much room, one never asked or one that timed out the answer wait; both
// at most half of the cycle deadline, so every cycle makes some progress.
func (col *Collector) fits(ctx context.Context, cmd string) bool {
	dl, ok := ctx.Deadline()
	if !ok {
		return true
	}
	need := col.cmdDur[cmd] * 3 / 2
	if need == 0 {
		need = answerWait(col.c.src)
	}
	if half := col.c.src.Deadline() / 2; half > 0 && need > half {
		need = half
	}
	return time.Until(dl) >= need
}

// askOne is showOne that remembers how long the command took.
func (col *Collector) askOne(ctx context.Context, cmd string) Output {
	t0 := time.Now()
	o := col.showOne(ctx, cmd)
	if col.cmdDur == nil {
		col.cmdDur = map[string]time.Duration{}
	}
	d := time.Since(t0)
	if o.Err != nil && (isTimeout(o.Err) || ctx.Err() != nil) {
		d = answerWait(col.c.src)
	}
	col.cmdDur[cmd] = d
	return o
}

// readInventoryRound reads the counters (cmds[:nc]) and then as much of the
// inventory round as fits. partial is true when commands are left for the
// next cycles: outs then holds the counters only.
func (col *Collector) readInventoryRound(ctx context.Context, cmds []string, nc int) (outs []Output, partial bool, err error) {
	outs, err = col.showSplit(ctx, cmds[:nc], nc)
	if err == nil && len(outs) < nc {
		return outs, false, nil // the caller reports the short answer
	}
	if err != nil {
		return nil, false, err
	}
	rd := col.round
	if rd == nil {
		rd = &slowRound{cmds: append([]string(nil), cmds[nc:]...), got: map[string]Output{}, started: time.Now()}
		rd.pending = append(rd.pending, rd.cmds...)
		col.round = rd
	}
	if !rd.joinedTried && !col.c.Slow() && len(rd.pending) > 1 {
		rd.joinedTried = true
		o, jerr := col.c.Show(ctx, rd.pending...)
		switch {
		case jerr != nil && nc == 0 && (ctx.Err() != nil || !slowTimeout(jerr)) && !errors.Is(jerr, errTooLarge) && !errors.Is(jerr, errOutputCount):
			col.round = nil
			return nil, false, jerr // no counters and no inventory: the cycle failed
		case jerr == nil && len(o) == len(rd.pending):
			for _, x := range o {
				rd.got[x.Cmd] = x
			}
			rd.pending = nil
		case jerr != nil && unreachable(jerr):
			// The counters came; the switch then refused or dropped the
			// inventory call (busy, login held): counters only, the
			// inventory is asked again in invRetry.
			col.round = nil
			if nc == 0 {
				return nil, false, jerr // nothing was read: the whole cycle failed
			}
			col.invErr = cmdFLOGI + ": " + Why(jerr)
			return outs, true, nil
		case jerr != nil && !errors.Is(jerr, errTooLarge) && !errors.Is(jerr, errOutputCount):
			slog.Info("joined inventory call failed, asking one by one", "switch", col.c.src.Name, "err", jerr)
		}
	}
	askedNow := false // the first command of a cycle always runs: some progress every cycle
	for len(rd.pending) > 0 && ctx.Err() == nil {
		cmd := rd.pending[0]
		if askedNow && !col.fits(ctx, cmd) {
			break
		}
		rd.pending = rd.pending[1:]
		rd.got[cmd] = col.askOne(ctx, cmd)
		askedNow = true
	}
	if len(rd.pending) > 0 {
		slog.Info("slow switch: inventory continues in the next cycle", "switch", col.c.src.Name,
			"read", len(rd.cmds)-len(rd.pending), "of", len(rd.cmds), "next", rd.pending[0])
		return outs, true, nil
	}
	for _, c := range rd.cmds {
		x := rd.got[c]
		outs = append(outs, x)
		if x.Err != nil && c != cmdAliases && c != cmdIVR && c != cmdPortChannel && c != cmdTopology {
			sourcesProblem(col, x.Err)
		}
	}
	col.round = nil
	return outs, false, nil
}

// roundText: how far the inventory round is, for the Sources page.
func (col *Collector) roundText() string {
	if col.round == nil {
		return slowNote
	}
	return fmt.Sprintf("%s (%d of %d commands read)", slowNote, len(col.round.cmds)-len(col.round.pending), len(col.round.cmds))
}

// slowTimeout: a failure that is only the slow switch (an answer or the
// cycle deadline ran out), not a broken one.
func slowTimeout(err error) bool {
	return err != nil && (isTimeout(err) || errors.Is(err, context.DeadlineExceeded)) && !errors.Is(err, httpx.ErrNotReadOnly)
}

// ---------------------------------------------------------------- dead switch

// A switch that cannot be reached at all (connect timeout, no route,
// refused, DNS) is environment, not a slow answer: it stays failing, with
// the checks in its hint. It costs one short connect try (10 s) the first
// time, then its cycles are skipped for 1, 2, 4, then 6 cycles (30 min at
// the 5-minute interval) while it stays dead, so a dead switch costs no
// calls and never delays the others (each source has its own cycle).
func deadKind(err error) bool {
	switch reasonOf(err) {
	case "connect_timeout", "unreachable", "refused", "dns":
		return true
	}
	return false
}

// noteDead records a dead-switch failure; noteAlive clears it.
func (col *Collector) noteDead(now time.Time, err error) {
	col.deadN++
	skip := min(1<<(col.deadN-1), 6)
	iv := col.c.src.Interval.Duration
	if iv <= 0 {
		iv = 5 * time.Minute
	}
	col.deadUntil, col.deadErr = now.Add(time.Duration(skip)*iv+iv/2), err
}

func (col *Collector) noteAlive() { col.deadN, col.deadUntil, col.deadErr = 0, time.Time{}, nil }

func sourcesProblem(col *Collector, err error) {
	sources.Problem(config.TypeMDS, col.c.src.Name, "command_rejected", err.Error())
}
