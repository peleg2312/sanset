#!/usr/bin/env bash
# Merge queue for parallel threads (docs/merging.md). Merges go in TRAINS.
#
#   scripts/merge.sh 140 [141 ...]       # queue these PRs; drive or wait for a train until they are in
#   scripts/merge.sh train [140 ...]     # drive one train now: everything queued (plus these)
#   scripts/merge.sh train --all         # ... plus every open PR (draining a backlog)
#   scripts/merge.sh status              # lock holder, queue, recent merges
#   scripts/merge.sh unlock              # free the lock if you hold it (or it is stale)
#   scripts/merge.sh after <old> <new>   # full tier on main for old..new, revert the culprit
#
# A train, holding one repo-wide lock (branch merge-lock on origin): every
# queued open PR is merged on top of main in one worktree (PR number order;
# a PR that conflicts is set aside), ONE quick check runs on the combined
# commit (UI_TESTS=0 scripts/check.sh fast: gofmt, build, vet and go test
# -short on the changed packages, UI typecheck; under a minute warm), then each
# PR is squash-merged with the GitHub API pinned to the commit that was tested.
# If the check fails, the first PR whose addition makes it fail is found by
# bisection over the train, set aside, and the rest goes in.
# A PR set aside is marked failed at its head commit; push a fix and queue it again.
# After the train, outside the lock, the full tier (scripts/check.sh full) runs
# once on main; if it fails, the culprit is found and reverted through the queue.
#
# Options: --no-full (skip the full tier), --dry-run (train without merging,
# no lock), --wait MIN (default 60), --all (train: every open PR).
# Env: MERGE_WHO (your thread's name), REPO (owner/name).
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
# The train's worktree has a FIXED path: the Go build and test caches key on
# the package directory, so a new path per run recompiled everything (the
# 190-275 s quick checks). The lock makes it one user at a time per machine.
# The full tier has its own fixed worktree (one at a time per machine, flock).
# Only --dry-run (no lock) uses a throwaway one.
WT=${MERGE_WORKTREE:-$CACHE/wt-train}
WT_OWNED=0
FULL=1 DRY=0 WAIT_MIN=60 ALL=0
QUEUE=$SHARED/queue
[ -d /mnt/project-files ] || QUEUE=$CACHE/queue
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
		# Not owned: wt-train and wt-full are kept (build caches) and may be in
		# use by the next lock or flock holder the moment this run exits; only
		# --dry-run's throwaway tree is removed (it sets WT_OWNED itself).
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
	fi
	[ $fail = 0 ] && echo "all passed" || echo "FAILED"
	return $fail
}
# ---- queue -------------------------------------------------------------------
# One shared file, append-only: "<epoch> enq <pr> <who>" and
# "<epoch> fail <pr> <head sha> <reason>". A PR is in the next train while it
# is open and its head commit is not marked failed.
q_add() { mkdir -p "$(dirname "$QUEUE")" && echo "$(date +%s) $*" >>"$QUEUE"; }
q_enqueued() { [ -f "$QUEUE" ] && awk '$2=="enq"{print $3}' "$QUEUE" | sort -un; }
q_failed() { # pr sha -> reason, if that head is marked failed
	[ -f "$QUEUE" ] && awk -v n="$1" -v s="$2" '$2=="fail" && $3==n && $4==s { $1=$2=$3=$4=""; r=$0 } END { if (r!="") { sub(/^ +/,"",r); print r } }' "$QUEUE"
}
# open PRs: "number<TAB>sha<TAB>ref<TAB>repo<TAB>draft<TAB>title"
OPEN=""
open_prs() {
	local page=1 out
	OPEN=""
	while :; do
		out=$(retry gh api "repos/$REPO/pulls?state=open&base=main&per_page=100&page=$page" \
			--jq '.[] | [.number, .head.sha, .head.ref, .head.repo.full_name, .draft, .title] | @tsv') || return 1
		[ -n "$out" ] || break
		OPEN+="$out"$'\n'
		[ "$(wc -l <<<"$out")" -lt 100 ] && break
		page=$((page + 1))
	done
}
pr_get() { awk -F'\t' -v n="$1" '$1==n' <<<"$OPEN"; }

