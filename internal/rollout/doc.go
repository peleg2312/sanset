// Package rollout holds a process-level test of a zero-downtime rolling
// upgrade (and rollback) across a topology schema bump. It builds the
// binaries, runs sansim, a collector pair and 3 api processes on local ports
// behind a readiness-aware proxy, and rolls them the way Kubernetes does.
//
//	go test -tags rollout -run TestRollout -v -timeout 60m ./internal/rollout
//
// See docs/upgrades.md ("Tested") for the knobs and the measured numbers.
package rollout
