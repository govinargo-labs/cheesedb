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
