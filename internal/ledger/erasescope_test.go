package ledger

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/govinargo-labs/cheesedb/internal/logfile"
	"github.com/govinargo-labs/cheesedb/internal/record"
)

// eraseStory: a support bot with two tenants and a shared policy. acme
// leaves and asks to be erased.
type eraseStory struct {
	policy, acmeLot, acmeMem, acmeOld, deep, deepMem, globexLot, globexMem ID
}

func writeEraseStory(t *testing.T, l *Ledger) eraseStory {
	t.Helper()
	must(0, l.CreateScope("shared", Shared))
	must(0, l.CreateScope("customers/acme", Tenant))
	must(0, l.CreateScope("customers/globex", Tenant))
	var s eraseStory
	s.policy = must(l.AddLotIn(Place{Scope: "shared"}, "doc", []byte("refunds within 30 days")))
	acme := Place{Scope: "customers/acme"}
	s.acmeLot = must(l.AddLotIn(acme, "ticket", []byte("acme ticket: invoice 4411 is wrong")))
	s.acmeMem = must(l.RememberIn(acme, []byte("acme wants a refund on 4411"), Leg{s.acmeLot, s.policy}))
	s.acmeOld = must(l.AddLotIn(acme, "ticket", []byte("acme old ticket, recalled earlier")))
	must(l.Recall(s.acmeOld, Fair, Untrusted)) // dead, text still on disk
	deep := Place{Scope: "customers/acme/eu"}
	s.deep = must(l.AddLotIn(deep, "chat", []byte("acme eu office in Lyon")))
	s.deepMem = must(l.RememberIn(deep, []byte("acme has an office in Lyon"), Leg{s.deep}, Leg{s.acmeLot}))
	globex := Place{Scope: "customers/globex"}
	s.globexLot = must(l.AddLotIn(globex, "ticket", []byte("globex ticket: login fails")))
	s.globexMem = must(l.RememberIn(globex, []byte("globex cannot log in"), Leg{s.globexLot, s.policy}))
	return s
}

// TestEraseScope: erasing customers/acme kills every lot and memory in it
// and below it, erases their text and the scope names from disk, and
// touches nothing outside it. Verify still passes, the state is the same
// after replay and after a snapshot, and the name can be used again.
func TestEraseScope(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	s := writeEraseStory(t, l)

	removed := must(l.EraseScope("customers/acme"))
	if want := []ID{s.acmeMem, s.deepMem}; !reflect.DeepEqual(removed, want) {
		t.Fatalf("EraseScope removed %v, want %v", removed, want)
	}
	check := func(l *Ledger, when string) {
		t.Helper()
		for _, id := range []ID{s.acmeLot, s.acmeMem, s.acmeOld, s.deep, s.deepMem} {
			if it := must(l.Get(id)); it.Alive || len(it.Data) != 0 {
				t.Errorf("%s: acme item %d: alive %v, %d bytes of text", when, id, it.Alive, len(it.Data))
			}
		}
		for _, id := range []ID{s.policy, s.globexLot, s.globexMem} {
			if it := must(l.Get(id)); !it.Alive || len(it.Data) == 0 {
				t.Errorf("%s: item %d outside acme was touched", when, id)
			}
		}
		if _, err := scopeOf(l, "customers/acme"); err == nil {
			t.Errorf("%s: customers/acme still has a name", when)
		}
		if _, err := scopeOf(l, "customers/globex"); err != nil {
			t.Errorf("%s: customers/globex lost its name", when)
		}
		if _, err := l.Verify(); err != nil {
			t.Errorf("%s: Verify after EraseScope: %v", when, err)
		}
	}
	check(l, "live")
	expectOnDisk(t, dir, []string{"invoice 4411", "refund on 4411", "recalled earlier", "Lyon", "acme"},
		[]string{"refunds within 30 days", "globex cannot log in", "globex"})

	if _, err := l.EraseScope("customers/acme"); !errors.Is(err, ErrUnknownID) {
		t.Errorf("erasing it again: %v, want ErrUnknownID", err)
	}
	if _, err := l.EraseScope(""); !errors.Is(err, ErrBadArgument) {
		t.Errorf("erasing the root: %v, want ErrBadArgument", err)
	}

	closeNoSnapshot(l)
	l = mustOpen(t, dir)
	check(l, "after replay")
	must(0, l.saveSnapshot())
	expectOnDisk(t, dir, []string{"acme", "Lyon"}, nil)
	l.Close()
	l = mustOpen(t, dir)
	defer l.Close()
	check(l, "after a snapshot")

	// The path is free again: a new acme starts empty.
	must(0, l.CreateScope("customers/acme", Tenant))
	n := must(l.AddLotIn(Place{Scope: "customers/acme"}, "ticket", []byte("a new acme")))
	if p := must(l.ScopeOf(n)); p != "customers/acme" {
		t.Errorf("new acme lot is in %q", p)
	}
	if got := must(l.ActiveIn("customers/acme")); len(got) != 0 {
		t.Errorf("new acme sees old memories %v", got)
	}
}

