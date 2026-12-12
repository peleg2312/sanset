package api

import (
	"sync/atomic"

	"github.com/peleg2312/sanset/internal/topology"
)

// Datastore capacity as vSphere sees it (docs/vsphere-facts.md). With a
// vCenter source the datastore rows of the capacity search show used as
// capacity minus vSphere's free space, the free space itself, and thin
// provisioning (provisioned, overcommit); what the array holds for the LUN
// stays beside it (ArrayUsed). A LUN holding much more than VMFS uses is
// space UNMAP has not given back. Without vSphere's numbers the rows stay
// as before: used is what the array holds, free is "–" (not read).

// capOvercommit is the overcommit line of the "overcommit" state filter
// (provisioned / capacity), from the snapshot the index was built from.
var capOvercommit atomic.Value

func init() { capOvercommit.Store(float64(topology.DefaultOvercommitPct) / 100) }

// dsAgg sums a datastore cluster's members.
type dsAgg struct {
	n, vsN, provN   int
	used, free, arr float64
	arrN            int
	prov            float64
}

// vsDatastore puts vSphere's numbers on one datastore row.
func vsDatastore(r *CapRow, d topology.CapDatastore) {
	r.vs = &dsAgg{}
	if d.Space == nil || d.Space.Free == nil || d.Size <= 0 {
		return
	}
	r.ArrayUsed = r.Used
	used := float64(d.Size - *d.Space.Free)
	r.Used, r.Free, r.UsedBy = fp(max(used, 0)), fp(float64(*d.Space.Free)), "vsphere"
	r.Pct = pct(r.Used, r.Size)
	if p := d.Space.Provisioned(d.Size); p != nil {
		r.Provisioned, r.Overcommit = fp(float64(*p)), fp(float64(*p)/float64(d.Size))
	}
}

// vsClusterAdd adds one member to its datastore cluster row.
func vsClusterAdd(c *CapRow, r *CapRow) {
	if c.vs == nil {
		c.vs = &dsAgg{}
	}
	a := c.vs
	a.n++
	arr := r.Used
	if r.UsedBy == "vsphere" {
		a.vsN++
		a.used += *r.Used
		a.free += *r.Free
		arr = r.ArrayUsed
		if r.Provisioned != nil {
			a.provN++
			a.prov += *r.Provisioned
		}
	}
	if arr != nil {
		a.arrN++
		a.arr += *arr
	}
}

// vsClusterEnd sets the cluster row's numbers: vSphere's when every member
// has them, else the array's as before (free not read).
func vsClusterEnd(c *CapRow) {
	a := c.vs
	if a == nil || a.n == 0 || a.vsN == 0 {
		return
	}
	if a.vsN < a.n { // some members with vSphere numbers, some without: the array's for all
		c.Used = nil
		if a.arrN > 0 {
			c.Used = fp(a.arr)
		}
		return
	}
	c.Used, c.Free, c.UsedBy = fp(a.used), fp(a.free), "vsphere"
	c.ArrayUsed = nil
	if a.arrN == a.n {
		c.ArrayUsed = fp(a.arr)
	}
	if a.provN == a.n && c.Size > 0 {
		c.Provisioned, c.Overcommit = fp(a.prov), fp(a.prov/float64(c.Size))
	}
}
