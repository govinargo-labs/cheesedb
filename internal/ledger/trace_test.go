package ledger

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/govinargo-labs/cheesedb/internal/record"
)

// traceIDs returns the ids in a trace, in its order.
func traceIDs(t Trace) []ID {
	var ids []ID
	for _, n := range t.Nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// A chain of five memories on one lot: the trace of the last one reaches
// every level down to the lot, with each memory's single leg.
func TestTraceChain(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := must(l.AddLot("email", []byte("hall seats 180")))
	prev := lot
	for _, text := range []string{"m1", "m2", "m3", "m4", "m5"} {
		prev = must(l.Remember([]byte(text), Leg{prev}))
	}

	tr := must(l.Trace(prev))
	if tr.Root != prev || !slices.Equal(traceIDs(tr), []ID{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("trace of %d = %v", prev, traceIDs(tr))
	}
	got := tr.Nodes[0]
	if got.Kind != record.TypeLot || got.SourceType != "email" || string(got.Data) != "hall seats 180" || got.Legs != nil || !got.Alive {
		t.Errorf("lot node = %+v", got)
	}
	for _, n := range tr.Nodes[1:] {
		if n.Kind != record.TypeMemory || !reflect.DeepEqual(n.Legs, []Leg{{n.ID - 1}}) {
			t.Errorf("memory %d: kind %d, legs %v, want [[%d]]", n.ID, n.Kind, n.Legs, n.ID-1)
		}
	}
}

// The reference example: M3 needs M1 AND M2 (one leg of two), and M1 was
// learned from A OR B (two legs). Recall of C kills M2 and M3, and the
// trace shows it while keeping the structure.
func TestTraceLegs(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	r := buildRef(t, l)
	must(l.Recall(r.c, Fair, Untrusted))

	tr := must(l.Trace(r.m3))
	if !slices.Equal(traceIDs(tr), []ID{r.a, r.b, r.c, r.m1, r.m2, r.m3}) {
		t.Fatalf("trace = %v", traceIDs(tr))
	}
	want := map[ID]struct {
		legs  []Leg
		alive bool
	}{
		r.m3: {[]Leg{{r.m1, r.m2}}, false},
		r.m1: {[]Leg{{r.a}, {r.b}}, true},
		r.m2: {[]Leg{{r.c}}, false},
		r.c:  {nil, false},
	}
	for id, w := range want {
		n, ok := tr.Node(id)
		if !ok || !reflect.DeepEqual(n.Legs, w.legs) || n.Alive != w.alive {
			t.Errorf("node %d = %+v, want legs %v alive %v", id, n, w.legs, w.alive)
		}
	}
	// Untrusted keeps the text on disk; the library returns it, like Get.
	if n, _ := tr.Node(r.c); string(n.Data) != "Pune: rain" || n.Redacted {
		t.Errorf("recalled but not erased lot = %+v", n)
	}
}

// After an erase, the trace still shows the whole structure, but none of
// the erased text, also after a reopen (the structure comes from replay).
func TestTraceAfterErase(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	lot := must(l.AddLot("email", []byte("IBAN PT50 7731")))
	m1 := must(l.Remember([]byte("the IBAN is PT50 7731"), Leg{lot}))
	m2 := must(l.Remember([]byte("pay to PT50 7731"), Leg{m1}))
	before := must(l.Trace(m2))
	must(l.Recall(lot, Fair, Erase))

	check := func(when string, tr Trace) {
		t.Helper()
		for i, n := range tr.Nodes {
			if n.Data != nil || !n.Redacted || n.Alive {
				t.Errorf("%s: node %d = %+v, want dead, redacted, no data", when, n.ID, n)
			}
			if b := before.Nodes[i]; n.ID != b.ID || n.Kind != b.Kind || n.SourceType != b.SourceType || !reflect.DeepEqual(n.Legs, b.Legs) {
				t.Errorf("%s: structure of %d changed: %+v, was %+v", when, n.ID, n, b)
			}
		}
	}
	check("live", must(l.Trace(m2)))
	l.Close()
	l = mustOpen(t, dir)
	defer l.Close()
	check("after reopen", must(l.Trace(m2)))
}

// Thirty diamonds in a row: each memory has two legs, through two memories
// that share the one below. Each node must be visited once. Without the
// seen set the walk would follow 2^30 paths and never finish.
func TestTraceDiamonds(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	bottom := must(l.AddLot("email", []byte("x")))
	for range 30 {
		left := must(l.Remember([]byte("left"), Leg{bottom}))
		right := must(l.Remember([]byte("right"), Leg{bottom}))
		bottom = must(l.Remember([]byte("join"), Leg{left}, Leg{right}))
	}
	tr := must(l.Trace(bottom))
	if len(tr.Nodes) != 91 || tr.Root != bottom { // 1 lot + 30 * 3 memories
		t.Fatalf("got %d nodes, want 91", len(tr.Nodes))
	}
	for i := 1; i < len(tr.Nodes); i++ {
		if tr.Nodes[i].ID <= tr.Nodes[i-1].ID {
			t.Fatalf("ids not in order or repeated: %v", traceIDs(tr))
		}
	}
}

// A lot is a one-node trace; ids that are not lots or memories are errors.
func TestTraceLotAndUnknown(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := must(l.AddLot("email", []byte("x")))
	m := must(l.Remember([]byte("y"), Leg{lot}))
	rec := m + 1
	must(l.Recall(m, Fair, Untrusted)) // record rec is a RECALL

	if tr := must(l.Trace(lot)); !slices.Equal(traceIDs(tr), []ID{lot}) {
		t.Errorf("trace of a lot = %v, want just [%d]", traceIDs(tr), lot)
	}
	for _, id := range []ID{0, rec, 99} {
		if _, err := l.Trace(id); !errors.Is(err, ErrUnknownID) {
			t.Errorf("Trace(%d) = %v, want ErrUnknownID", id, err)
		}
	}
}

// The legs in a trace are copies: changing them must not change the
// ledger.
func TestTraceLegsAreCopies(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := must(l.AddLot("email", []byte("x")))
	m := must(l.Remember([]byte("y"), Leg{lot}))
	tr := must(l.Trace(m))
	tr.Nodes[1].Legs[0][0] = 99
	if n, _ := must(l.Trace(m)).Node(m); !reflect.DeepEqual(n.Legs, []Leg{{lot}}) {
		t.Fatalf("changing a returned leg changed the ledger: %v", n.Legs)
	}
}
