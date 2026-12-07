package cheesedb_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/govinargo-labs/cheesedb"
)

// TestEmbedOnlyOwnScope: a cited scope is read only, vectors included.
// Acme cites the shared policies but cannot replace a policy's vector,
// which every other tenant searches.
func TestEmbedOnlyOwnScope(t *testing.T) {
	root := openRoot(t)
	must(0, root.CreateScope("acme", cheesedb.ScopeTenant))
	must(0, root.CreateScope("policies", cheesedb.ScopeShared))
	must(0, root.CreateIndex("default", 8, ""))
	pol := must(scoped(t, root, "policies").AddLot("doc", []byte("refunds within 30 days")))
	acme := scoped(t, root, "acme", "policies")
	own := must(acme.AddLot("email", []byte("acme invoice")))

	if err := acme.Embed("default", pol, vec(pol)); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("Embed of a cited item = %v, want ErrUnknownID", err)
	}
	err := acme.EmbedBatch("default", []cheesedb.Embedding{{ID: own, Vector: vec(own)}, {ID: pol, Vector: vec(pol)}})
	if !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("EmbedBatch with a cited item = %v, want ErrUnknownID", err)
	}
	if err := acme.Embed("default", own, vec(own)); err != nil {
		t.Errorf("Embed of its own item: %v", err)
	}
}

// TestRecallCountsElsewhere: a recall from a plain scope also removes
// what another scope built on the target. The handle is not told which,
// but it is told how many, so a preview never says "nothing" falsely.
func TestRecallCountsElsewhere(t *testing.T) {
	root := openRoot(t)
	a := scoped(t, root, "team-a")
	lot := must(a.AddLot("chat", []byte("team a note")))
	mine := must(a.Remember([]byte("team a memory"), cheesedb.Leg{lot}))
	other := must(scoped(t, root, "team-b", "team-a").Remember([]byte("team b memory"), cheesedb.Leg{lot}))

	got := must(a.WouldRecallCount(lot, cheesedb.Fair))
	if !slices.Equal(got.Removed, []cheesedb.ID{mine}) || got.Elsewhere != 1 {
		t.Fatalf("WouldRecallCount = %+v, want [%d] and 1 elsewhere", got, mine)
	}
	if r := must(root.WouldRecallCount(lot, cheesedb.Fair)); r.Elsewhere != 0 || len(r.Removed) != 2 {
		t.Errorf("root WouldRecallCount = %+v, want both and 0 elsewhere", r)
	}
	done := must(a.RecallCount(lot, cheesedb.Fair, cheesedb.Erase))
	if !slices.Equal(done.Removed, []cheesedb.ID{mine}) || done.Elsewhere != 1 {
		t.Errorf("RecallCount = %+v, want [%d] and 1 elsewhere", done, mine)
	}
	if it := must(root.Get(other)); it.Alive {
		t.Errorf("team b's memory survived the recall")
	}
}

// TestCiteNeedsScope: cite without a scope would be the whole agent,
// with no limit at all, so it is refused.
func TestCiteNeedsScope(t *testing.T) {
	root := openRoot(t)
	if _, err := root.Scope("", "kb"); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf(`Scope("", "kb") = %v, want ErrBadArgument`, err)
	}
}

// TestSourceTypeSeesOnlyVisibleLots: filtering by source type must not
// tell a scoped handle the type of a source it cannot see.
func TestSourceTypeSeesOnlyVisibleLots(t *testing.T) {
	root := openRoot(t)
	secret := must(root.AddLot("hr-complaint", []byte("secret")))
	team := scoped(t, root, "team")
	chat := must(team.AddLot("chat", []byte("team chat")))
	m := must(scoped(t, root, "team", "").Remember([]byte("note"), cheesedb.Leg{secret, chat}))

	if ids := must(team.ActiveWhere(cheesedb.Filter{SourceType: "hr-complaint"})); len(ids) != 0 {
		t.Errorf("team filtering by a hidden source type got %v, want nothing", ids)
	}
	if ids := must(team.ActiveWhere(cheesedb.Filter{SourceType: "chat"})); !slices.Equal(ids, []cheesedb.ID{m}) {
		t.Errorf("team filtering by chat got %v, want [%d]", ids, m)
	}
	if ids := must(root.ActiveWhere(cheesedb.Filter{SourceType: "hr-complaint"})); !slices.Equal(ids, []cheesedb.ID{m}) {
		t.Errorf("root filtering by hr-complaint got %v, want [%d]", ids, m)
	}
}

// TestIndexCountsHiddenFromScopes: a vector count covers every scope, so
// a scoped handle gets the index without it.
func TestIndexCountsHiddenFromScopes(t *testing.T) {
	root := openRoot(t)
	must(0, root.CreateIndex("default", 8, "model"))
	lot := must(root.AddLot("doc", []byte("x")))
	must(0, root.Embed("default", lot, vec(lot)))
	infos := must(scoped(t, root, "team").Indexes())
	if len(infos) != 1 || infos[0].Label != "model" || infos[0].Vectors != 0 {
		t.Errorf("scoped Indexes = %+v, want the index with no count", infos)
	}
	if infos := must(root.Indexes()); infos[0].Vectors != 1 {
		t.Errorf("root Indexes counts %d vectors, want 1", infos[0].Vectors)
	}
}

