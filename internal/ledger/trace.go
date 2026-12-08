package ledger

import (
	"cmp"
	"fmt"
	"slices"
)

// TraceNode is one lot or memory in a Trace: what Get returns for it
// (legs, source type, state, and the text unless erased or expired).
type TraceNode struct {
	Item
}

// Trace answers "where does this come from?": a lot or memory and every
// lot and memory it was built on, through any leg, down to the lots.
//
// Each node is listed once, even when several memories share it (a
// diamond), and legs refer to their parents by id. So a Trace is the
// family tree above one node as a graph, never an expanded tree, which
// could grow exponentially with shared ancestors.
type Trace struct {
	Root  ID
	Nodes []TraceNode // in id order: parents before children, Root last
}

// Node returns the node with this id, if it is in the trace.
func (t Trace) Node(id ID) (TraceNode, bool) {
	i, ok := slices.BinarySearchFunc(t.Nodes, id, func(n TraceNode, id ID) int { return cmp.Compare(n.ID, id) })
	if !ok {
		return TraceNode{}, false
	}
	return t.Nodes[i], true
}

// Trace returns id and everything it was built on. It only reads: the
// structure comes from memory, the text and source types from disk.
//
// The structural section is never redacted, so a trace still shows where
// an erased memory came from, but never its text: an erased record has
// none left to read.
func (l *Ledger) Trace(id ID) (Trace, error) {
	l.mu.RLock()
	if !l.st.isLotOrMemory(id) {
		l.mu.RUnlock()
		return Trace{}, fmt.Errorf("%w: %d", ErrUnknownID, id)
	}
	ids := l.st.ancestry(id)
	l.mu.RUnlock()

	// Each node as Get reads it, outside mu, so a slow disk never holds up
	// writers. An erase may land in between; the disk wins, as for Get.
	nodes := make([]TraceNode, len(ids))
	for i, x := range ids {
		it, err := l.Get(x)
		if err != nil {
			return Trace{}, err
		}
		nodes[i] = TraceNode{Item: it}
	}
	return Trace{Root: id, Nodes: nodes}, nil
}

// ancestry returns id and the ids of every lot or memory above it, each
// once, in id order.
//
// It walks UP the parent lists (the opposite of recall, which walks down
// the child links) with a stack, never recursion. The seen set is what
// keeps a shared ancestor to one visit: without it, a chain of n diamonds
// would be walked along 2^n paths. Loops cannot happen, since every parent
// has a smaller id than its child, but seen would stop one anyway.
func (s *state) ancestry(id ID) []ID {
	out := []ID{}
	seen := map[ID]bool{id: true}
	stack := []ID{id}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, x)
		for _, leg := range s.node(x).legs {
			for _, p := range leg.parents {
				if !seen[p] {
					seen[p] = true
					stack = append(stack, p)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}
