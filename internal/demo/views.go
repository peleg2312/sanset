package demo

// SampleView is a team view the demo starts with (docs/views.md).
type SampleView struct {
	ID, Name, Path, Query, By string
	Watch                     bool // SANset counts it in the background (docs/ai-duty.md)
}

// SampleViews are the demo's three team views: slow VMs, unused LUNs by
// size, and reclaim candidates that are safe now.
func (e *Estate) SampleViews() []SampleView {
	return []SampleView{
		{ID: "demo-view-slow", Name: "Slow VMs, slowest first", Path: "/vms", Query: "slow=1&sort=-lat", By: "d.cohen"},
		{ID: "demo-view-unused", Name: "Unused LUNs", Path: "/luns", Query: "kind=unused", By: "m.levi", Watch: true},
		{ID: "demo-view-reclaim", Name: "Safe to reclaim", Path: "/reclaim", Query: "safe=1", By: "d.cohen", Watch: true},
	}
}
