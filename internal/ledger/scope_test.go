package ledger

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/govinargo-labs/cheesedb/internal/logfile"
	"github.com/govinargo-labs/cheesedb/internal/record"
)

// TestScopedWrites: a lot or memory lands in the scope its Place names,
// creating missing scopes in the same write, and Get reports its scope,
// expiry and write time, also after a reopen.
func TestScopedWrites(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	lot := must(l.AddLotIn(Place{Scope: "customers/acme/billing", Expires: 1_800_000_000}, "email", []byte("invoice 42")))
	if lot != 4 {
		t.Fatalf("lot got id %d, want 4 (after 3 new SCOPE records)", lot)
	}
	mem := must(l.RememberIn(Place{Scope: "customers/acme/billing"}, []byte("acme owes 42"), Leg{lot}))
	root := must(l.AddLot("note", []byte("in the root")))
	again := must(l.AddLotIn(Place{Scope: "customers/acme"}, "email", []byte("no new scope")))
	if again != root+1 {
		t.Fatalf("a write into an existing scope created records: id %d, want %d", again, root+1)
	}

	check := func(l *Ledger) {
		t.Helper()
		for _, w := range []struct {
			id      ID
			scope   string
			expires int64
		}{
			{lot, "customers/acme/billing", 1_800_000_000},
			{mem, "customers/acme/billing", 1_800_000_000}, // its only source expires
			{root, "", 0},
			{again, "customers/acme", 0},
		} {
			it := must(l.Get(w.id))
			if it.Scope != w.scope || it.Expires != w.expires || it.Written <= 0 {
				t.Errorf("Get(%d) = scope %q expires %d written %d, want %q %d and a time",
					w.id, it.Scope, it.Expires, it.Written, w.scope, w.expires)
			}
		}
		if _, err := l.Get(1); !errors.Is(err, ErrUnknownID) {
			t.Errorf("Get(SCOPE record) = %v, want ErrUnknownID", err)
		}
	}
	check(l)
	live := l.st
	l.Close()
	l = mustOpen(t, dir)
	defer l.Close()
	if !reflect.DeepEqual(l.st, live) {
		t.Fatal("replayed state differs from the live state")
	}
	check(l)
}

// TestScopeNames: paths are checked before anything is written.
func TestScopeNames(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	bad := []string{"/a", "a/", "a//b", "Acme", "a b", ".", "a/..", "a/b/c/d/e/f/g/h/i",
		string(bytes.Repeat([]byte("x"), 65)), "é"}
	for _, p := range bad {
		if _, err := l.AddLotIn(Place{Scope: p}, "x", nil); !errors.Is(err, ErrBadArgument) {
			t.Errorf("scope %q: got %v, want ErrBadArgument", p, err)
		}
	}
	if n := len(l.st.nodes); n != 0 {
		t.Fatalf("refused writes left %d records", n)
	}
	for _, p := range []string{"a", "a-corp", "a.b_c-9", "x/y/z"} {
		if _, err := l.AddLotIn(Place{Scope: p}, "x", nil); err != nil {
			t.Errorf("scope %q: %v", p, err)
		}
	}
	// "a" and "a-corp" are two scopes, and neither is inside the other.
	a, _ := l.st.findScope([]string{"a"})
	ac, _ := l.st.findScope([]string{"a-corp"})
	if a == ac || l.st.scopes[ac].parent != 0 {
		t.Fatal(`"a-corp" is not its own scope at the top`)
	}
}

