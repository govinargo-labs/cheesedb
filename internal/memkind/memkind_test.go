package memkind

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/govinargo-labs/cheesedb"
)

// aliveShown reports whether memory id is alive, and shown whether it is also
// in Active (not hidden as outdated).
func aliveShown(t *testing.T, a *cheesedb.Agent, id cheesedb.ID) (alive, shown bool) {
	t.Helper()
	ids, err := a.Active()
	if err != nil {
		t.Fatal(err)
	}
	return must(a.Get(id)).Alive, slices.Contains(ids, id)
}

// TestDoUpdate: the old memory is hidden, not removed. Recalling
// the source of the new one kills it and brings the old one back.
func TestDoUpdate(t *testing.T) {
	a := openRoot(t)
	email := must(a.AddLot("email", []byte("meeting is Tuesday")))
	chat := must(a.AddLot("chat", []byte("meeting moved to Wednesday")))
	old := must(a.Remember([]byte("meeting is Tuesday"), cheesedb.Leg{email}))
	nw := must(Do(a, Update, []byte("meeting is Wednesday"), []cheesedb.Leg{{chat}}, []cheesedb.ID{old}))

	if alive, shown := aliveShown(t, a, old); !alive || shown {
		t.Fatalf("old after update: alive %v, shown %v, want alive and hidden", alive, shown)
	}
	if it := must(a.Get(old)); it.OutdatedBy != nw {
		t.Fatalf("old is outdated by %d, want %d", it.OutdatedBy, nw)
	}
	if got := must(a.Get(nw)).Legs; len(got) != 1 {
		t.Fatalf("an update stands on its own legs only, got %v", got)
	}
	must(a.Recall(chat, cheesedb.Fair, cheesedb.Untrusted))
	if alive, _ := aliveShown(t, a, nw); alive {
		t.Fatal("the update outlived its only source")
	}
	if alive, shown := aliveShown(t, a, old); !alive || !shown {
		t.Fatalf("old after the update died: alive %v, shown %v, want both", alive, shown)
	}
}

// TestDoDuplicate: the same fact from a new source stands on that source
// only; if it is recalled, the older memory is shown again.
func TestDoDuplicate(t *testing.T) {
	setup := func(t *testing.T) (a *cheesedb.Agent, email, chat, old, nw cheesedb.ID) {
		a = openRoot(t)
		email = must(a.AddLot("email", []byte("meeting is Tuesday")))
		chat = must(a.AddLot("chat", []byte("see you Tuesday")))
		old = must(a.Remember([]byte("meeting is Tuesday"), cheesedb.Leg{email}))
		nw = must(Do(a, Duplicate, []byte("meeting is Tuesday"), []cheesedb.Leg{{chat}}, []cheesedb.ID{old}))
		return
	}

	t.Run("hides the old one and keeps only its own leg", func(t *testing.T) {
		a, _, chat, old, nw := setup(t)
		if alive, shown := aliveShown(t, a, old); !alive || shown {
			t.Fatalf("old: alive %v, shown %v, want alive and hidden", alive, shown)
		}
		want := []cheesedb.Leg{{chat}}
		if got := must(a.Get(nw)).Legs; !slices.EqualFunc(got, want, slices.Equal[cheesedb.Leg]) {
			t.Fatalf("legs %v, want %v", got, want)
		}
	})
	t.Run("old source recalled: lives through the new source", func(t *testing.T) {
		a, email, _, _, nw := setup(t)
		must(a.Recall(email, cheesedb.Fair, cheesedb.Untrusted))
		if alive, shown := aliveShown(t, a, nw); !alive || !shown {
			t.Fatalf("alive %v, shown %v", alive, shown)
		}
	})
	t.Run("new source recalled: dies, and the old memory is shown again", func(t *testing.T) {
		a, _, chat, old, nw := setup(t)
		must(a.Recall(chat, cheesedb.Fair, cheesedb.Untrusted))
		if alive, _ := aliveShown(t, a, nw); alive {
			t.Fatal("alive without its source")
		}
		if alive, shown := aliveShown(t, a, old); !alive || !shown {
			t.Fatalf("old: alive %v, shown %v, want both", alive, shown)
		}
	})
	t.Run("both sources recalled: dies", func(t *testing.T) {
		a, email, chat, _, nw := setup(t)
		must(a.Recall(email, cheesedb.Fair, cheesedb.Untrusted))
		must(a.Recall(chat, cheesedb.Fair, cheesedb.Untrusted))
		if alive, _ := aliveShown(t, a, nw); alive {
			t.Fatal("still alive with both sources recalled")
		}
	})
}

