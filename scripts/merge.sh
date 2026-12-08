#!/usr/bin/env bash
# Merge queue for parallel threads (docs/merging.md).
#
#   scripts/merge.sh 140                 # merge one PR
#   scripts/merge.sh 140 141 142         # a batch, in this order
#   scripts/merge.sh status              # who holds the merge lock, recent merges
#   scripts/merge.sh unlock              # free the lock if you hold it (or it is stale)
#   scripts/merge.sh after <old> <new>   # full tier on main for merges old..new, revert the culprit
#
# For each PR, holding one repo-wide lock (branch merge-lock on origin):
#   merge the latest main into the PR branch (a merge, never a rebase), run the
#   quick checks on the result (scripts/check.sh fast or the same steps inline,
#   plus go test -short on every package that imports a changed one), push the
#   branch, squash-merge it with the GitHub API pinned to the tested commit.
# Then the lock is freed and, once per batch, the full tier (scripts/check.sh
# full) runs on the new main outside the lock. If it fails, the culprit PR is
# found and a revert PR goes through this same queue.
#
# Options (before the PR numbers):
#   --no-full     skip the full tier after the batch (tell the thread why)
#   --dry-run     everything up to the push; no push, no merge, lock not taken
#   --wait MIN    how long to wait for the lock (default 45)
# Env: MERGE_WHO (your thread's name, shown to others waiting), REPO (owner/name).
# GitHub Actions is never used or waited for.
set -uo pipefail
# Works from any checkout of the repo, even one whose branch predates this
# script (run a copy: git show origin/main:scripts/merge.sh > ~/merge.sh).
ROOT=$(git rev-parse --show-toplevel 2>/dev/null) || ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT" || exit 1
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=${REPO:-peleg2312/sanset}
LOCK_REF=refs/heads/merge-lock
LOCK_TTL=${LOCK_TTL:-1500} # seconds: a lock older than this is stale and can be taken
EMPTY_TREE=4b825dc642cb6eb9a060e54bf8d69288fbee4904
WHO=${MERGE_WHO:-$(hostname)}
WHO="$WHO pid $$"
SHARED=/mnt/project-files/merge-queue
CACHE=$HOME/.cache/sanset-merge
# Each run gets its own worktree, removed at exit: the full tier (outside the
# lock, 10-15 min) and --dry-run (no lock) used to share one worktree with the
# lock holder, so one run checked out another commit under the other's tests
# (a false "main was already failing", or quick checks on the wrong tree).
WT=${MERGE_WORKTREE:-$CACHE/wt-$$}
WT_OWNED=0
FULL=1 DRY=0 WAIT_MIN=45
LOCK_SHA=""

export GIT_AUTHOR_NAME=${GIT_AUTHOR_NAME:-$(git config user.name || echo merge-queue)}
export GIT_AUTHOR_EMAIL=${GIT_AUTHOR_EMAIL:-$(git config user.email || echo merge-queue@localhost)}
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL

say() { echo "merge: $*" >&2; }
die() { say "$*"; exit 1; }
log() { # one line to the shared merge log, so every thread can see what merged when
	local line
	line="$(date -u +%FT%TZ) $WHO: $*"
	if [ -d /mnt/project-files ]; then
		mkdir -p "$SHARED" 2>/dev/null && echo "$line" >>"$SHARED/log" 2>/dev/null
	fi
	say "$*"
}
retry() { # retry a network command up to 4 times with backoff
	local i
	for i in 1 2 3 4; do
		"$@" && return 0
		sleep $((i * i * 2))
	done
	return 1
}