// TestCreateScope: kinds are set once; creating again with the same kind
// does nothing, with another kind is refused; no tenant or shared scope
// inside another one.
func TestCreateScope(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	if err := l.CreateScope("customers/acme", Tenant); err != nil {
		t.Fatal(err)
	}
	n := len(l.st.nodes)
	if err := l.CreateScope("customers/acme", Tenant); err != nil || len(l.st.nodes) != n {
		t.Fatalf("again with the same kind: %v, %d new records", err, len(l.st.nodes)-n)
	}
	if err := l.CreateScope("customers/acme", Shared); !errors.Is(err, ErrScopeExists) {
		t.Fatalf("again with another kind: got %v, want ErrScopeExists", err)
	}
	if err := l.CreateScope("customers", Tenant); !errors.Is(err, ErrScopeExists) {
		t.Fatalf("existing plain parent as a tenant: got %v, want ErrScopeExists", err)
	}
	for _, p := range []string{"customers/acme/team", "customers/acme/x/y"} {
		if err := l.CreateScope(p, Tenant); !errors.Is(err, ErrBadArgument) {
			t.Errorf("tenant %q inside a tenant: got %v, want ErrBadArgument", p, err)
		}
	}
	for _, k := range []ScopeKind{0, 4} {
		if err := l.CreateScope("z", k); !errors.Is(err, ErrBadArgument) {
			t.Errorf("kind %d: got %v, want ErrBadArgument", k, err)
		}
	}
	if err := l.CreateScope("", Plain); !errors.Is(err, ErrBadArgument) {
		t.Errorf("root: got %v, want ErrBadArgument", err)
	}
	// Plain scopes inside a tenant are fine, and in the tenant's zone.
	if err := l.CreateScope("customers/acme/billing", Plain); err != nil {
		t.Fatal(err)
	}
}

// TestScopeLinks is the table of ARCHITECTURE.md section 10 ("option b"):
// which scope may depend on which. Every refused link is also refused
// when it is found in the log (a forged write), not only when it is
// asked for.
func TestScopeLinks(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	must(0, l.CreateScope("acme", Tenant))
	must(0, l.CreateScope("globex", Tenant))
	must(0, l.CreateScope("policies", Shared))
	lots := map[string]ID{}
	for _, s := range []string{"", "team", "acme", "acme/billing", "globex", "policies", "policies/hr"} {
		lots[s] = must(l.AddLotIn(Place{Scope: s}, "x", []byte(s)))
	}
	cases := []struct {
		child, parent string
		ok            bool
	}{
		{"", "", true}, {"team", "", true}, {"", "team", true},
		{"", "policies", true}, {"team", "policies/hr", true},
		{"acme", "acme", true}, {"acme/billing", "acme", true}, {"acme", "acme/billing", true},
		{"acme", "policies", true}, {"acme/billing", "policies/hr", true},
		{"policies", "policies/hr", true},

		{"acme", "globex", false}, {"globex", "acme/billing", false},
		{"", "acme", false}, {"team", "acme", false}, {"policies", "acme", false},
		{"acme", "", false}, {"acme", "team", false},
		{"policies", "", false}, {"policies/hr", "team", false},
	}
	for _, c := range cases {
		_, err := l.RememberIn(Place{Scope: c.child}, []byte("m"), Leg{lots[c.parent]})
		if c.ok && err != nil {
			t.Errorf("%q depending on %q: %v", c.child, c.parent, err)
		}
		if !c.ok && !errors.Is(err, ErrScopeLink) {
			t.Errorf("%q depending on %q: got %v, want ErrScopeLink", c.child, c.parent, err)
		}
	}

	// A forged write, straight through the log, of a refused link.
	child := must(scopeOf(l, "acme"))
	forged := logfile.Entry{Type: record.TypeMemory, Structure: encodeMemory(place{scope: child}, RoleMemory, []Leg{{lots["globex"]}}), Data: []byte("m")}
	if _, err := l.log.AppendBatch([]logfile.Entry{forged}); err != nil {
		t.Fatal(err)
	}
	closeNoSnapshot(l)
	if _, _, err := Open(dir, logfile.Options{}); !errors.Is(err, logfile.ErrCorrupt) {
		t.Fatalf("Open of a log with a forbidden link: got %v, want ErrCorrupt", err)
	}
}

// scopeOf returns the scope at path (its SCOPE record id).
func scopeOf(l *Ledger, path string) (ID, error) {
	names, err := splitScope(path)
	if err != nil {
		return 0, err
	}
	n, found := l.st.findScope(names)
	if found != len(names) {
		return 0, errors.New("no such scope")
	}
	return n, nil
}

