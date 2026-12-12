#!/usr/bin/env bash
# Diagnosis accuracy against a running full-scale sansim estate with the
# combined-cause fault (docs/diagnosis-accuracy.md, docs/simulation.md):
#
#   scripts/fullscale.sh up --slot 4 -- -fault combo
#   scripts/diag-accuracy.sh [--slot 4] [--day bad] [--workers 2]
#
# It writes sansim's ground truth (sansim -fault combo -truth: VM -> cause,
# side effects, decoys, plus a seeded sample of 500 other VMs), asks the
# slot's API for each VM's diagnosis and prints primary accuracy, side-effect
# accuracy, decoy and false blames and confidence calibration
# (TestDiagAccuracyLive in internal/api). Use the same --day as the estate.
set -euo pipefail
slot=4 day=normal workers=2
while [ $# -gt 0 ]; do
	case $1 in
	--slot) slot=$2; shift 2 ;;
	--day) day=$2; shift 2 ;;
	--workers) workers=$2; shift 2 ;;
	*) echo "unknown flag $1" >&2; exit 2 ;;
	esac
done
repo=$(cd "$(dirname "$0")/.." && pwd)
cd "$repo"
truth=$(mktemp -t sanset-truth.XXXXXX.json)
trap 'rm -f "$truth"' EXIT
go run ./cmd/sansim -day "$day" -fault "${SANSET_ACC_FAULTS:-combo}" -truth "$truth"
SANSET_ACC_API=http://127.0.0.1:$((18100 + slot)) SANSET_ACC_TRUTH=$truth SANSET_ACC_WORKERS=$workers \
	go test ./internal/api -run 'TestDiagAccuracyLive$' -count=1 -v -timeout 60m