# ---- train -------------------------------------------------------------------
declare -A SHA REF TITLE
MERGED=()  # "pr sha title"
SETASIDE=() # "pr reason"
CHECK_SUMMARY=""
set_aside() { # pr reason
	SETASIDE+=("#$1: $2")
	say "#$1 set aside: $2"
	if [ $DRY = 0 ]; then
		q_add fail "$1" "${SHA[$1]}" "$2"
		comment "$1" "\`scripts/merge.sh\` set this PR aside at ${SHA[$1]:0:9}: $2. Fix it on the branch (merge main in, push) and run \`scripts/merge.sh $1\` again."
	fi
}
# combine main + PRs in the worktree; PRs that conflict are set aside.
# Prints the PRs that went in.
combine() { # main_sha pr...
	local m=$1 n
	shift
	in_wt git merge --abort 2>/dev/null
	in_wt git reset -q --hard
	in_wt git clean -qfd -e web/node_modules
	in_wt git checkout -q -f --detach "$m" || die "cannot check out main"
	for n in "$@"; do
		if in_wt git merge -q --no-ff --no-edit -m "train: #$n ${REF[$n]}" "${SHA[$n]}" >/dev/null 2>&1 || resolve_conflicts; then
			echo "$n"
		else
			local files
			files=$(in_wt git diff --name-only --diff-filter=U | paste -sd' ' -)
			in_wt git merge --abort 2>/dev/null
			in_wt git reset -q --hard
			echo "conflict $n $files"
		fi
	done
}
# quick check of the worktree's HEAD against main
quick() { # main_sha
	local m=$1 out rc
	mapfile -t files < <(in_wt git diff --name-only "$m" HEAD)
	local code=0 f
	for f in "${files[@]}"; do
		case $f in docs/* | LICENSE) ;; */*) code=1 ;; *.md) ;; *) code=1 ;; esac
	done
	if [ $code = 0 ]; then
		CHECK_SUMMARY="docs only, no checks needed"
		return 0
	fi
	out=$(mktemp)
	if [ -x "$WT/scripts/check.sh" ]; then
		in_wt env UI_TESTS=0 scripts/check.sh fast >"$out" 2>&1
		rc=$?
	else
		inline_fast "$m" >"$out" 2>&1
		rc=$?
	fi
	CHECK_SUMMARY=$(sed -n '/ on [0-9a-f]\{7,\}.*cores:$/,$p' "$out")
	[ -n "$CHECK_SUMMARY" ] || CHECK_SUMMARY=$(tail -15 "$out")
	[ $rc = 0 ] || tail -40 "$out" >&2
	rm -f "$out"
	return $rc
}
# combine + quick; prints nothing, returns check result; sets IN (prs that went in)
IN=()
try_set() { # main_sha pr...
	local m=$1 line
	shift
	IN=()
	while read -r line; do
		case $line in
		conflict*) set -- $line; local n=$2; shift 2; set_aside "$n" "conflicts with main or an earlier PR in this train in: $*" ;;
		*) IN+=("$line") ;;
		esac
	done < <(combine "$m" "$@")
	local t0=$SECONDS
	quick "$m"
	local rc=$?
	say "quick check of main + ${#IN[@]} PR(s): $([ $rc = 0 ] && echo passed || echo FAILED) in $((SECONDS - t0))s"
	return $rc
}
train() { # pr... (candidates, in order)
	local m good=() rest=("$@") lo hi mid
	retry git fetch -q origin main || die "cannot fetch main"
	m=$(git rev-parse origin/main)
	TRAIN_BEFORE=$m
	local refs=() n
	for n in "$@"; do refs+=("+refs/heads/${REF[$n]}:refs/remotes/origin/${REF[$n]}"); done
	retry git fetch -q origin "${refs[@]}" || die "cannot fetch the PR branches"
	for n in "$@"; do # pin to the head we fetch; the API may lag a push
		SHA[$n]=$(git rev-parse "refs/remotes/origin/${REF[$n]}")
	done
	say "train of ${#rest[@]} PR(s) on main ${m:0:9}: ${rest[*]/#/#}"
	while :; do
		if try_set "$m" "${good[@]}" "${rest[@]}"; then
			good=("${IN[@]}")
			break
		fi
		# conflicts dropped some: keep only what went in
		local all=("${IN[@]}") ng=${#good[@]}
		rest=("${all[@]:$ng}")
		good=("${all[@]:0:$ng}")
		if [ ${#rest[@]} -eq 0 ]; then
			say "main + the PRs that already passed fails the quick check; merging nothing"
			good=()
			break
		fi
		if [ ${#rest[@]} -eq 1 ]; then
			set_aside "${rest[0]}" "quick checks fail on main + this PR: $(grep -m3 '^FAIL' <<<"$CHECK_SUMMARY" | paste -sd';' -)"
			rest=()
			[ ${#good[@]} -gt 0 ] || break
			continue
		fi
		# smallest k such that good + rest[0..k) fails; rest[k-1] is the culprit
		lo=1 hi=${#rest[@]}
		local fail_summary=$CHECK_SUMMARY
		while [ $lo -lt $hi ]; do
			mid=$(((lo + hi) / 2))
			if try_set "$m" "${good[@]}" "${rest[@]:0:$mid}"; then
				lo=$((mid + 1))
			else
				hi=$mid
				fail_summary=$CHECK_SUMMARY
			fi
		done
		set_aside "${rest[$((lo - 1))]}" "quick checks fail once this PR joins the train: $(grep -m3 '^FAIL' <<<"$fail_summary" | paste -sd';' -)"
		good+=("${rest[@]:0:$((lo - 1))}")
		rest=("${rest[@]:$lo}")
	done
	TESTED_TREE=$(in_wt git rev-parse 'HEAD^{tree}')
	TRAIN_SUMMARY=$CHECK_SUMMARY
	[ ${#good[@]} -gt 0 ] || return 0
	if [ $DRY = 1 ]; then
		say "dry run: would merge ${good[*]/#/#}"
		return 0
	fi
	for n in "${good[@]}"; do merge_pr "$n" || true; done
	git fetch -q origin main
	if [ "$(git rev-parse 'origin/main^{tree}')" = "$TESTED_TREE" ]; then
		log "train done: ${#MERGED[@]} merged, main ${TRAIN_BEFORE:0:9} -> $(git rev-parse --short=9 origin/main) is exactly the tested tree"
	else
		log "train done: ${#MERGED[@]} merged; main differs from the tested tree (a PR was skipped or merged differently): the full tier covers it"
	fi
}
# squash-merge one PR pinned to its tested head; if GitHub can't merge that
# head as is (a conflict the train resolved), merge main into the branch first.
merge_pr() {
	local n=$1 res="" i sha=${SHA[$n]}
	lock_ours || { say "lost the lock; stopping"; return 1; }
	for i in 1 2 3; do
		res=$(gh api -X PUT "repos/$REPO/pulls/$n/merge" -f merge_method=squash -f sha="$sha" \
			-f commit_title="${TITLE[$n]} (#$n)" --jq .sha 2>/dev/null) && break
		res=""
		sleep $((i * 2))
	done
	if [ -z "$res" ]; then
		git fetch -q origin main
		in_wt git reset -q --hard && in_wt git checkout -q -f --detach "$sha"
		if ! { in_wt git merge -q --no-edit -m "Merge main into ${REF[$n]}" origin/main >/dev/null 2>&1 || resolve_conflicts; }; then
			in_wt git merge --abort 2>/dev/null
			set_aside "$n" "GitHub refused the merge and main does not merge into it cleanly"
			return 1
		fi
		if ! in_wt git push -q origin "HEAD:refs/heads/${REF[$n]}" 2>/dev/null; then
			set_aside "$n" "the branch moved during the train (pushed again?)"
			return 1
		fi
		sha=$(in_wt git rev-parse HEAD)
		for i in 1 2 3 4 5 6; do
			res=$(gh api -X PUT "repos/$REPO/pulls/$n/merge" -f merge_method=squash -f sha="$sha" \
				-f commit_title="${TITLE[$n]} (#$n)" --jq .sha 2>/dev/null) && break
			res=""
			sleep $((i * 3))
		done
	fi
	if [ -z "$res" ]; then
		set_aside "$n" "GitHub refused the merge ($(gh api "repos/$REPO/pulls/$n" --jq .mergeable_state 2>/dev/null))"
		return 1
	fi
	MERGED+=("$n ${res:0:9} ${TITLE[$n]}")
	log "merged #$n as ${res:0:9} (${TITLE[$n]}) in a train"
	comment "$n" "Merged by \`scripts/merge.sh\` in a train: main ${TRAIN_BEFORE:0:9} plus the queued PRs, one quick check on the combined commit locally, no GitHub Actions:

\`\`\`
$TRAIN_SUMMARY
\`\`\`
The full tier runs on main after the train."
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
	# local: a queue-mode run drives its next train after this, and that must
	# not happen in wt-full, where the next flock holder runs its full tier
	local WT=$CACHE/wt-full WT_OWNED=0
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
		# only the failing tests (a whole package without -short took ~5 min
		# per commit); -race only when the race step is what failed
		local tests race=""
		tests=$(grep -oE -- '^--- FAIL: [A-Za-z0-9_]+' "$out" | awk '{print $3}' | sort -u | paste -sd'|' -)
		grep -qE '^FAIL +go test -race' "$out" && race="-race"
		repro="go test -count=1 $race ${tests:+-run '^($tests)\$'} $pkgs"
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
	q_add enq "$pr" "$WHO"
	FULL=0 enqueue_and_wait "$pr"
}

# ---- main --------------------------------------------------------------------
# candidates for a train: queued (or given) open PRs whose head is not failed
CANDS=()
candidates() { # extra prs... -> CANDS
	CANDS=()
	local n line sha ref repo draft title want
	want=$( { q_enqueued; printf '%s\n' "$@"; [ $ALL = 1 ] && awk -F'\t' 'NF{print $1}' <<<"$OPEN"; } | grep -E '^[0-9]+$' | sort -un)
	for n in $want; do
		line=$(pr_get "$n")
		[ -n "$line" ] || continue
		IFS=$'\t' read -r _ sha ref repo draft title <<<"$line"
		[ "$repo" = "$REPO" ] || { say "#$n comes from a fork; merge it by hand"; continue; }
		[ "$draft" = false ] || { say "#$n is a draft; skipped"; continue; }
		if r=$(q_failed "$n" "$sha") && [ -n "$r" ]; then continue; fi
		SHA[$n]=$sha REF[$n]=$ref TITLE[$n]=$title
		CANDS+=("$n")
	done
}
drive() { # run one train under the lock; then the full tier
	open_prs || die "cannot list PRs"
	candidates "$@"
	[ ${#CANDS[@]} -gt 0 ] || { say "nothing to merge"; lock_free; return 0; }
	wt_ready
	train "${CANDS[@]}"
	local after_sha
	git fetch -q origin main
	after_sha=$(git rev-parse origin/main)
	lock_free
	echo
	echo "merged: ${#MERGED[@]}"
	[ ${#MERGED[@]} -eq 0 ] || printf '  #%s\n' "${MERGED[@]}"
	[ ${#SETASIDE[@]} -eq 0 ] || { echo "set aside:"; printf '  %s\n' "${SETASIDE[@]}"; }
	if [ ${#MERGED[@]} -gt 0 ] && [ $FULL = 1 ] && [ $DRY = 0 ]; then
		after "$TRAIN_BEFORE" "$after_sha"
	fi
}
# queue PRs, then drive trains (or wait for others') until each is merged or failed
enqueue_and_wait() {
	local n deadline=$((SECONDS + WAIT_MIN * 60)) pending line sha r st
	for n in "$@"; do q_add enq "$n" "$WHO"; done
	while :; do
		open_prs || die "cannot list PRs"
		pending=()
		for n in "$@"; do
			line=$(pr_get "$n")
			if [ -z "$line" ]; then
				st=$(gh api "repos/$REPO/pulls/$n" --jq 'if .merged then "merged" else .state end' 2>/dev/null)
				echo "#$n: $st"
				continue
			fi
			sha=$(cut -f2 <<<"$line")
			if r=$(q_failed "$n" "$sha") && [ -n "$r" ]; then
				echo "#$n: set aside at ${sha:0:9}: $r"
				FAILED_ANY=1
				continue
			fi
			pending+=("$n")
		done
		[ ${#pending[@]} -gt 0 ] || return ${FAILED_ANY:-0}
		[ "$SECONDS" -lt "$deadline" ] || die "still waiting after $WAIT_MIN min for ${pending[*]/#/#}"
		if lock_try; then
			drive
			MERGED=() SETASIDE=()
		else
			sleep $((15 + RANDOM % 10))
		fi
	done
}
lock_try() { # take the lock if it is free (or stale); no waiting
	local cur desc state age new
	cur=$(lock_fetch)
	if [ -n "$cur" ]; then
		desc=$(lock_describe "$cur")
		read -r state age _ <<<"$desc"
		if [ "$state" = held ] && [ "$age" -lt "$LOCK_TTL" ]; then
			[ "$desc" = "${LAST_DESC:-}" ] || say "train running: ${desc#* * } (${age}s ago); waiting"
			LAST_DESC=$desc
			return 1
		fi
		new=$(echo "held by $WHO" | git commit-tree "$EMPTY_TREE" -p "$cur")
	else
		new=$(echo "held by $WHO" | git commit-tree "$EMPTY_TREE")
	fi
	git push -q origin "$new:$LOCK_REF" 2>/dev/null || return 1
	LOCK_SHA=$new
	say "lock taken"
}

MODE=queue
while [ $# -gt 0 ]; do
	case $1 in
	--no-full) FULL=0 ;;
	--dry-run) DRY=1 ;;
	--all) ALL=1 ;;
	--wait) WAIT_MIN=$2; shift ;;
	-h | --help) sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	train) MODE=train ;;
	status)
		cur=$(lock_fetch)
		if [ -n "$cur" ]; then d=$(lock_describe "$cur"); read -r st age _ <<<"$d"; echo "lock: $st, ${age}s ago: ${d#* * }"; else echo "lock: never taken"; fi
		if open_prs; then
			echo "queued and open:"
			for n in $(q_enqueued); do l=$(pr_get "$n"); [ -n "$l" ] || continue; s=$(cut -f2 <<<"$l"); r=$(q_failed "$n" "$s"); echo "  #$n ${r:+(set aside: $r)}"; done
		fi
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
command -v gh >/dev/null || die "gh is needed"
if [ $MODE = train ]; then
	if [ $DRY = 1 ]; then
		[ -n "${MERGE_WORKTREE:-}" ] || { WT=$CACHE/wt-dry-$$; WT_OWNED=1; }
	else
		lock_take
	fi
	drive "$@"
	exit $?
fi
[ $# -gt 0 ] || { sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
enqueue_and_wait "$@"
