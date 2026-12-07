package ledger

import (
	"errors"
	"maps"
	"path/filepath"
	"testing"

	"github.com/govinargo-labs/cheesedb/internal/logfile"
	"github.com/govinargo-labs/cheesedb/internal/record"
)

// The correction story: a web page says Oxford, the user says Birmingham.
// Recalling the page because of the user's message keeps that reason for
// good: through a reopen, a snapshot and an erase of both texts' records.
func TestRecallCause(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	page := must(l.AddLotIn(Place{}, "web_page", []byte("Alice studies at Oxford")))
	mem := must(l.RememberIn(Place{}, []byte("Alice is at Oxford"), Leg{page}))
	fix := must(l.AddLotIn(Place{}, "user_message", []byte("the page is wrong: Birmingham")))

	removed := must(l.RecallWith(page, Fair, Erase, fix, nil))
	if len(removed) != 1 || removed[0] != mem {
		t.Fatalf("removed %v, want [%d]", removed, mem)
	}
	if it := must(l.Get(page)); it.RecalledBecause != fix || it.Data != nil {
		t.Fatalf("page: because %d, data %q; want because %d and no text", it.RecalledBecause, it.Data, fix)
	}
	// It died through the page, not by its own recall: no cause of its own.
	if it := must(l.Get(mem)); it.RecalledBecause != 0 {
		t.Errorf("memory built on the page: because %d, want 0", it.RecalledBecause)
	}
	// A later recall of the same page does not change why it went.
	other := must(l.AddLotIn(Place{}, "note", []byte("unrelated")))
	must(l.RecallWith(page, Strict, Untrusted, other, nil))
	if it := must(l.Get(page)); it.RecalledBecause != fix {
		t.Errorf("after a second recall: because %d, want %d", it.RecalledBecause, fix)
	}

	for _, snapshot := range []bool{false, true} {
		if snapshot {
			must(0, l.saveSnapshot())
		}
		must(0, l.Close())
		l = mustOpen(t, dir)
		if it := must(l.Get(page)); it.RecalledBecause != fix {
			t.Errorf("reopened (snapshot %v): because %d, want %d", snapshot, it.RecalledBecause, fix)
		}
	}
	must(0, l.Close())
}

// A cause must explain the recall: a live lot or memory, not the target,
// and not something the recall itself removes. Each refusal writes nothing.
func TestRecallCauseRefused(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	a := must(l.AddLotIn(Place{}, "web_page", []byte("a")))
	child := must(l.RememberIn(Place{}, []byte("from a"), Leg{a}))
	dead := must(l.AddLotIn(Place{}, "note", []byte("dead")))
	must(l.Recall(dead, Fair, Untrusted))
	expiring := must(l.AddLotIn(Place{Expires: 1}, "note", []byte("expired in 1970")))
	records := len(l.st.nodes)

	for name, c := range map[string]struct {
		cause ID
		want  error
	}{
		"itself":          {a, ErrBadArgument},
		"unknown":         {999, ErrUnknownID},
		"a recall record": {ID(dead + 1), ErrUnknownID},
		"recalled":        {dead, ErrDeadParent},
		"expired":         {expiring, ErrDeadParent},
		"removed with it": {child, ErrBadArgument},
	} {
		if _, err := l.RecallWith(a, Fair, Erase, c.cause, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
	if len(l.st.nodes) != records || l.st.node(a).dead {
		t.Fatal("a refused recall wrote something")
	}
}

// Replay refuses a RECALL whose cause could never have been written: one
// that is not a lot or memory, or a cause on the erase of a whole scope.
func TestForgedCauseRefused(t *testing.T) {
	for name, entries := range map[string][]logfile.Entry{
		"cause is a recall": {
			{Type: record.TypeLot, Structure: encodeLot(place{}, "a")},
			{Type: record.TypeLot, Structure: encodeLot(place{}, "b")},
			{Type: record.TypeRecall, Structure: encodeRecall(2, Fair, Untrusted, 0)},
			{Type: record.TypeRecall, Structure: encodeRecall(1, Fair, Untrusted, 3)},
		},
		"cause is a scope": {
			{Type: record.TypeScope, Structure: encodeScope(0, Plain)},
			{Type: record.TypeLot, Structure: encodeLot(place{}, "a")},
			{Type: record.TypeRecall, Structure: encodeRecall(2, Fair, Untrusted, 1)},
		},
		"scope erase with a cause": {
			{Type: record.TypeLot, Structure: encodeLot(place{}, "a")},
			{Type: record.TypeScope, Structure: encodeScope(0, Plain)},
			{Type: record.TypeRecall, Structure: encodeRecall(2, Fair, Erase, 1)},
		},
	} {
		dir := filepath.Join(t.TempDir(), "log")
		raw, _, err := logfile.Open(dir, logfile.Options{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := range entries {
			if entries[i].Type != record.TypeRecall {
				entries[i].Data = []byte("x")
			}
		}
		if _, err := raw.AppendBatch(entries); err != nil {
			t.Fatal(err)
		}
		raw.Close()
		if _, _, err := Open(dir, logfile.Options{}); !errors.Is(err, logfile.ErrCorrupt) {
			t.Errorf("%s: got %v, want ErrCorrupt", name, err)
		}
	}
}

// A snapshot whose causes replay could never have built is refused (and
// the log replayed instead): a live target, a record that is not a recall,
// a cause after its recall, a cause that is the target itself.
func TestForgedSnapshotCausesRefused(t *testing.T) {
	for name, edit := range map[string]func(c map[ID]recallCause){
		"live target":       func(c map[ID]recallCause) { c[3] = recallCause{recall: 4, cause: 2} },
		"not a recall":      func(c map[ID]recallCause) { c[1] = recallCause{recall: 3, cause: 2} },
		"cause after":       func(c map[ID]recallCause) { c[1] = recallCause{recall: 4, cause: 5} },
		"cause is target":   func(c map[ID]recallCause) { c[1] = recallCause{recall: 4, cause: 1} },
		"cause is a recall": func(c map[ID]recallCause) { c[1] = recallCause{recall: 6, cause: 4} },
	} {
		t.Run(name, func(t *testing.T) {
			l := mustOpen(t, t.TempDir())
			page := must(l.AddLot("web_page", []byte("Oxford")))        // 1
			fix := must(l.AddLot("user_message", []byte("Birmingham"))) // 2
			must(l.AddLot("note", []byte("alive")))                     // 3
			must(l.RecallWith(page, Fair, Untrusted, fix, nil))         // 4
			must(l.AddLot("note", []byte("later")))                     // 5
			must(l.Recall(5, Fair, Untrusted))                          // 6
			p := must(l.log.Position())
			s := l.st
			closeNoSnapshot(l)
			if _, _, err := decodeSnapshot(encodeSnapshot(p, &s)); err != nil {
				t.Fatalf("the untouched state is refused: %v", err)
			}
			s.causes = maps.Clone(s.causes)
			delete(s.causes, page)
			edit(s.causes)
			if _, _, err := decodeSnapshot(encodeSnapshot(p, &s)); err == nil {
				t.Fatal("decodeSnapshot accepted it")
			}
		})
	}
}