// TestEffectiveExpiry: a memory lasts while any leg does, and a leg while
// all its parents do; its own expiry can only make it shorter.
func TestEffectiveExpiry(t *testing.T) {
	setNow(t, 50) // before every expiry below
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := func(exp uint32) ID { return must(l.AddLotIn(Place{Expires: exp}, "x", nil)) }
	a, b, c, never := lot(100), lot(200), lot(300), lot(0)
	for _, w := range []struct {
		own  uint32
		legs []Leg
		want int64
	}{
		{0, []Leg{{a}}, 100},
		{0, []Leg{{a, b}}, 100},           // a leg ends with its first parent
		{0, []Leg{{a}, {b}}, 200},         // a memory with its last leg
		{0, []Leg{{a}, {b, c}}, 200},      // [b c] ends at 200
		{0, []Leg{{a}, {never}}, 0},       // one leg never ends
		{0, []Leg{{a, never}}, 100},       // never does not stretch a leg
		{50, []Leg{{never}}, 50},          // its own expiry
		{150, []Leg{{a}, {c}}, 150},       // own is earlier than the legs
		{400, []Leg{{a}, {c}}, 300},       // own is later: the legs win
		{0, []Leg{{a}, {b}, {never}}, 0},  // any never-ending leg
		{0, []Leg{{never}, {c}, {a}}, 0},  // in any order
		{0, []Leg{{c}, {a, b}, {b}}, 300}, // the latest leg
	} {
		id := must(l.RememberIn(Place{Expires: w.own}, []byte("m"), w.legs...))
		if got := must(l.Get(id)).Expires; got != w.want {
			t.Errorf("own %d legs %v: expires %d, want %d", w.own, w.legs, got, w.want)
		}
	}
	// A memory built on a memory inherits through it.
	m := must(l.RememberIn(Place{}, []byte("m"), Leg{a}, Leg{b}))
	if got := must(l.Get(must(l.RememberIn(Place{}, []byte("m"), Leg{m, never})))).Expires; got != 200 {
		t.Errorf("memory on a memory: expires %d, want 200", got)
	}
}

// TestSnapshotHoldsNoScopeNames: scope names are content (an erase can
// remove a tenant's name), so state.snap never holds them; they come back
// from the log when the snapshot is loaded, and the state is the same as
// a full replay.
func TestSnapshotHoldsNoScopeNames(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	must(0, l.CreateScope("acmecorp", Tenant))
	lot := must(l.AddLotIn(Place{Scope: "acmecorp/billingdept"}, "x", []byte("x")))
	if err := l.saveSnapshot(); err != nil {
		t.Fatal(err)
	}
	covered := len(l.st.nodes)
	must(l.AddLotIn(Place{Scope: "acmecorp/supportdesk"}, "x", []byte("y"))) // after the snapshot
	closeNoSnapshot(l)

	b, err := os.ReadFile(snapPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acmecorp", "billingdept"} {
		if bytes.Contains(b, []byte(name)) {
			t.Errorf("state.snap holds the scope name %q", name)
		}
	}
	l, _ = openBoth(t, dir, logfile.Options{}, covered)
	if got := must(l.Get(lot)).Scope; got != "acmecorp/billingdept" {
		t.Fatalf("after a snapshot open, scope %q", got)
	}
	// Names are usable for writes again: no duplicate scope is made.
	n := len(l.st.nodes)
	must(l.AddLotIn(Place{Scope: "acmecorp/billingdept"}, "x", nil))
	if len(l.st.nodes) != n+1 {
		t.Fatal("a write into a scope loaded from the snapshot created a new scope")
	}
}

