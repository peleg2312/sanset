# Rule tuner

Page **Tune rules** (`/tuner`), API `/api/tuner`, MCP `rule_tuning`. Code: `internal/api/tuner.go`,
config `internal/config/tuner.go`, demo `internal/demo/tuner.go`.

The tuner looks at thresholds the team keeps snoozing and proposes a new value, backtested over 30 days:
"Fired 34 times in 30 days at 80 %: 25 firings marked noise, 3 on confirmed incidents. At 87 % it fires 5 times
and still catches all 3 confirmed incidents." An admin accepts or rejects. No model is used.

## Rules it tunes

| Key | What fires | Root cause it feeds | Verdicts read |
| --- | --- | --- | --- |
| `dir_busy_bad` | PowerMax FE director busy % (`max by (array, id)`) | busy FE directors | triage `cause:director:<array>`; incidents `rc:director` |
| `slow_ms` | storage group write latency, ms | slow groups, lone slow groups on an array | triage `cause:group:<array>/<sg>`, `cause:array:<array>`; incidents `rc:group`, `rc:array`, `off:sg` |
| `txwait_warn` | switch port TxWait %, 15-minute rate | slow-drain ports | triage `cause:fabric:slow-drain`; incidents `rc:fabric:slow-drain` |

Each is the number SANset compares with the threshold (`>=`). The replay is SANset's own query, not a Grafana rule.

## Steps

1. **Replay.** `(<query>) >= <today's value>` over the last 30 days (`api.tuner.days`) at 5-minute steps, through
   the ad-hoc query slots (2 at a time, the alert drafts' limit). The comparison is in the query, so the store sends
   only samples at or over today's value. Each run of samples is one firing (the alert-draft replay,
   `replaySpans` in `metricq.go`, with no hold: SANset judges every 5-minute sample).
2. **Verdicts.** What people said, matched to firings by object and time:
   - **noise**: a triage snooze of the rule's root cause (covers the 12 hours before the snooze until its end), an
     acknowledgement whose note says it is expected (noise, expected, false alarm, known, benign, backup, ignore...),
     an incident closed out "No, not this cause".
   - **confirmed**: an incident closed out "Yes" or "Other" (the problem was real), or with a fix written. Each such
     incident is one confirmed case. A firing that matches both is confirmed.
   - Incidents come from the incident memory (docs/memory.md): records whose cause codes are the rule's, matched on
     their objects (director, array, storage group, port) from 15 minutes before to 15 minutes after.
3. **Gate.** No proposal unless the rule fired, has at least `min_verdicts` firings with a verdict (5), at least
   `min_confirmed` confirmed cases (1; without one a higher value would be a guess), and some noise. A rule with no
   confirmed case is not even replayed (it saves the store 30 days of reads).
4. **Search.** The candidates are the firings' peaks (every peak when there are 300 or fewer, else the 1 % to 99 %
   quantiles), each moved to the first step above it (1 % or 0.5 ms or 0.5 %), within the valid range (busy up to 100,
   `txwait_warn` below `txwait_bad`, `slow_ms` up to 1000). Each candidate is replayed on the same samples. A candidate
   that **misses any confirmed case caught today is never proposed**. Of the rest, the winner leaves the fewest noise
   firings (and fewer firings in all); of equal noise, the **smallest change** wins. With quantiles, the winner is then
   walked step by step from the grid value below it to the smallest value that does as well.

   Why the peaks are enough: raising a limit stops a firing only when it passes the firing's peak; between two peaks
   it can only split a firing in two. So the step above a peak is the best value of its interval, and with every peak
   on the grid the answer is exact (tested on random estates against every step, `TestTunerSearchNeverLosesAndIsMinimal`).
5. **Decide.** Accept writes the threshold through the Settings overlay (section `thresholds`, the same path as the
   Thresholds tab: validated, applied within a minute on every replica, at once on this one) and adds a line to
   Settings > History ("Thresholds: dir_busy_bad 80→87 (rule tuner: ...)"). Reject is remembered in the overlay
   section `tuner` (rule, from, value, who, when, note): the same proposal shows "Rejected" and has no Reject button;
   a different value later is proposed again. Only a proposal SANset made for the value in effect is accepted (else 409).
   Who may decide: the Settings editors rule (`api.settings.editors`, admins by default). Writes are same-origin JSON
   like every write (csrf.go).

The answer is computed in the background and kept an hour, or until a threshold, a triage mark or an incident
close-out changes. Never a source write: the replay reads VictoriaMetrics, the decision writes SANset's own overlay.

## API

- `GET /api/tuner`: `{Running, At, Days, MinVerdicts, MinConfirmed, CanEdit, Why, Rules[], Decisions[]}`; each rule has
  `Status` (proposal, rejected, never, few-verdicts, no-confirmed, no-noise, no-change, error), `Why` (one sentence),
  `Current`, `Proposed`, `Now` and `At` (fires, objects, noise, confirmed, nothing said, cases caught), `Grid` (every
  value tried, with `KeepsAll`), `Cases` (each confirmed incident, its worst value, still caught), `Firings` (newest 40).
  Starts a pass when the answer is stale.
- `POST /api/tuner/accept` and `POST /api/tuner/reject` with `{Rule, Value, From, Note}` (admins).
- MCP `rule_tuning` (`rule` optional): the same, read only, 10 firings per rule. Waits up to a minute for a pass.

## Config

```yaml
api:
  tuner:
    disabled: false
    min_verdicts: 5    # firings with a verdict before proposing
    min_confirmed: 1   # confirmed incidents a proposal is checked against
    days: 30           # history replayed (1-30)
```

## Demo

The demo plants one quiet PowerMax FE director that the nightly backup pushes to 81-87 % at 01:05 on 26 of the last
29 nights (most snoozed or acknowledged "nightly backup, expected" the next morning, two left unsaid), and three daytime
overloads at 93-96 % that were incidents closed out "Yes" with a fix. The tuner proposes 87 % (from 80 %), which keeps
all three. `slow_ms` and `txwait_warn` show "No confirmed case". `TestTunerDemoEstate` checks it, then rejects and
accepts it.

## Assumptions to check on site

- Snoozes and "expected" acknowledgements mean noise. A snooze set while someone fixes it would count as noise; write
  "working on it" (not expected) in the note, or close out the incident, which wins.
- `slow_ms` is replayed on storage groups with the ms floor only; the 2x-normal part of the rule is left out (a firing
  under 2x normal was not a root cause, so it rarely has a verdict). `dir_busy_bad` replays the director itself, also
  when no slow group was zoned to it.
- A triage snooze names the cause (`cause:director:<array>`, `cause:fabric:slow-drain`), not one director or port, so it
  covers every director of that array, or every slow-drain port, in its hours.
- No hold time is proposed: SANset's thresholds act on each 5-minute sample and have no "for" setting to write.
- Audit lines beyond the newest 400 and incidents beyond the memory's 400 records are not seen.
