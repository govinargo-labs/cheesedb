package ledger

import (
	"fmt"
	"sort"
	"sync"

	"github.com/govinargo-labs/cheesedb/internal/record"
)

// Filter narrows a search or a list beyond places. Each field that is set
// must match; the zero Filter matches everything. There are no operators
// on purpose: a model fills in a few plain fields, not a query language.
type Filter struct {
	// Since and Until keep what was written at or after Since and before
	// Until, in unix milliseconds; 0 = no limit.
	Since, Until int64
	// SourceType keeps lots of this source type and the memories learned
	// from one, through any leg.
	SourceType string
	// From keeps this lot or memory and everything learned from it,
	// through any leg.
	From ID
}

func (f Filter) zero() bool { return f == Filter{} }

// lotTypes caches each lot's source type, for SourceType filters. It is
// built on first use by reading the lot records, and catches up with new
// records on each later use, so an agent that never filters by source type
// pays nothing for it. Types are numbered, so the cache costs 2 bytes per
// record, not a string.
type lotTypes struct {
	mu    sync.Mutex
	names []string          // number -> source type; 0 is "not a lot"
	num   map[string]uint16 // source type -> number
	of    []uint16          // of[id-1]: the number of lot id's source type
}

// sourceTypes returns, by record id, the number of each lot's source type
// (0 for anything else) and the number of want (0 if no lot has it). It
// reads the lot records written since the last call.
func (l *Ledger) sourceTypes(want string) ([]uint16, uint16, error) {
	t := &l.types
	t.mu.Lock()
	defer t.mu.Unlock()
	l.mu.RLock()
	n := len(l.st.nodes)
	var lots []ID
	for id := len(t.of) + 1; id <= n; id++ {
		if l.st.node(ID(id)).kind == record.TypeLot {
			lots = append(lots, ID(id))
		}
	}
	l.mu.RUnlock()
	if t.num == nil {
		t.names, t.num = []string{""}, map[string]uint16{}
	}
	of := make([]uint16, n)
	copy(of, t.of)
	for _, id := range lots {
		r, err := l.log.Read(uint64(id))
		if err != nil {
			return nil, 0, err
		}
		_, st, err := decodeLot(r.Structure, id)
		if err != nil {
			return nil, 0, err
		}
		k, ok := t.num[st]
		if !ok {
			if len(t.names) > 0xffff {
				return nil, 0, fmt.Errorf("%w: more than 65,535 source types", ErrBadArgument)
			}
			k = uint16(len(t.names))
			t.names, t.num[st] = append(t.names, st), k
		}
		of[id-1] = k
	}
	t.of = of
	return of, t.num[want], nil
}

// writtenFrom returns the first record id written at or after ms (unix
// milliseconds), or n+1 if none of the first n is. Write times never go
// down along the log, so this is a binary search: about 20 reads at 1M
// records, and no write time is kept in memory.
func (l *Ledger) writtenFrom(ms int64, n int) (ID, error) {
	var err error
	i := sort.Search(n, func(i int) bool {
		if err != nil {
			return true
		}
		r, e := l.log.Read(uint64(i + 1))
		if e != nil {
			err = e
			return true
		}
		return r.Written >= ms
	})
	return ID(i + 1), err
}

// keep returns, by record id, which lots and memories pass places (as for
// inPlaces), have not expired, are not hidden as Outdated, and match f;
// nil means "everything" (no places, no expiring or outdated item, zero f).
func (l *Ledger) keep(places []string, f Filter) ([]bool, error) {
	all := len(places) == 0
	paths := make([][]string, 0, len(places))
	for _, p := range places {
		names, err := splitScope(p)
		if err != nil {
			return nil, err
		}
		all = all || len(names) == 0 // the root: everything
		paths = append(paths, names)
	}
	if f.Since < 0 || f.Until < 0 {
		return nil, fmt.Errorf("%w: a time before 1970", ErrBadArgument)
	}

	// The disk reads first, without holding mu.
	l.mu.RLock()
	n := len(l.st.nodes)
	if f.From != 0 && !l.st.isLotOrMemory(f.From) {
		l.mu.RUnlock()
		return nil, fmt.Errorf("%w: %d", ErrUnknownID, f.From)
	}
	none := all && !l.st.expiring && len(l.st.outdated) == 0 && f.zero()
	l.mu.RUnlock()
	if none {
		return nil, nil
	}
	lo, hi := ID(1), ID(n+1)
	var err error
	if f.Since != 0 {
		if lo, err = l.writtenFrom(f.Since, n); err != nil {
			return nil, err
		}
	}
	if f.Until != 0 {
		if hi, err = l.writtenFrom(f.Until, n); err != nil {
			return nil, err
		}
	}
	var types []uint16
	var want uint16
	if f.SourceType != "" {
		if types, want, err = l.sourceTypes(f.SourceType); err != nil {
			return nil, err
		}
	}

	l.mu.RLock()
	defer l.mu.RUnlock()
	now := nowSec()
	in := l.st.inPlaces(paths, all, now)
	for t := range l.st.outdated {
		if int(t) < len(in) && l.st.hidden(t, now) {
			in[t] = false
		}
	}
	for id := ID(1); id <= ID(n); id++ {
		if id < lo || id >= hi {
			in[id] = false
		}
	}
	for id := ID(n) + 1; id < ID(len(in)); id++ {
		in[id] = false // written after the reads above: not covered by them
	}
	if f.From != 0 {
		filterTo(in, l.st.descendants(f.From))
	}
	if f.SourceType != "" {
		// Only lots in places count: a hidden lot's source type would
		// otherwise be guessable by filtering for it.
		var seen []bool
		if !all {
			seen = l.st.inPlaces(paths, false, 0) // 0: expired lots still count
		}
		filterTo(in, l.st.learnedFrom(types, want, n, seen))
	}
	return in, nil
}

// filterTo clears in[id] wherever ok[id] is false.
func filterTo(in, ok []bool) {
	for id := range in {
		if id >= len(ok) || !ok[id] {
			in[id] = false
		}
	}
}

// descendants returns, by record id, root and everything below it through
// any leg, dead or alive (the caller filters liveness). The walk is a
// queue, like recall's.
func (s *state) descendants(root ID) []bool {
	below := make([]bool, len(s.nodes)+1)
	below[root] = true
	queue := []ID{root}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, ref := range s.node(x).children {
			if !below[ref.child] {
				below[ref.child] = true
				queue = append(queue, ref.child)
			}
		}
	}
	return below
}

// learnedFrom returns, by record id, the lots whose source type is number
// want (in types) and every memory with one of them in its ancestry. Only
// lots in seen count (nil: all). One pass in id order: parents always come
// before their children.
func (s *state) learnedFrom(types []uint16, want uint16, n int, seen []bool) []bool {
	from := make([]bool, len(s.nodes)+1)
	if want == 0 {
		return from // no lot has that type
	}
	for i := 0; i < n; i++ {
		id, nd := ID(i+1), &s.nodes[i]
		switch nd.kind {
		case record.TypeLot:
			from[id] = types[i] == want && (seen == nil || seen[id])
		case record.TypeMemory:
			for _, l := range nd.legs {
				for _, p := range l.parents {
					from[id] = from[id] || from[p]
				}
			}
		}
	}
	return from
}