// TestDecodeSnapshotRejectsBadScopes: a snapshot with a good crc but a
// scope state replay could never build is refused (and Open then replays
// the log instead).
func TestDecodeSnapshotRejectsBadScopes(t *testing.T) {
	cases := map[string]func(s *state){
		"link from one tenant into another": func(s *state) {
			s.nodes[7].scope = 1 // memory 8, in globex, now in acme, built on globex's lot 6
		},
		"expires later than its legs allow": func(s *state) { s.nodes[7].expires = 2_000_000_000 },
		"lot in a scope that does not exist": func(s *state) {
			s.nodes[3].scope = 7 // lot 4 "in" record 7, a lot
		},
		"tenant inside a tenant": func(s *state) {
			s.scopes = maps.Clone(s.scopes)
			globex := s.scopes[2]
			globex.parent = 1 // globex below acme
			s.scopes[2] = globex
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			l := mustOpen(t, t.TempDir())
			must(0, l.CreateScope("acme", Tenant))                                            // 1
			must(0, l.CreateScope("globex", Tenant))                                          // 2
			must(0, l.CreateScope("pub", Shared))                                             // 3
			must(l.AddLotIn(Place{Scope: "acme"}, "x", nil))                                  // 4
			must(l.AddLotIn(Place{Scope: "pub", Expires: 1_800_000_000}, "x", nil))           // 5
			lot := must(l.AddLotIn(Place{Scope: "globex", Expires: 1_800_000_000}, "x", nil)) // 6
			must(l.AddLot("x", nil))                                                          // 7
			must(l.RememberIn(Place{Scope: "globex"}, []byte("m"), Leg{lot}))                 // 8
			p := must(l.log.Position())
			s := l.st
			closeNoSnapshot(l)
			if _, _, err := decodeSnapshot(encodeSnapshot(p, &s)); err != nil {
				t.Fatalf("the untouched state is refused: %v", err)
			}
			s.nodes = slices.Clone(s.nodes)
			edit(&s)
			if _, _, err := decodeSnapshot(encodeSnapshot(p, &s)); err == nil {
				t.Fatal("decodeSnapshot accepted it")
			}
		})
	}
}

// TestForgedScopesRefused: SCOPE records the live API never writes are
// refused on replay: a tenant inside a tenant, the same name twice in one
// place, a parent that is not a scope.
func TestForgedScopesRefused(t *testing.T) {
	cases := map[string]func(l *Ledger) logfile.Entry{
		"tenant inside a tenant": func(l *Ledger) logfile.Entry {
			return logfile.Entry{Type: record.TypeScope, Structure: encodeScope(1, Tenant), Data: []byte("team")}
		},
		"same name twice": func(l *Ledger) logfile.Entry {
			return logfile.Entry{Type: record.TypeScope, Structure: encodeScope(0, Plain), Data: []byte("acme")}
		},
		"parent is a lot": func(l *Ledger) logfile.Entry {
			return logfile.Entry{Type: record.TypeScope, Structure: encodeScope(2, Plain), Data: []byte("x")}
		},
		"bad name": func(l *Ledger) logfile.Entry {
			return logfile.Entry{Type: record.TypeScope, Structure: encodeScope(0, Plain), Data: []byte("Acme")}
		},
	}
	for name, forge := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := mustOpen(t, dir)
			must(0, l.CreateScope("acme", Tenant))           // 1
			must(l.AddLotIn(Place{Scope: "acme"}, "x", nil)) // 2
			if _, err := l.log.AppendBatch([]logfile.Entry{forge(l)}); err != nil {
				t.Fatal(err)
			}
			closeNoSnapshot(l)
			if _, _, err := Open(dir, logfile.Options{}); !errors.Is(err, logfile.ErrCorrupt) {
				t.Fatalf("got %v, want ErrCorrupt", err)
			}
		})
	}
}

