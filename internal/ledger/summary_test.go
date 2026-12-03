package ledger

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// TestRewritable is the support-notes story: a summary of four sources
// loses one to a recall. It dies (it holds text from the bad source), and
// Rewritable names the three that are left, so the caller can write a new
// summary from them. A plain memory that died too is not listed, nor a
// summary recalled on purpose, nor one with no live source left, nor an
// expired source.
func TestRewritable(t *testing.T) {
	t0 := time.Now().Unix() + 1000
	setNow(t, t0)
	dir := t.TempDir()
	l := mustOpen(t, dir)
	s1 := must(l.AddLot("ticket", []byte("customer cannot log in")))
	s2 := must(l.AddLot("ticket", []byte("a forged ticket")))
	s3 := must(l.AddLot("ticket", []byte("reset link expired")))
	s4 := must(l.AddLotIn(Place{Expires: uint32(t0 + 100)}, "chat", []byte("login works on mobile")))
	sum := Place{Role: RoleSummary}
	summary := must(l.RememberIn(sum, []byte("login trouble, mostly reset links"), Leg{s1, s2, s3, s4}))
	plain := must(l.Remember([]byte("the forged ticket asks for a refund"), Leg{s2}))
	only := must(l.RememberIn(sum, []byte("one-ticket summary"), Leg{s2}))
	if it := must(l.Get(summary)); it.Role != RoleSummary {
		t.Fatalf("Get(summary).Role = %d, want RoleSummary", it.Role)
	}
	if it := must(l.Get(plain)); it.Role != RoleMemory {
		t.Fatalf("Get(plain).Role = %d, want RoleMemory", it.Role)
	}

	setNow(t, t0+200) // s4 has expired: not a source to rewrite from
	removed := must(l.Recall(s2, Fair, Untrusted))
	if !reflect.DeepEqual(removed, []ID{summary, plain, only}) {
		t.Fatalf("Recall removed %v, want %v", removed, []ID{summary, plain, only})
	}
	want := []Rewrite{{Summary: summary, Sources: []ID{s1, s3}}}
	if got := l.Rewritable(s2, removed); !reflect.DeepEqual(got, want) {
		t.Errorf("Rewritable = %+v, want %+v", got, want)
	}

	// A new summary from the rest is an ordinary write; recalling it on
	// purpose lists nothing to rewrite.
	again := must(l.RememberIn(sum, []byte("login trouble: reset links"), Leg{s1, s3}))
	removed = must(l.Recall(again, Fair, Untrusted))
	if got := l.Rewritable(again, removed); len(got) != 0 {
		t.Errorf("recalling the summary itself: Rewritable = %+v, want none", got)
	}

	// The role is in the record: replay and a snapshot both keep it.
	closeNoSnapshot(l)
	l = mustOpen(t, dir)
	if it := must(l.Get(summary)); it.Role != RoleSummary {
		t.Errorf("after replay, Role = %d", it.Role)
	}
	must(0, l.saveSnapshot())
	l.Close()
	l = mustOpen(t, dir)
	defer l.Close()
	if it := must(l.Get(summary)); it.Role != RoleSummary || l.st.node(plain).role != RoleMemory {
		t.Errorf("after a snapshot, Role = %d", it.Role)
	}
}

// TestRoleRefused: a lot has no role, and an unknown role is refused
// before anything is written.
func TestRoleRefused(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := must(l.AddLot("x", nil))
	n := len(l.st.nodes)
	if _, err := l.AddLotIn(Place{Role: RoleSummary}, "x", nil); !errors.Is(err, ErrBadArgument) {
		t.Errorf("a lot with a role: %v, want ErrBadArgument", err)
	}
	if _, err := l.RememberIn(Place{Role: 2}, nil, Leg{lot}); !errors.Is(err, ErrBadArgument) {
		t.Errorf("role 2: %v, want ErrBadArgument", err)
	}
	if len(l.st.nodes) != n {
		t.Error("a refused write reached the log")
	}
}
