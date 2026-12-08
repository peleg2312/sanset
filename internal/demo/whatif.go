package demo

// WhatIfExample is a ready scenario for the What if page (api.WhatIfExample).
type WhatIfExample struct {
	Title                     string
	Objects                   []string
	Action, Target, Cluster   string
	Factor, IOPS, MBs, SizeGB float64
}

// WhatIfExamples: moving the RAC group to the array with the most free
// space at its own site (sites.go) overloads that array's front end (the RAC group runs its RMAN
// backup now); a new SQL workload placed on the arrays its cluster is zoned
// to; the VDI boot storm doubled.
func (e *Estate) WhatIfExamples() []WhatIfExample {
	target, free := "", -1.0
	for _, s := range e.SRPs {
		if s.Array != e.Arrays[0] && e.ArraySite(s.Array) == e.ArraySite(e.Arrays[0]) && s.Total-s.Used > free {
			target, free = s.Array, s.Total-s.Used
		}
	}
	return []WhatIfExample{
		{Title: "Move SG_ORA_RAC to the emptiest array", Objects: []string{"SG_ORA_RAC"}, Action: "move", Target: target},
		{Title: "Where to put a new 3,000 IOPS SQL workload", Action: "new", IOPS: 3000, MBs: 100, SizeGB: 10240, Cluster: "SQL-PROD"},
		{Title: "VDI boot storm twice as big", Objects: []string{"SG_VDI_A"}, Action: "scale", Factor: 2},
	}
}