// TestDoRefused: a bad kind or replaces is refused in plain words
// and nothing is written.
func TestDoRefused(t *testing.T) {
	a := openRoot(t)
	lot := must(a.AddLot("note", []byte("n")))
	old := must(a.Remember([]byte("old"), cheesedb.Leg{lot}))
	must(Do(a, Update, []byte("newer"), []cheesedb.Leg{{lot}}, []cheesedb.ID{old}))
	before := len(must(a.Active()))
	legs := []cheesedb.Leg{{lot}}
	for name, c := range map[string]struct {
		kind     Kind
		legs     []cheesedb.Leg
		replaces []cheesedb.ID
		want     string
	}{
		"update without replaces":    {Update, legs, nil, "kind update needs replaces"},
		"duplicate without replaces": {Duplicate, legs, nil, "kind duplicate needs replaces"},
		"memory with replaces":       {Memory, legs, []cheesedb.ID{old}, "only goes with kind update or duplicate"},
		"summary with replaces":      {Summary, legs, []cheesedb.ID{old}, "only goes with kind update or duplicate"},
		"summary with two legs":      {Summary, []cheesedb.Leg{{lot}, {old}}, nil, "one leg"},
		"an id twice":                {Update, legs, []cheesedb.ID{old, old}, "each once"},
		"a lot":                      {Update, legs, []cheesedb.ID{lot}, "which is a lot"},
		"already outdated":           {Duplicate, legs, []cheesedb.ID{old}, "already outdated"},
		"unknown kind":               {"merge", legs, []cheesedb.ID{old}, "not one of memory, summary, update, duplicate"},
	} {
		_, err := Do(a, c.kind, []byte("x"), c.legs, c.replaces)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.want)
		}
		if name != "unknown kind" && !errors.Is(err, cheesedb.ErrBadArgument) {
			t.Errorf("%s: %v is not ErrBadArgument", name, err)
		}
	}
	if after := len(must(a.Active())); after != before {
		t.Errorf("a refused call wrote a memory: %d active, was %d", after, before)
	}
	if k, err := Parse(""); err != nil || k != Memory {
		t.Errorf(`Parse("") = %q, %v, want memory`, k, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestDoRefusesBeforeWriting(t *testing.T) {
	a := openRoot(t)
	if err := a.CreateScope("acme", cheesedb.ScopeTenant); err != nil {
		t.Fatal(err)
	}
	acme := must(a.Scope("acme"))
	old := must(acme.Remember([]byte("in the tenant"), cheesedb.Leg{must(acme.AddLot("note", []byte("n")))}))
	lot := must(a.AddLot("note", []byte("root")))
	before := len(must(a.Active()))
	for _, k := range []Kind{Update, Duplicate} {
		_, err := Do(a, k, []byte("x"), []cheesedb.Leg{{lot}}, []cheesedb.ID{old})
		if !errors.Is(err, cheesedb.ErrScopeLink) {
			t.Errorf("%s across a tenant: %v, want ErrScopeLink", k, err)
		}
	}
	if after := len(must(a.Active())); after != before {
		t.Errorf("a refused call wrote a memory: %d active, was %d", after, before)
	}
	many := make([]cheesedb.ID, MaxReplaces+1)
	for i := range many {
		many[i] = cheesedb.ID(i + 1)
	}
	if err := Check(Update, []cheesedb.Leg{{lot}}, many); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("%d replaces: %v, want ErrBadArgument", len(many), err)
	}
	if err := Check(Update, []cheesedb.Leg{{lot}}, many[:MaxReplaces]); err != nil {
		t.Errorf("%d replaces: %v", MaxReplaces, err)
	}
}

func openRoot(t *testing.T) *cheesedb.Agent {
	t.Helper()
	s := must(cheesedb.Open(filepath.Join(t.TempDir(), "store")))
	t.Cleanup(func() { s.Close() })
	a := must(s.OpenAgent(must(s.CreateAgent("bot"))))
	t.Cleanup(func() { a.Close() })
	return a
}
