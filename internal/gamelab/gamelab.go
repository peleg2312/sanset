// Package gamelab is the ONE place SANset may change a system: the game
// days lab mode (docs/gamedays.md, "Lab mode"). Everything else in SANset
// is read-only, and the collectors never import this package. The contract
// (allow-list, types, Executor) is in gamelab/spec; the executors are here.
package gamelab

import (
	"fmt"

	"github.com/peleg2312/sanset/internal/gamelab/spec"
)

// The contract, from spec.
const (
	ONTAP   = spec.ONTAP
	MDS     = spec.MDS
	VCenter = spec.VCenter
)

type (
	System   = spec.System
	Action   = spec.Action
	State    = spec.State
	Preview  = spec.Preview
	Executor = spec.Executor
	KindSpec = spec.KindSpec
)

var (
	Kinds     = spec.Kinds
	Check     = spec.Check
	KindNames = spec.KindNames
)

// New returns the executor for a lab system (by its Type).
var New = func(sys System) (Executor, error) {
	f := executors[sys.Type]
	if f == nil {
		return nil, fmt.Errorf("gamelab: no executor for type %q", sys.Type)
	}
	return f(sys)
}

// executors are registered by each type's file (ontap.go, mds.go, vcenter.go).
var executors = map[string]func(System) (Executor, error){}