# ---- lock -------------------------------------------------------------------
# The lock is the branch merge-lock on origin. Its tip commit (empty tree) says
# "held by ..." or "free". Taking it pushes a child of the tip that says held:
# a push is a compare-and-swap (non fast-forward pushes are refused), so only
# one taker wins. Branches can't be deleted through the proxy, so the branch
# stays and its history is the lock's log.
lock_fetch() {
	git fetch -q origin "+$LOCK_REF:refs/remotes/origin/merge-lock" 2>/dev/null
	git rev-parse -q --verify refs/remotes/origin/merge-lock 2>/dev/null || true
}
lock_describe() { # sha -> "held|free age-seconds message"
	local s=$1 msg ts
	msg=$(git log -1 --format=%s "$s")
	ts=$(git log -1 --format=%ct "$s")
	case $msg in held*) echo "held $(($(date +%s) - ts)) $msg" ;; *) echo "free $(($(date +%s) - ts)) $msg" ;; esac
}
lock_take() {
	local deadline=$((SECONDS + WAIT_MIN * 60)) cur desc state age new last=""
	while :; do
		cur=$(lock_fetch)
		if [ -n "$cur" ]; then
			desc=$(lock_describe "$cur")
			read -r state age _ <<<"$desc"
			if [ "$state" = held ] && [ "$age" -lt "$LOCK_TTL" ]; then
				[ "$SECONDS" -lt "$deadline" ] || die "lock still held after $WAIT_MIN min: ${desc#* * }"
				# once per holder (desc carries the age, which changes every poll)
				[ "${desc#* * }" = "$last" ] || say "waiting for the lock: ${desc#* * } (${age}s ago)"
				last=${desc#* * }
				sleep $((15 + RANDOM % 10))
				continue
			fi
			[ "$state" = held ] && say "taking a stale lock (${age}s old): ${desc#* * }"
			new=$(echo "held by $WHO" | git commit-tree "$EMPTY_TREE" -p "$cur")
		else
			new=$(echo "held by $WHO" | git commit-tree "$EMPTY_TREE")
		fi
		if git push -q origin "$new:$LOCK_REF" 2>/dev/null; then
			LOCK_SHA=$new
			say "lock taken"
			return 0
		fi
		if [ "$(lock_fetch)" = "$cur" ]; then # nobody else won: the push itself is refused
			die "cannot push the lock branch merge-lock (this session may only push its own branch). Tell the coordinator; meanwhile merge with --dry-run checks and the GitHub API by hand, one thread at a time."
		fi
		sleep $((2 + RANDOM % 4)) # someone else won; look again
	done
}
lock_ours() { [ -n "$LOCK_SHA" ] && [ "$(git ls-remote origin "$LOCK_REF" | cut -f1)" = "$LOCK_SHA" ]; }
lock_free() {
	[ -n "$LOCK_SHA" ] || return 0
	local new
	new=$(echo "free (was $WHO)" | git commit-tree "$EMPTY_TREE" -p "$LOCK_SHA")
	if retry git push -q origin "$new:$LOCK_REF" 2>/dev/null; then
		say "lock freed"
	else
		say "lock was no longer ours (taken as stale?); left as is"
	fi
	LOCK_SHA=""
}
# merge-adds.awk next to this script, else main's copy
ADDS_AWK=$HERE/merge-adds.awk
if [ ! -f "$ADDS_AWK" ]; then
	ADDS_AWK=$(mktemp)
	git show origin/main:scripts/merge-adds.awk >"$ADDS_AWK" 2>/dev/null
fi
wt_drop() { # remove this run's own worktree (never a MERGE_WORKTREE)
	[ "$WT_OWNED" = 1 ] && [ -e "$WT" ] || return 0
	[ -L "$WT/web/node_modules" ] && rm -f "$WT/web/node_modules"
	git worktree remove --force "$WT" 2>/dev/null || rm -rf "$WT"
	git worktree prune 2>/dev/null
}
trap 'lock_free; wt_drop' EXIT
STOPPING=0
# A stopped run must not read its own interrupted full tier as a failure and
# go on to look for a culprit (or revert one): the flag is checked first.
trap 'STOPPING=1; exit 130' INT TERM

# ---- worktree ----------------------------------------------------------------
# All merging happens in a worktree of its own, so the caller's checkout and
# uncommitted work are never touched.
wt_ready() {
	if [ ! -e "$WT/.git" ]; then
		mkdir -p "$(dirname "$WT")"
		git worktree prune
		git worktree add -q --detach "$WT" origin/main || die "cannot make worktree $WT"
		[ -n "${MERGE_WORKTREE:-}" ] || WT_OWNED=1
	fi
	# reuse the caller's UI dependencies (npm ci takes a minute)
	if [ ! -e "$WT/web/node_modules" ]; then
		local nm
		for nm in "$ROOT/web/node_modules" "$CACHE/wt/web/node_modules" "$CACHE/node_modules"; do
			[ -d "$nm" ] && { ln -s "$(cd "$nm" && pwd -P)" "$WT/web/node_modules"; break; }
		done
	fi
}
in_wt() { (cd "$WT" && exec 9>&- && "$@"); } # fd 9 = full-tier lock: not for children

# ---- checks ------------------------------------------------------------------
# Quick checks on the merged tree, given the files the PR changes.
CHECK_SUMMARY=""
quick_checks() { # base sha
	local base=$1 out rc
	mapfile -t files < <(in_wt git diff --name-only "$base" HEAD)
	if [ ${#files[@]} -eq 0 ]; then
		CHECK_SUMMARY="no changes against main"
		return 0
	fi
	local code=0
	for f in "${files[@]}"; do
		# only docs/ and top-level notes: other .md files are embedded or
		# read by tests (internal/brain/sample, testdata READMEs, deploy/brain)
		case $f in docs/* | LICENSE) ;; */*) code=1 ;; *.md) ;; *) code=1 ;; esac
	done
	if [ $code = 0 ]; then
		CHECK_SUMMARY="docs only, no checks needed"
		return 0
	fi
	out=$(mktemp)
	if [ -x "$WT/scripts/check.sh" ]; then
		in_wt scripts/check.sh fast 2>&1 | tee "$out" >&2
		rc=${PIPESTATUS[0]}
	else
		inline_fast "$base" 2>&1 | tee "$out" >&2
		rc=${PIPESTATUS[0]}
	fi
	CHECK_SUMMARY=$(sed -n '/ on [0-9a-f]\{7,\}.*cores:$/,$p' "$out")
	[ -n "$CHECK_SUMMARY" ] || CHECK_SUMMARY=$(tail -15 "$out")
	if [ "$rc" = 0 ]; then
		dependents "$base" 2>&1 | tee "$out" >&2
		rc=${PIPESTATUS[0]}
		CHECK_SUMMARY+=$'\n'"$(tail -1 "$out")"
	fi
	rm -f "$out"
	return "$rc"
}
# Same steps as scripts/check.sh fast, for branches made before it existed.
inline_fast() {
	local base=$1 gofiles=() pkgs=() web=0 f bad
	for f in "${files[@]}"; do
		[ -f "$WT/$f" ] || continue
		case $f in
		*.go) gofiles+=("$f") pkgs+=("./$(dirname "$f")") ;;
		web/*) web=1 ;;
		esac
	done
	local fail=0
	echo "inline quick checks on $(in_wt git rev-parse --short HEAD), $(nproc) cores:"
	if [ ${#gofiles[@]} -gt 0 ]; then
		mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" | sort -u)
		local wasmpkgs=()
		mapfile -t wasmpkgs < <(printf '%s\n' "${pkgs[@]}" | grep -E '^\./(cmd/sanset-wasm|internal/sqlitejs)$')
		mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" | grep -v -E '^\./(cmd/sanset-wasm|internal/sqlitejs)$')
		if [ ${#wasmpkgs[@]} -gt 0 ]; then
			in_wt env GOOS=js GOARCH=wasm go vet "${wasmpkgs[@]}" && echo "ok   vet js/wasm (changed)" || { echo "FAIL vet js/wasm"; fail=1; }
		fi
		bad=$(in_wt gofmt -l "${gofiles[@]}")
		[ -z "$bad" ] && echo "ok   gofmt" || { echo "FAIL gofmt: $bad"; fail=1; }
		in_wt go build ./... && echo "ok   go build ./..." || { echo "FAIL go build ./..."; fail=1; }
		if [ ${#pkgs[@]} -gt 0 ]; then
			in_wt go vet "${pkgs[@]}" && echo "ok   go vet (changed)" || { echo "FAIL go vet"; fail=1; }
			in_wt go test -short "${pkgs[@]}" && echo "ok   go test -short (changed)" || { echo "FAIL go test -short"; fail=1; }
		fi
	fi
	if [ $web = 1 ]; then
		[ -d "$WT/web/node_modules" ] || in_wt bash -c 'cd web && npm ci --no-audit --no-fund >/dev/null'
		in_wt bash -c 'cd web && npm run typecheck' && echo "ok   UI typecheck" || { echo "FAIL UI typecheck"; fail=1; }
		in_wt bash -c 'cd web && npm test' && echo "ok   UI tests" || { echo "FAIL UI tests"; fail=1; }
	fi
	[ $fail = 0 ] && echo "all passed" || echo "FAILED"
	return $fail
}
# go test -short on packages that import a changed package (not the changed
# ones, check.sh fast ran those): catches a change that breaks its callers.
dependents() {
	local base=$1 mod changed=() f
	mod=$(in_wt go list -m)
	for f in "${files[@]}"; do
		case $f in *.go) [ -f "$WT/$f" ] && changed+=("$mod/$(dirname "$f")") ;; esac
	done
	[ ${#changed[@]} -gt 0 ] || { echo "no Go packages changed"; return 0; }
	mapfile -t deps < <(in_wt go list -test -f '{{.ImportPath}} {{join .Deps " "}}' ./... |
		awk -v ch="$(printf '%s\n' "${changed[@]}" | sort -u | tr '\n' ' ')" '
		BEGIN { n = split(ch, c, " "); for (i = 1; i <= n; i++) want[c[i]] = 1 }
		{ p = $1; sub(/ \[.*/, "", p); sub(/\.test$/, "", p); sub(/_test$/, "", p)
		  if (p in want) next
		  for (i = 2; i <= NF; i++) if ($i in want) { print p; break } }' | sort -u)
	if [ ${#deps[@]} -eq 0 ]; then
		echo "ok   no other package imports the changed ones"
		return 0
	fi
	if in_wt go test -short "${deps[@]}"; then
		echo "ok   go test -short on ${#deps[@]} packages that import the changed ones"
	else
		echo "FAIL go test -short on packages that import the changed ones"
		return 1
	fi
}

# ---- one PR ------------------------------------------------------------------
MERGED=() # "pr sha title"
pr_field() { gh api "repos/$REPO/pulls/$1" --jq "$2"; }
merge_one() {
	local n=$1 info state head headrepo title main_sha tries=0
	info=$(retry gh api "repos/$REPO/pulls/$n" --jq '[.state, .merged, .head.ref, .head.repo.full_name, .title] | @tsv') ||
		{ say "#$n: cannot read the PR"; return 1; }
	IFS=$'\t' read -r state merged head headrepo title <<<"$info"
	[ "$merged" = true ] && { say "#$n is already merged"; return 0; }
	[ "$state" = open ] || { say "#$n is $state"; return 1; }
	[ "$headrepo" = "$REPO" ] || { say "#$n comes from a fork ($headrepo); merge it by hand"; return 1; }
	while :; do
		tries=$((tries + 1))
		[ $tries -le 3 ] || { say "#$n: main kept moving under the lock; someone merges without scripts/merge.sh"; return 1; }
		retry git fetch -q origin main "+refs/heads/$head:refs/remotes/origin/$head" || { say "#$n: fetch failed"; return 1; }
		main_sha=$(git rev-parse origin/main)
		in_wt git merge --abort 2>/dev/null
		in_wt git reset -q --hard
		in_wt git clean -qfd -e web/node_modules
		in_wt git checkout -q -f --detach "origin/$head" || return 1
		if ! in_wt git merge-base --is-ancestor "$main_sha" HEAD; then
			if ! in_wt git merge -q --no-edit -m "Merge main into $head" "$main_sha"; then
				resolve_conflicts || {
					say "#$n: conflicts with main in:"
					in_wt git diff --name-only --diff-filter=U | sed 's/^/    /' >&2
					in_wt git merge --abort
					say "#$n: fix them on your branch (git merge origin/main), push, and run merge.sh again"
					return 1
				}
			fi
		fi
		if in_wt git diff --quiet "$main_sha" HEAD; then
			say "#$n: the branch adds nothing to main (pushed to the wrong branch, or already in main?); not merging"
			return 1
		fi
		say "#$n: checking $(in_wt git rev-parse --short HEAD) = $head + main $(git rev-parse --short "$main_sha")"
		local t0=$SECONDS
		if ! quick_checks "$main_sha"; then
			say "#$n: quick checks failed on the merged tree (main + your branch); fix on your branch and run again"
			return 1
		fi
		local checked=$((SECONDS - t0)) sha
		sha=$(in_wt git rev-parse HEAD)
		if [ $DRY = 1 ]; then
			say "#$n: dry run, would push $sha to $head and squash-merge it (checks took ${checked}s)"
			return 0
		fi
		lock_ours || { say "#$n: lost the lock (stale after ${LOCK_TTL}s?); run again"; return 1; }
		[ "$(git ls-remote origin refs/heads/main | cut -f1)" = "$main_sha" ] || { say "#$n: main moved, merging it again"; continue; }
		retry in_wt git push -q origin "HEAD:refs/heads/$head" || { say "#$n: push to $head failed"; return 1; }
		local res i
		for i in 1 2 3 4 5 6; do # GitHub needs a moment to see the new head as mergeable
			if res=$(gh api -X PUT "repos/$REPO/pulls/$n/merge" -f merge_method=squash -f sha="$sha" \
				-f commit_title="$title (#$n)" --jq .sha 2>&1); then
				break
			fi
			res=""
			sleep $((i * 3))
		done
		[ -n "$res" ] || { say "#$n: GitHub refused the merge: $(gh api "repos/$REPO/pulls/$n" --jq .mergeable_state)"; return 1; }
		git fetch -q origin main
		MERGED+=("$n $res $title")
		log "merged #$n as ${res:0:9} ($title), quick checks ${checked}s"
		comment "$n" "Merged by \`scripts/merge.sh\` after merging main $(git rev-parse --short "$main_sha") into the branch and running the quick checks locally on that exact commit (${sha:0:9}), no GitHub Actions:

\`\`\`
$CHECK_SUMMARY
\`\`\`
The full tier runs on main after this batch."
		return 0
	done
}
# Resolve the conflicts that are never real:
#  - generated files (tsbuildinfo, built UI): drop them;
#  - both sides only ADDED lines at the same place (a route, a menu entry, a
#    type, a doc line, an import): keep main's lines, then the branch's.
# Anything else stays a conflict for the branch's thread to fix. The quick
# checks run on the result, so a bad pairing still can't reach main.
resolve_conflicts() {
	local f left=0
	while read -r f; do
		case $f in
		*.tsbuildinfo | web/dist/* | web/dist-demo/*)
			in_wt git rm -q --cached -f "$f" 2>/dev/null
			rm -f "$WT/$f"
			continue
			;;
		esac
		in_wt git checkout -q --conflict=diff3 -- "$f" 2>/dev/null || { left=1; continue; }
		if awk -f "$ADDS_AWK" "$WT/$f" >"$WT/$f.resolved"; then
			mv "$WT/$f.resolved" "$WT/$f"
			in_wt git add "$f"
			say "resolved add/add conflict in $f"
		else
			rm -f "$WT/$f.resolved"
			left=1
		fi
	done < <(in_wt git diff --name-only --diff-filter=U)
	[ $left = 0 ] || return 1
	in_wt git commit -q --no-edit
}
comment() { # best effort
	gh api "repos/$REPO/issues/$1/comments" -f body="$2

---
_Generated by [Claude Code](https://claude.ai/code)_" >/dev/null 2>&1 || say "#$1: could not comment"
}

# ---- after the batch -----------------------------------------------------------
# Full tier on main once per batch, outside the lock. On failure: find the first
# commit in old..new that fails the same way and revert it through the queue.
after() {
	mkdir -p "$CACHE"
	# One full tier at a time on this machine: they share the full-scale
	# estate's slot, whose "up" stops whatever runs there (another batch's).
	exec 9>"$CACHE/full.lock"
	if command -v flock >/dev/null && ! flock -n 9; then
		say "another full tier runs on this machine; waiting for it"
		flock 9
		# While we waited, a later batch may have passed the full tier on a main
		# that already holds ours (main only moves forward): nothing to add.
		# Without this the waits pile up, one 10-15 min run per batch.
		local last lastrc
		git fetch -q origin main 2>/dev/null
		read -r last lastrc 2>/dev/null <"$CACHE/full.last"
		if [ "${lastrc:-1}" = 0 ] && [ -n "$last" ] && git merge-base --is-ancestor "$2" "$last" 2>/dev/null; then
			log "full tier for main ${2:0:9} covered by the pass on ${last:0:9}"
			exec 9>&-
			return 0
		fi
	fi
	after_locked "$@"
	local rc=$?
	echo "$2 $rc" >"$CACHE/full.last" # under the lock
	exec 9>&-
	return $rc
}
after_locked() {
	local old=$1 new=$2 out rc
	wt_ready
	in_wt git checkout -q --detach "$new" && in_wt git clean -qfd -e web/node_modules
	[ -x "$WT/scripts/check.sh" ] || { say "no scripts/check.sh on main yet: run the full CI steps by hand"; return 0; }
	out=$(mktemp)
	say "full tier on main $(git rev-parse --short "$new") for $(git rev-list --count "$old..$new") merge(s)"
	in_wt scripts/check.sh full 2>&1 | tee "$out" >&2
	rc=${PIPESTATUS[0]}
	if [ "$STOPPING" = 1 ] || [ "$rc" -ge 128 ]; then # killed (signal), not failed
		log "full tier on main ${new:0:9} was interrupted (exit $rc); not a failure, nothing reverted"
		rm -f "$out"
		return 1
	fi
	if [ "$rc" = 0 ]; then
		log "full tier passed on main ${new:0:9}"
		rm -f "$out"
		return 0
	fi
	log "full tier FAILED on main ${new:0:9} ($(grep -E '^FAIL ' "$out" | head -3 | sed 's/  */ /g' | paste -sd ';' -)); looking for the culprit"
	# reproduce with the narrowest command the failure allows
	local pkgs repro
	pkgs=$(grep -E '^(FAIL|--- FAIL)' "$out" | awk '$1=="FAIL" && $2 ~ /\// {print $2}' | sort -u | tr '\n' ' ')
	if [ -n "$pkgs" ]; then
		repro="go test -race $pkgs"
	elif grep -q '^FAIL .*UI' "$out"; then
		repro="cd web && npm run typecheck && npm test && npm run build"
	else
		repro="scripts/check.sh full"
	fi
	rm -f "$out"
	say "reproducing with: $repro"
	in_wt git checkout -q --detach "$old" && in_wt git clean -qfd -e web/node_modules
	if ! in_wt bash -c "$repro" >/dev/null 2>&1; then
		log "main was already failing before this batch (${old:0:9}); nothing reverted. Fix main first."
		return 1
	fi
	local c culprit=""
	for c in $(git rev-list --reverse --first-parent "$old..$new"); do
		in_wt git checkout -q --detach "$c" && in_wt git clean -qfd -e web/node_modules
		in_wt bash -c "$repro" >/dev/null 2>&1
		local crc=$?
		if [ "$STOPPING" = 1 ] || [ "$crc" -ge 128 ]; then
			log "culprit search interrupted at ${c:0:9} (exit $crc); nothing reverted"
			return 1
		fi
		if [ "$crc" != 0 ]; then
			culprit=$c
			break
		fi
	done
	[ -n "$culprit" ] || { log "could not reproduce the failure commit by commit (flaky?); nothing reverted"; return 1; }
	# a flaky test fails once at a random commit: revert only what fails twice
	if in_wt bash -c "$repro" >/dev/null 2>&1; then
		log "${culprit:0:9} failed once then passed (flaky?); nothing reverted"
		return 1
	fi
	revert "$culprit" "$repro"
}
revert() {
	local c=$1 repro=$2 subject n branch body pr
	subject=$(git log -1 --format=%s "$c")
	n=$(sed -n 's/.*(#\([0-9]*\))$/\1/p' <<<"$subject")
	branch="claude/revert-${c:0:9}"
	git fetch -q origin main
	in_wt git checkout -q --detach origin/main
	in_wt git revert --no-edit "$c" || { in_wt git revert --abort; log "revert of ${c:0:9} does not apply cleanly; fix main by hand"; return 1; }
	retry in_wt git push -q origin "HEAD:refs/heads/$branch" || { log "cannot push $branch"; return 1; }
	body="The full tier failed on main after a merge batch. \`$repro\` passes before ${c:0:9} and fails at it, so this reverts it. Fix on the original branch and merge again with scripts/merge.sh."
	pr=$(gh api "repos/$REPO/pulls" -f title="Revert \"$subject\"" -f head="$branch" -f base=main -f body="$body" --jq .number) ||
		{ log "cannot open the revert PR for $branch"; return 1; }
	[ -n "$n" ] && comment "$n" "The full tier failed on main after this merged (\`$repro\` passes before it and fails at it). Reverted in #$pr. Fix on a new branch from main and merge again."
	log "culprit ${c:0:9} ($subject); revert PR #$pr"
	FULL=0 merge_batch "$pr"
}

# ---- main --------------------------------------------------------------------
merge_batch() {
	local before n failed=0
	command -v gh >/dev/null || die "gh is needed"
	wt_ready
	if [ $DRY = 0 ]; then lock_take; fi
	# main as it was when the lock was taken: the full tier and the culprit
	# search must cover this batch only, not what others merged while we waited
	retry git fetch -q origin main || die "cannot fetch main"
	before=$(git rev-parse origin/main)
	for n in "$@"; do
		if ! merge_one "$n"; then
			failed=1
			say "stopping the batch at #$n (merged before it: ${#MERGED[@]})"
			break
		fi
	done
	# main as this batch left it, read before the lock is freed (after that,
	# another thread's merge would be counted as ours)
	git fetch -q origin main
	local after_sha
	after_sha=$(git rev-parse origin/main)
	lock_free
	echo
	echo "merged: ${#MERGED[@]} of $#"
	[ ${#MERGED[@]} -eq 0 ] || printf '  #%s\n' "${MERGED[@]}"
	if [ ${#MERGED[@]} -gt 0 ] && [ $FULL = 1 ] && [ $DRY = 0 ]; then
		after "$before" "$after_sha" || failed=1
	elif [ ${#MERGED[@]} -gt 0 ] && [ $DRY = 0 ]; then
		say "full tier skipped (--no-full)"
	fi
	return $failed
}

while [ $# -gt 0 ]; do
	case $1 in
	--no-full) FULL=0 ;;
	--dry-run) DRY=1 ;;
	--wait) WAIT_MIN=$2; shift ;;
	-h | --help) sed -n '2,25p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	status)
		cur=$(lock_fetch)
		if [ -n "$cur" ]; then d=$(lock_describe "$cur"); read -r st age _ <<<"$d"; echo "lock: $st, ${age}s ago: ${d#* * }"; else echo "lock: never taken"; fi
		[ -f "$SHARED/log" ] && { echo "recent merges:"; tail -10 "$SHARED/log"; }
		exit 0
		;;
	unlock)
		cur=$(lock_fetch)
		[ -n "$cur" ] || exit 0
		d=$(lock_describe "$cur"); read -r st age _ <<<"$d"
		[ "$st" = held ] || { echo "already free"; exit 0; }
		case $d in *"held by ${MERGE_WHO:-$(hostname)} pid"*) ;; *)
			[ "$age" -ge "$LOCK_TTL" ] || die "held by someone else ${age}s ago: ${d#* * } (stale after ${LOCK_TTL}s)" ;;
		esac
		LOCK_SHA=$cur
		lock_free
		exit 0
		;;
	after) shift; after "$1" "$2"; exit $? ;;
	[0-9]*) break ;;
	*) die "unknown argument $1 (see --help)" ;;
	esac
	shift
done
[ $# -gt 0 ] || { sed -n '2,25p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
merge_batch "$@"
