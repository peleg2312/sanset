# Merging: trains, one queue for every thread

Many threads merge to `main` at once and GitHub Actions is not used. Merging
one PR at a time with 3-4 minute checks stalled a backlog of 30 PRs for over an
hour. Now PRs go in **trains**:

    MERGE_WHO="<your thread name>" scripts/merge.sh <PR> [<PR> ...]

That queues your PRs and returns when each one is merged or set aside. Whoever
gets the lock drives the next train, with everything queued, yours or not.
Never merge with the GitHub button or a bare `gh api .../merge`, never wait for
GitHub Actions, never ask Gilad: a thread merges its own PRs on these local
checks (his standing rule, 2026-12-08).

## Fewer, bigger-but-whole PRs (Gilad, 2026-12-08)

Send **fewer PRs**: combine the related work of a round into **one PR per
thread per round** (for example all the fixes of one bug-hunt round, or one
feature with its UI, API, docs and demo), instead of one PR per small fix.
A thread with several agents collects their branches into one branch and
opens one PR. Keep unrelated areas apart only when they would block each
other. Every PR still goes through the queue; a train takes many at once.

## Trains

1. **Queue**: `merge.sh <PR>` adds a line to `/mnt/project-files/merge-queue/queue`.
2. **Lock**: one train at a time across all machines (branch `merge-lock` on
   GitHub, tip commit `held by <who>` or `free`, taken by a fast-forward push;
   stale after 25 minutes). While a train runs, queued threads wait.
3. **Combine**: every queued open PR (PR number order) is merged onto main in
   one worktree. A PR that conflicts with main or with an earlier PR of the
   train is **set aside** (marked failed at its head commit, comment on the PR
   with the files). Conflicts in generated files and add/add conflicts (both
   sides only added lines) are resolved automatically.
4. **One quick check** on the combined commit: `UI_TESTS=0 scripts/check.sh
   fast` (gofmt, `go build ./...`, vet and `go test -short` on the changed
   packages, UI typecheck). About 35 s warm: the train's worktree has a fixed
   path so the Go caches are kept.
5. **Bisect on failure**: the first PR whose addition makes the check fail is
   set aside, the rest goes in (log2(n) extra checks).
6. **Merge**: each PR is squash-merged with the GitHub API pinned to the head
   that was tested; the script checks that main ends up as exactly the tested tree.
7. **Full tier once per train** (`scripts/check.sh full`, outside the lock,
   UI tests and slow tests included). If it fails, the culprit is found and a
   revert goes through the queue.

A PR set aside stays out until its head changes: merge main into your
branch, fix, push, run `merge.sh <PR>` again.

Other commands: `merge.sh status` (lock, queue, last merges), `merge.sh train
[--all]` (drive a train now; `--all` takes every open PR, for draining a
backlog), `--dry-run` (combine and check, merge nothing), `--no-full`,
`--wait MIN` (default 60), `merge.sh unlock`, `merge.sh after <old> <new>`.

## Old notes (still true where not replaced above)

## What it does

1. **Takes the merge lock.** One thread merges at a time, across all machines.
   The lock is the branch `merge-lock` on GitHub: its tip commit says
   `held by <who>` or `free`. Taking it is a push of a child commit, which
   GitHub accepts for only one taker (a push that is not a fast-forward is
   refused). A lock older than 25 minutes is stale and can be taken.
   While waiting it prints who holds it.
2. **For each PR, in the order given:** merges the latest `main` into the PR
   branch (a merge commit, never a rebase or a force-push), in its own
   worktree (`~/.cache/sanset-merge/wt-<pid>`, one per run, removed at the
   end), so your checkout is never touched and runs never share a tree.
   - Conflicts in generated files (`*.tsbuildinfo`, `web/dist`) are dropped.
   - Conflicts where both sides only **added** lines at the same place (a new
     route, menu entry, type, import, doc line) are resolved: main's lines,
     then yours.
   - Any other conflict stops the batch and lists the files. Fix them on your
     branch (`git merge origin/main`), push, run `merge.sh` again.
3. **Quick checks on that exact merged commit:** `scripts/check.sh fast`
   (gofmt, `go build ./...`, vet and `go test -short` on changed packages, UI
   typecheck and tests when `web/` changed), plus `go test -short` on every
   package that **imports** a changed one. A changed fixture, embedded file
   or chart counts for the Go package it belongs to. PRs that touch only
   `docs/` or top-level notes skip checks.
   About 1-3 minutes.
4. **Merges:** pushes the branch and squash-merges it with the GitHub API,
   pinned to the tested commit (`sha=`), after checking that `main` did not
   move and the lock is still held. Comments on the PR what ran. Appends a line
   to `/mnt/project-files/merge-queue/log`.
5. **Frees the lock**, then runs the **full tier once for the whole batch** on
   the new `main` (`scripts/check.sh full`, ~10-15 min), outside the lock, so
   others keep merging. If it fails, it finds the first merged commit of the
   batch that fails the same way (narrowest repro: the failing Go packages, or
   the UI steps, else the full tier), opens a revert PR, merges it through the
   queue and comments on the original PR. If main already failed before the
   batch, it reverts nothing and says so. A commit is reverted only if it
   fails twice (a flaky test is not a culprit). Full tiers on one machine run
   one at a time (they share the full-scale slot); a second one waits, and
   skips its run when a later batch's full tier passed on a main that already
   holds its merges.

Other commands: `scripts/merge.sh status` (lock holder, last merges),
`scripts/merge.sh unlock` (free a lock you hold, or a stale one),
`scripts/merge.sh --dry-run <PR>` (merge main in and run the checks, no push),
`--no-full` (skip step 5: only for docs, scripts or a revert),
`--wait MIN` (lock wait, default 45).

## How to work so merges stay fast

- **Small PRs, merged often.** One area (docs/dev-areas.md), one PR, merged
  as soon as its quick checks pass. A PR of a few hundred lines merges in
  minutes; seven branches in one PR conflict with everything.
- **A batch is a list of PRs, not one big PR.** Several finished branches go
  as `merge.sh 140 141 142`: one lock, one full-tier run after.
- **Don't run the full tier before merging.** Run `scripts/check.sh fast`
  while working; the queue runs the full tier on main after the batch, once.
  Run the full-scale estate yourself only when your change needs it to be
  checked by hand (screens, timings).
- **Branch from the latest main right before you start**, and merge main into
  your branch (`git fetch origin main && git merge origin/main`) when it has
  been open more than an hour.
- **Shared files: add lines, don't move or reformat.** Additions merge by
  themselves (step 2); edits to the same lines conflict. The list of shared
  files and where new code goes is in docs/dev-areas.md.
- **Never commit generated files** (`web/*.tsbuildinfo`, `web/dist`,
  `web/node_modules` symlinks).
- **Topology `SchemaVersion`:** bump it once per PR; if main bumped it too,
  keep the higher number.
- After your merges, ask the demo thread to rebuild the live demo (project
  memory has the details).

## If something goes wrong

- *Lock held for long:* `scripts/merge.sh status`. A holder that died leaves a
  stale lock, taken automatically after 25 minutes; `unlock` frees your own.
- *"main moved under the lock":* someone merged without the queue. Tell the
  coordinator; the script retried 3 times.
- *GitHub refused the merge:* usually a PR not yet seen as mergeable; run again.
- *Quick checks fail only after merging main:* main changed something your
  branch uses. Merge main into your branch, fix, push, run again.
