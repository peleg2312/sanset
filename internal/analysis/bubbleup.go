package analysis

import (
	"math"
	"sort"
)

// BubbleUp: what do the slow VMs share? Every VM carries a set of path
// attribute values (its vCenter, cluster, host, fabric switches, array,
// director, front-end ports, storage group, pool...). For each value, compare
// the share of slow VMs that have it with the share of all VMs that do. A
// value most slow VMs share and few VMs overall have is where to look.

// AttrIndex is every VM's attribute values, as small integers so the
// estate-wide count is a few million additions at most.
type AttrIndex struct {
	Kinds  []string  // attribute kinds, by id
	Values []string  // attribute values, by id ("000197900123 FA-1D")
	KindOf []int32   // value id -> kind id
	Items  []string  // item keys (VM vc/name), by id
	Attrs  [][]int32 // item id -> its value ids (no repeats)
	Count  []int32   // value id -> items that have it
	byItem map[string]int32
}

// AttrBuilder collects items and their attribute values.
type AttrBuilder struct {
	ix      AttrIndex
	kindID  map[string]int32
	valueID map[[2]string]int32
}

// NewAttrBuilder starts an empty index.
func NewAttrBuilder() *AttrBuilder {
	return &AttrBuilder{kindID: map[string]int32{}, valueID: map[[2]string]int32{}, ix: AttrIndex{byItem: map[string]int32{}}}
}

// Item returns the id of an item, adding it when new.
func (b *AttrBuilder) Item(key string) int32 {
	if id, ok := b.ix.byItem[key]; ok {
		return id
	}
	id := int32(len(b.ix.Items))
	b.ix.Items = append(b.ix.Items, key)
	b.ix.Attrs = append(b.ix.Attrs, nil)
	b.ix.byItem[key] = id
	return id
}

// Value returns the id of an attribute value, adding it when new.
func (b *AttrBuilder) Value(kind, value string) int32 {
	k := [2]string{kind, value}
	if id, ok := b.valueID[k]; ok {
		return id
	}
	kid, ok := b.kindID[kind]
	if !ok {
		kid = int32(len(b.ix.Kinds))
		b.ix.Kinds = append(b.ix.Kinds, kind)
		b.kindID[kind] = kid
	}
	id := int32(len(b.ix.Values))
	b.ix.Values = append(b.ix.Values, value)
	b.ix.KindOf = append(b.ix.KindOf, kid)
	b.ix.Count = append(b.ix.Count, 0)
	b.valueID[k] = id
	return id
}

// Add gives item the value (kind, value); repeats are ignored.
func (b *AttrBuilder) Add(item int32, kind, value string) {
	if value == "" {
		return
	}
	v := b.Value(kind, value)
	for _, x := range b.ix.Attrs[item] {
		if x == v {
			return
		}
	}
	b.ix.Attrs[item] = append(b.ix.Attrs[item], v)
	b.ix.Count[v]++
}

// Build returns the finished index.
func (b *AttrBuilder) Build() *AttrIndex { ix := b.ix; return &ix }

// ItemID is the id of an item key, or -1.
func (ix *AttrIndex) ItemID(key string) int32 {
	if id, ok := ix.byItem[key]; ok {
		return id
	}
	return -1
}

// Lift is one attribute value and how much more common it is among the slow items.
type Lift struct {
	Kind, Value string
	Slow        int     // slow items with it
	All         int     // items with it
	SlowPct     float64 // % of the slow items with it
	AllPct      float64 // % of all items with it
	Lift        float64 // SlowPct / AllPct
	// SlowOfIt is the % of the items with it that are slow.
	SlowOfIt float64
	// Same lists other values with exactly the same VMs (fabric A and B
	// of every host, a cluster and its only storage group): one finding.
	Same []string `json:",omitempty"`
}

// BubbleOpts are the floors that keep noise out.
type BubbleOpts struct {
	MinSlow    int     // at least this many slow items share it (default 3)
	MinSlowPct float64 // and at least this % of the slow items (default 20)
	MinLift    float64 // and at least this lift (default 2)
	Top        int     // at most this many (default 10; 0 = default)
	PerKind    int     // at most this many per kind (default 3)
}

// BubbleResult is the answer.
type BubbleResult struct {
	SlowItems, AllItems int
	Unknown             int // slow keys not in the index (not in the topology)
	Lifts               []Lift
}