// TestEraseScopePlain: a plain scope may be depended on from other plain
// scopes, so erasing it reaches them, as a Fair recall of each item would:
// a memory with another live leg survives and keeps its text.
func TestEraseScopePlain(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	defer l.Close()
	a := must(l.AddLotIn(Place{Scope: "drafts"}, "note", []byte("draft note")))
	b := must(l.AddLot("note", []byte("root note")))
	only := must(l.Remember([]byte("built on the draft only"), Leg{a}))
	both := must(l.Remember([]byte("built on both"), Leg{a}, Leg{b}))
	removed := must(l.EraseScope("drafts"))
	if !reflect.DeepEqual(removed, []ID{only}) {
		t.Fatalf("removed %v, want [%d]", removed, only)
	}
	if !must(l.Get(both)).Alive {
		t.Error("a memory with another live leg died")
	}
	expectOnDisk(t, dir, []string{"draft note", "built on the draft only", "drafts"}, []string{"built on both", "root note"})
}

// TestEraseScopeFinishedByOpen: the RECALL is on disk, the erase is not
// (a crash in between). Open finishes it, and the names are gone at once.
func TestEraseScopeFinishedByOpen(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	s := writeEraseStory(t, l)
	sc := must(scopeOf(l, "customers/acme"))
	must(0, l.saveSnapshot()) // the crash happens after a snapshot: names come from records
	l.Close()
	appendRaw(t, dir, logfile.Entry{Type: record.TypeRecall, Structure: encodeRecall(sc, Fair, Erase, 0)})

	l, rep, err := Open(dir, logfile.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if rep.FinishedErase == 0 {
		t.Error("Open did not report finishing the erase")
	}
	if must(l.Get(s.acmeMem)).Alive {
		t.Error("acme memory alive after the erase was replayed")
	}
	if _, err := scopeOf(l, "customers/acme"); err == nil {
		t.Error("customers/acme still has a name")
	}
	expectOnDisk(t, dir, []string{"invoice 4411", "Lyon", "acme"}, []string{"globex"})
}

// TestEraseScopeForged: a log may only erase a live scope, Fair, with
// reason Erase, and nothing may be written into an erased scope.
func TestEraseScopeForged(t *testing.T) {
	for _, tc := range []struct {
		name string
		add  func(sc ID) logfile.Entry
	}{
		{"strict", func(sc ID) logfile.Entry {
			return logfile.Entry{Type: record.TypeRecall, Structure: encodeRecall(sc, Strict, Erase, 0)}
		}},
		{"untrusted", func(sc ID) logfile.Entry {
			return logfile.Entry{Type: record.TypeRecall, Structure: encodeRecall(sc, Fair, Untrusted, 0)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l := mustOpen(t, dir)
			writeEraseStory(t, l)
			sc := must(scopeOf(l, "customers/acme"))
			closeNoSnapshot(l)
			appendRaw(t, dir, tc.add(sc))
			if _, _, err := Open(dir, logfile.Options{}); !errors.Is(err, logfile.ErrCorrupt) {
				t.Fatalf("Open: %v, want ErrCorrupt", err)
			}
		})
	}
	t.Run("write into an erased scope", func(t *testing.T) {
		dir := t.TempDir()
		l := mustOpen(t, dir)
		writeEraseStory(t, l)
		sc := must(scopeOf(l, "customers/acme"))
		must(l.EraseScope("customers/acme"))
		closeNoSnapshot(l)
		appendRaw(t, dir, logfile.Entry{Type: record.TypeLot, Structure: encodeLot(place{scope: sc}, "x"), Data: []byte("late")})
		if _, _, err := Open(dir, logfile.Options{}); !errors.Is(err, logfile.ErrCorrupt) {
			t.Fatalf("Open: %v, want ErrCorrupt", err)
		}
	})
}

// TestEraseScopeVectors: the vectors of everything erased leave the index
// and the disk, lots included; those outside the scope stay searchable.
func TestEraseScopeVectors(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	defer l.Close()
	s := writeEraseStory(t, l)
	must(0, l.CreateIndex("default", testDims, "test-model"))
	ids := []ID{s.policy, s.acmeLot, s.acmeMem, s.deep, s.deepMem, s.globexLot, s.globexMem}
	for _, id := range ids {
		must(0, l.Embed("default", id, vecFor(id)))
	}
	must(l.EraseScope("customers/acme"))
	for _, id := range []ID{s.acmeLot, s.acmeMem, s.deep, s.deepMem} {
		if inTree(t, dir, storedBytes(vecFor(id))) {
			t.Errorf("vector of %d is still on disk", id)
		}
	}
	hits := must(l.Search("default", vecFor(s.globexMem), len(ids)))
	var got []ID
	for _, h := range hits {
		got = append(got, h.ID)
	}
	slices.Sort(got)
	if want := []ID{s.policy, s.globexLot, s.globexMem}; !reflect.DeepEqual(got, want) {
		t.Errorf("search after the erase found %v, want %v", got, want)
	}
}

// TestEraseScopeSnapshotBeforeRedaction: a snapshot taken after the RECALL
// but before the content was erased (an erase left pending) must not give
// the erased scopes their names back from their records.
func TestEraseScopeSnapshotBeforeRedaction(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	writeEraseStory(t, l)
	sc := must(scopeOf(l, "customers/acme"))
	id := must(l.log.AppendBatch([]logfile.Entry{{Type: record.TypeRecall, Structure: encodeRecall(sc, Fair, Erase, 0)}}))
	must(l.st.eraseScope(ID(id), sc)) // no redaction yet
	must(0, l.saveSnapshot())
	l.Close()

	l = mustOpen(t, dir)
	defer l.Close()
	if _, err := scopeOf(l, "customers/acme"); err == nil {
		t.Error("customers/acme got its name back from the snapshot load")
	}
	expectOnDisk(t, dir, []string{"invoice 4411", "acme"}, []string{"globex"})
}

// TestEraseScopeForgedSnapshot: a snapshot saying something in an erased
// scope is alive is refused, and Open replays the log instead.
func TestEraseScopeForgedSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		forge func(l *Ledger, s eraseStory)
	}{
		{"live lot", func(l *Ledger, s eraseStory) { l.st.node(s.deep).dead = false }},
		{"live scope below", func(l *Ledger, s eraseStory) { l.st.node(ID(l.st.node(s.deep).scope)).dead = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l := mustOpen(t, dir)
			s := writeEraseStory(t, l)
			must(l.EraseScope("customers/acme"))
			tc.forge(l, s)
			must(0, l.saveSnapshot())
			closeNoSnapshot(l)
			l = mustOpen(t, dir)
			defer l.Close()
			if !l.st.node(s.deep).dead || !l.st.node(ID(l.st.node(s.deep).scope)).dead {
				t.Error("the forged snapshot was trusted")
			}
		})
	}
}