// TestSnapshotScopeCheckedAgainstLog: a snapshot that changed a scope's
// kind (a tenant turned shared) with a matching crc is caught by the
// comparison with the SCOPE records, and Open replays the log instead.
func TestSnapshotScopeCheckedAgainstLog(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	must(0, l.CreateScope("acme", Tenant))
	must(l.AddLotIn(Place{Scope: "acme"}, "x", nil))
	p := must(l.log.Position())
	s := l.st
	closeNoSnapshot(l)
	s.scopes = maps.Clone(s.scopes)
	acme := s.scopes[1]
	acme.kind = Shared
	s.scopes[1] = acme
	if err := writeSnapshot(dir, encodeSnapshot(p, &s)); err != nil {
		t.Fatal(err)
	}
	l, rep, err := Open(dir, logfile.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if rep.Snapshot != 0 || l.st.scopes[1].kind != Tenant {
		t.Fatalf("Report.Snapshot = %d, kind %d: the forged snapshot was used", rep.Snapshot, l.st.scopes[1].kind)
	}
}

// TestStateBehindStopsWrites: if a record reaches the log but the state
// refuses it, the ledger refuses every later write instead of predicting
// ids from a state that is behind. (Made to happen here by giving the
// state an extra node; it cannot happen through the API.)
func TestStateBehindStopsWrites(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	must(l.AddLot("x", nil))
	l.st.nodes = append(l.st.nodes, node{kind: record.TypeLot})
	if _, err := l.AddLot("x", nil); err == nil {
		t.Fatal("the state accepted a record with the wrong id")
	}
	l.st.nodes = l.st.nodes[:len(l.st.nodes)-1]
	before := must(l.log.Position()).Records
	if _, err := l.AddLot("x", nil); err == nil || !strings.Contains(err.Error(), "reopen") {
		t.Fatalf("a write after the state fell behind: %v, want refused", err)
	}
	if after := must(l.log.Position()).Records; after != before {
		t.Fatalf("the refused write still reached the log: %d records, was %d", after, before)
	}
	if _, err := l.Recall(1, Fair, Untrusted); err == nil {
		t.Fatal("a recall after the state fell behind was accepted")
	}
}

// TestSearchInPlaces: a search given places returns only lots and
// memories in those scopes or below them, exactly the top k among them;
// "acme" does not match "acme-corp"; a missing place matches nothing; the
// root, or no place, matches everything; a bad path is refused.
func TestSearchInPlaces(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	if err := l.CreateIndex("default", testDims, ""); err != nil {
		t.Fatal(err)
	}
	scopeOf := map[ID]string{}
	for i, sc := range []string{"", "acme", "acme/billing", "acme/support", "acme-corp", "globex", "globex/billing"} {
		for j := range 5 {
			id := must(l.AddLotIn(Place{Scope: sc}, "x", []byte{byte(i), byte(j)}))
			scopeOf[id] = sc
			if err := l.Embed("default", id, vecFor(id)); err != nil {
				t.Fatal(err)
			}
		}
	}
	all := must(l.Search("default", vecFor(1), 100))
	for _, c := range []struct {
		places []string
		match  func(sc string) bool
	}{
		{[]string{"acme"}, func(sc string) bool { return sc == "acme" || strings.HasPrefix(sc, "acme/") }},
		{[]string{"acme/billing"}, func(sc string) bool { return sc == "acme/billing" }},
		{[]string{"acme/billing", "globex"}, func(sc string) bool { return sc == "acme/billing" || strings.HasPrefix(sc, "globex") }},
		{[]string{"acme-corp"}, func(sc string) bool { return sc == "acme-corp" }},
		{[]string{"nowhere"}, func(string) bool { return false }},
		{[]string{""}, func(string) bool { return true }},
		{nil, func(string) bool { return true }},
	} {
		for _, k := range []int{1, 3, 100} {
			var want []Hit // the top k of the unfiltered ranking that match
			for _, h := range all {
				if c.match(scopeOf[h.ID]) && len(want) < k {
					want = append(want, h)
				}
			}
			got := must(l.Search("default", vecFor(1), k, c.places...))
			if !slices.Equal(got, want) {
				t.Errorf("places %q, k %d: got %v, want %v", c.places, k, got, want)
			}
		}
	}
	if _, err := l.Search("default", vecFor(1), 3, "Acme"); !errors.Is(err, ErrBadArgument) {
		t.Errorf("bad path: got %v, want ErrBadArgument", err)
	}
}

// setNow sets the ledger's clock to unix second sec for one test.
func setNow(t *testing.T, sec int64) {
	t.Helper()
	now = func() time.Time { return time.Unix(sec, 0) }
	t.Cleanup(func() { now = time.Now })
}