// TestRecallWith: a recall approved from a preview removes exactly what the
// preview showed, or nothing. Another writer that makes something new
// depend on the target in between (a second request to a server) must not
// get it erased unseen.
func TestRecallWith(t *testing.T) {
	root := openRoot(t)
	lot := must(root.AddLot("chat", []byte("Alice studies at Oxford")))
	m1 := must(root.Remember([]byte("Alice is at Oxford"), cheesedb.Leg{lot}))
	preview := must(root.WouldRecallCount(lot, cheesedb.Fair))

	late := must(root.Remember([]byte("Alice lives in Oxford"), cheesedb.Leg{lot}))
	if _, err := root.RecallWith(lot, cheesedb.Fair, cheesedb.Erase, cheesedb.RecallOptions{Expect: &preview}); !errors.Is(err, cheesedb.ErrChanged) {
		t.Fatalf("RecallWith after a new dependant = %v, want ErrChanged", err)
	}
	for _, id := range []cheesedb.ID{lot, m1, late} {
		if it := must(root.Get(id)); !it.Alive {
			t.Fatalf("%d died, but RecallWith refused", id)
		}
	}

	preview = must(root.WouldRecallCount(lot, cheesedb.Fair))
	done, err := root.RecallWith(lot, cheesedb.Fair, cheesedb.Erase, cheesedb.RecallOptions{Expect: &preview})
	if err != nil || !slices.Equal(done.Removed, []cheesedb.ID{m1, late}) {
		t.Fatalf("RecallWith with a fresh preview = %+v, %v; want [%d %d]", done, err, m1, late)
	}
}

// TestRecallWithCountsElsewhere: for a scoped handle the check also covers
// how many memories outside its view would go, so a preview that said
// "nothing elsewhere" cannot approve a recall that removes another
// scope's memory.
func TestRecallWithCountsElsewhere(t *testing.T) {
	root := openRoot(t)
	a := scoped(t, root, "team-a")
	lot := must(a.AddLot("chat", []byte("team a note")))
	preview := must(a.WouldRecallCount(lot, cheesedb.Fair))
	other := must(scoped(t, root, "team-b", "team-a").Remember([]byte("team b memory"), cheesedb.Leg{lot}))
	if _, err := a.RecallWith(lot, cheesedb.Fair, cheesedb.Erase, cheesedb.RecallOptions{Expect: &preview}); !errors.Is(err, cheesedb.ErrChanged) {
		t.Fatalf("RecallWith = %v, want ErrChanged", err)
	}
	if it := must(root.Get(other)); !it.Alive {
		t.Errorf("team b's memory died, but RecallWith refused")
	}
}

// A scoped handle can only give a cause it can see, and is never told a
// cause outside its view (the id would tell it something exists there).
func TestRecallCauseStaysInView(t *testing.T) {
	root := openRoot(t)
	a := scoped(t, root, "team-a")
	mine := must(a.AddLot("chat", []byte("team a note")))
	theirs := must(scoped(t, root, "team-b").AddLot("chat", []byte("team b correction")))
	if _, err := a.RecallWith(mine, cheesedb.Fair, cheesedb.Erase, cheesedb.RecallOptions{Cause: theirs}); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Fatalf("cause outside the view: %v, want ErrUnknownID", err)
	}
	must(root.RecallWith(mine, cheesedb.Fair, cheesedb.Erase, cheesedb.RecallOptions{Cause: theirs}))
	if it := must(a.Get(mine)); it.RecalledBecause != 0 {
		t.Errorf("team a sees cause %d from team b", it.RecalledBecause)
	}
	if it := must(root.Get(mine)); it.RecalledBecause != theirs {
		t.Errorf("root sees cause %d, want %d", it.RecalledBecause, theirs)
	}
}

// A scoped handle traces only what it can see: an ancestor outside its
// view is left out of the trace and out of every node's legs, as with Get.
func TestTraceStaysInView(t *testing.T) {
	root := openRoot(t)
	secret := must(root.AddLot("hr-complaint", []byte("secret")))
	team := scoped(t, root, "team")
	chat := must(team.AddLot("chat", []byte("team chat")))
	m := must(scoped(t, root, "team", "").Remember([]byte("note"), cheesedb.Leg{secret, chat}))

	tr := must(team.Trace(m))
	for _, n := range tr.Nodes {
		if n.ID == secret {
			t.Fatal("the trace shows a lot outside the scope")
		}
	}
	node, ok := tr.Node(m)
	if !ok || len(node.Legs) != 1 || !slices.Equal(node.Legs[0], cheesedb.Leg{chat}) || node.Hidden != 1 {
		t.Fatalf("memory in the trace: %+v, want legs [[%d]] and 1 hidden", node.Item, chat)
	}
	if _, err := scoped(t, root, "other").Trace(m); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Fatalf("trace from another scope: %v, want ErrUnknownID", err)
	}
	if full := must(root.Trace(m)); len(full.Nodes) != 3 {
		t.Fatalf("root trace has %d nodes, want 3", len(full.Nodes))
	}
}