// BubbleUp ranks attribute values by how much more the slow items share them
// than all items do. The score is the difference in share (points), the way
// BubbleUp tools rank it: a value 80% of slow VMs and 3% of all VMs have
// scores 77, above one 10% vs 0.1% (lift 100 but few VMs). Ties go to lift.
func (ix *AttrIndex) BubbleUp(slow []string, o BubbleOpts) BubbleResult {
	if o.MinSlow == 0 {
		o.MinSlow = 3
	}
	if o.MinSlowPct == 0 {
		o.MinSlowPct = 20
	}
	if o.MinLift == 0 {
		o.MinLift = 2
	}
	if o.Top == 0 {
		o.Top = 10
	}
	if o.PerKind == 0 {
		o.PerKind = 3
	}
	res := BubbleResult{AllItems: len(ix.Items)}
	cnt := make([]int32, len(ix.Values))
	seen := make(map[int32]bool, len(slow))
	for _, k := range slow {
		id, ok := ix.byItem[k]
		if !ok {
			res.Unknown++
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		res.SlowItems++
		for _, v := range ix.Attrs[id] {
			cnt[v]++
		}
	}
	if res.SlowItems == 0 || res.AllItems == 0 {
		return res
	}
	var all []Lift
	for v, c := range cnt {
		if int(c) < o.MinSlow {
			continue
		}
		l := Lift{Kind: ix.Kinds[ix.KindOf[v]], Value: ix.Values[v], Slow: int(c), All: int(ix.Count[v])}
		l.SlowPct = 100 * float64(c) / float64(res.SlowItems)
		l.AllPct = 100 * float64(l.All) / float64(res.AllItems)
		l.SlowOfIt = 100 * float64(c) / float64(l.All)
		if l.AllPct > 0 {
			l.Lift = l.SlowPct / l.AllPct
		}
		if l.SlowPct < o.MinSlowPct || l.Lift < o.MinLift {
			continue
		}
		all = append(all, l)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		da, db := a.SlowPct-a.AllPct, b.SlowPct-b.AllPct
		if math.Abs(da-db) > 1e-9 {
			return da > db
		}
		if a.Lift != b.Lift {
			return a.Lift > b.Lift
		}
		return a.Kind+a.Value < b.Kind+b.Value
	})
	// Values with exactly the same items fold into the first (best ranked):
	// a signature of the slow items and the overall count tells them apart.
	if len(all) > 64 {
		all = all[:64]
	}
	sig := map[uint64]int{} // signature -> index in kept
	var kept []Lift
	sigs := make([]uint64, len(all))
	want := map[int32]int{}
	vid := map[[2]string]int32{}
	for v := range ix.Values {
		vid[[2]string{ix.Kinds[ix.KindOf[v]], ix.Values[v]}] = int32(v)
	}
	for i, l := range all {
		want[vid[[2]string{l.Kind, l.Value}]] = i
	}
	for id := range seen {
		h := uint64(id)*0x9E3779B97F4A7C15 + 1
		for _, v := range ix.Attrs[id] {
			if i, ok := want[v]; ok {
				sigs[i] += h * (h >> 7)
			}
		}
	}
	for i, l := range all {
		s := sigs[i] ^ uint64(l.All)<<1
		if j, ok := sig[s]; ok {
			kept[j].Same = append(kept[j].Same, l.Kind+" "+l.Value)
			continue
		}
		sig[s] = len(kept)
		kept = append(kept, l)
	}
	all = kept
	per := map[string]int{}
	for _, l := range all {
		if per[l.Kind] >= o.PerKind {
			continue
		}
		per[l.Kind]++
		res.Lifts = append(res.Lifts, l)
		if len(res.Lifts) >= o.Top {
			break
		}
	}
	return res
}

// Restrict is the index of the items for which keep is true, with the counts
// worked out again: "what do the slow VMs share" at one site compares them
// with that site's VMs, not the whole estate's.
func (ix *AttrIndex) Restrict(keep func(item string) bool) *AttrIndex {
	out := &AttrIndex{Kinds: ix.Kinds, Values: ix.Values, KindOf: ix.KindOf, Count: make([]int32, len(ix.Values)), byItem: map[string]int32{}}
	for id, k := range ix.Items {
		if !keep(k) {
			continue
		}
		n := int32(len(out.Items))
		out.Items = append(out.Items, k)
		out.Attrs = append(out.Attrs, ix.Attrs[id])
		out.byItem[k] = n
		for _, v := range ix.Attrs[id] {
			out.Count[v]++
		}
	}
	return out
}
