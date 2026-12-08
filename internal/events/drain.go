package events

// Drain (He et al., ICWS 2017; Drain3 by logpai) groups log lines into
// templates: lines are masked (numbers, hex, device IDs, WWNs, IPs, paths),
// split into tokens and routed down a fixed-depth tree by token count and
// first tokens; inside a leaf a line joins the most similar template when at
// least Sim of its tokens match, and the differing tokens become <*>.
//
// SANset mines the last 24 hours against the 7 days before them, per source
// type, and lists only templates that are new or far above their usual rate
// (patterns.go). Plain Go, no model: the model only labels what this finds.

import (
	"regexp"
	"strings"
)

const wild = "<*>"

var masks = []struct {
	re  *regexp.Regexp
	rep string
}{
	{regexp.MustCompile(`(?i)\b(naa|eui)\.[0-9a-f]{8,32}\b`), "<DEV>"},
	{regexp.MustCompile(`\bvmhba\d+:C\d+:T\d+:L\d+\b`), "<PATH>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{2}(:[0-9a-f]{2}){7}\b`), "<WWN>"},
	{regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`), "<IP>"},
	{regexp.MustCompile(`(?i)\b0x[0-9a-f]+\b`), "<HEX>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "<UUID>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{8}(-[0-9a-f]{4}-[0-9a-f]{12})?\b`), "<UUID>"}, // VMFS volume ids
	{regexp.MustCompile(`\b\d+(\.\d+)?\b`), "<NUM>"},
}

// reStatusKey finds the SCSI status of a failed command, in a raw line
// (H:0x0 D:0x28) or one protected before collapse_nums (H:sc0 D:sc28).
var reStatusKey = regexp.MustCompile(`\bH:(?:0x|sc)([0-9a-f]+) D:(?:0x|sc)([0-9a-f]+)`)

// statusKey is the SCSI status as one routing token: QUEUE FULL and aborts
// share every other word of the NMP line, so the status alone keeps them apart.
func statusKey(msg string) string {
	m := reStatusKey.FindStringSubmatch(msg)
	if m == nil {
		return ""
	}
	return keyMark + "H:0x" + m[1] + "/D:0x" + m[2]
}

const keyMark = "§"

// Mask replaces the variable parts of a log line with placeholders.
func Mask(msg string) string {
	msg = strings.ReplaceAll(msg, "<N>", "<NUM>") // VictoriaLogs collapse_nums
	msg = ProtectStatus(msg)                      // keep H:0x0 D:0x28 P:0x0 as it is
	for _, m := range masks {
		msg = m.re.ReplaceAllString(msg, m.rep)
	}
	return reProtected.ReplaceAllString(msg, "$1:0x")
}

// Drain is one template tree. Not safe for concurrent use.
type Drain struct {
	Depth    int     // tree depth including the length level; default 4
	Sim      float64 // similarity threshold; default 0.4
	MaxChild int     // children per node before tokens go to <*>; default 100
	root     map[int]*node
	Clusters []*Cluster
}

// Cluster is one template and what it saw.
type Cluster struct {
	ID      int
	Tokens  []string
	Hits    int
	Samples []string // first raw lines, at most 3
}

// Template is the cluster's tokens as one line.
func (c *Cluster) Template() string {
	t := c.Tokens
	if len(t) > 0 && strings.HasPrefix(t[0], keyMark) {
		t = t[1:]
	}
	return strings.Join(t, " ")
}

type node struct {
	kids     map[string]*node
	clusters []*Cluster
}

// NewDrain is a tree with Drain3's defaults.
func NewDrain() *Drain {
	return &Drain{Depth: 4, Sim: 0.4, MaxChild: 100, root: map[int]*node{}}
}

func tokens(msg string) []string {
	t := strings.Fields(Mask(msg))
	if k := statusKey(msg); k != "" && len(t) > 0 {
		t = append([]string{k}, t...)
	}
	return t
}

func hasDigit(s string) bool {
	return strings.ContainsAny(s, "0123456789")
}

// Add puts a line (seen hits times) into the tree and returns its cluster.
func (d *Drain) Add(msg string, hits int, raw string) *Cluster {
	tok := tokens(msg)
	if len(tok) == 0 {
		return nil
	}
	leaf := d.leaf(tok, true)
	c := d.best(leaf.clusters, tok)
	if c == nil {
		c = &Cluster{ID: len(d.Clusters) + 1, Tokens: tok}
		d.Clusters = append(d.Clusters, c)
		leaf.clusters = append(leaf.clusters, c)
	} else {
		for i := range c.Tokens {
			if c.Tokens[i] != tok[i] {
				c.Tokens[i] = wild
			}
		}
	}
	c.Hits += max(hits, 1)
	if len(c.Samples) < 3 {
		if raw == "" {
			raw = msg
		}
		c.Samples = append(c.Samples, raw)
	}
	return c
}

// Match finds the cluster a line belongs to, without changing the tree.
func (d *Drain) Match(msg string) *Cluster {
	tok := tokens(msg)
	if len(tok) == 0 {
		return nil
	}
	leaf := d.leaf(tok, false)
	if leaf == nil {
		return nil
	}
	return d.best(leaf.clusters, tok)
}

func (d *Drain) leaf(tok []string, create bool) *node {
	if d.root == nil {
		d.root = map[int]*node{}
	}
	n := d.root[len(tok)]
	if n == nil {
		if !create {
			return nil
		}
		n = &node{kids: map[string]*node{}}
		d.root[len(tok)] = n
	}
	depth := max(d.Depth, 3) - 2
	for i := 0; i < depth && i < len(tok); i++ {
		key := tok[i]
		if !strings.HasPrefix(key, keyMark) && (hasDigit(key) || strings.HasPrefix(key, "<")) {
			key = wild
		}
		if k := n.kids[key]; k != nil {
			n = k
			continue
		}
		if !create {
			if w := n.kids[wild]; w != nil {
				n = w
				continue
			}
			return nil
		}
		if len(n.kids) >= max(d.MaxChild, 2)-1 {
			key = wild
		}
		k := n.kids[key]
		if k == nil {
			k = &node{kids: map[string]*node{}}
			n.kids[key] = k
		}
		n = k
	}
	return n
}

func (d *Drain) best(cs []*Cluster, tok []string) *Cluster {
	var best *Cluster
	bestSim, bestWild := -1.0, -1
	for _, c := range cs {
		if len(c.Tokens) != len(tok) {
			continue
		}
		same, wilds := 0, 0
		for i, t := range c.Tokens {
			if t == wild {
				wilds++
			} else if t == tok[i] {
				same++
			}
		}
		sim := float64(same+wilds) / float64(len(tok))
		if sim > bestSim || (sim == bestSim && wilds > bestWild) {
			best, bestSim, bestWild = c, sim, wilds
		}
	}
	thr := d.Sim
	if thr == 0 {
		thr = 0.4
	}
	if best == nil || bestSim < thr {
		return nil
	}
	return best
}
