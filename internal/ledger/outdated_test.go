package ledger

import (
	"errors"
	"slices"
	"testing"
)

// The status story: 56 "not built" is replaced by 72 "built". 56 leaves
// Active and search but stays alive and readable, and what was built on
// it lives on. Recalling 72 brings 56 back; so does undoing the outdate.
func TestOutdate(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	a := must(l.AddLotIn(Place{}, "note", []byte("status on Monday")))
	old := must(l.RememberIn(Place{}, []byte("not built"), Leg{a}))
	child := must(l.RememberIn(Place{}, []byte("plan from the old status"), Leg{old}))
	b := must(l.AddLotIn(Place{}, "note", []byte("status on Tuesday")))
	nw := must(l.RememberIn(Place{}, []byte("built"), Leg{b}))

	removed := must(l.RecallWith(old, Fair, Outdated, nw, nil))
	if len(removed) != 0 {
		t.Fatalf("outdate removed %v, want nothing", removed)
	}
	it := must(l.Get(old))
	if !it.Alive || it.OutdatedBy != nw || it.OutdatedRecord == 0 || string(it.Data) != "not built" {
		t.Fatalf("old: %+v; want alive, readable, outdated by %d", it, nw)
	}
	rec := it.OutdatedRecord
	if got, want := l.Active(), []ID{child, nw}; !slices.Equal(got, want) {
		t.Fatalf("Active %v, want %v", got, want)
	}
	in := must(l.keep(nil, Filter{}))
	if in == nil || in[old] || !in[nw] || !in[child] {
		t.Fatalf("search keep: old %v, new %v, child %v; want false, true, true", in[old], in[nw], in[child])
	}

	// Through a reopen, with and without a snapshot, the same.
	for _, snapshot := range []bool{false, true} {
		if snapshot {
			must(0, l.saveSnapshot())
		}
		must(0, l.Close())
		l = mustOpen(t, dir)
		if got := must(l.Get(old)); got.OutdatedRecord != rec || got.OutdatedBy != nw {
			t.Fatalf("reopened (snapshot %v): %+v", snapshot, got)
		}
		if got := l.Active(); slices.Contains(got, old) {
			t.Fatalf("reopened (snapshot %v): Active %v has %d", snapshot, got, old)
		}
	}

	// Undo: recall the outdate record. Nothing dies; old shows again.
	if removed := must(l.RecallWith(rec, Fair, Untrusted, 0, nil)); len(removed) != 0 {
		t.Fatalf("undo removed %v", removed)
	}
	if got := must(l.Get(old)); got.OutdatedRecord != 0 || !got.Alive {
		t.Fatalf("after undo: %+v", got)
	}
	if got, want := l.Active(), []ID{old, child, nw}; !slices.Equal(got, want) {
		t.Fatalf("after undo: Active %v, want %v", got, want)
	}
	// An undone outdate cannot be undone again; the memory can be outdated again.
	if _, err := l.RecallWith(rec, Fair, Untrusted, 0, nil); !errors.Is(err, ErrUnknownID) {
		t.Fatalf("second undo: %v, want ErrUnknownID", err)
	}
	must(l.RecallWith(old, Fair, Outdated, nw, nil))

	// Recalling the replacement brings old back, with no record.
	must(l.Recall(nw, Fair, Untrusted))
	if got := must(l.Get(old)); got.OutdatedRecord != 0 {
		t.Fatalf("replacement recalled: %+v, want shown again", got)
	}
	if got, want := l.Active(), []ID{old, child}; !slices.Equal(got, want) {
		t.Fatalf("replacement recalled: Active %v, want %v", got, want)
	}
	for _, snapshot := range []bool{false, true} {
		if snapshot {
			must(0, l.saveSnapshot())
		}
		must(0, l.Close())
		l = mustOpen(t, dir)
		if got, want := l.Active(), []ID{old, child}; !slices.Equal(got, want) {
			t.Fatalf("reopened (snapshot %v): Active %v, want %v", snapshot, got, want)
		}
	}
	must(0, l.Close())
}

// 56 replaced by 72, 72 by 76: only 76 shows. Recalling 76 brings 72
// back, and 56 stays hidden behind it. Retiring hides with no replacement.
func TestOutdateChainAndRetire(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := must(l.AddLotIn(Place{}, "note", []byte("n")))
	m1 := must(l.RememberIn(Place{}, []byte("one"), Leg{lot}))
	m2 := must(l.RememberIn(Place{}, []byte("two"), Leg{lot}))
	m3 := must(l.RememberIn(Place{}, []byte("three"), Leg{lot}))
	must(l.RecallWith(m1, Fair, Outdated, m2, nil))
	must(l.RecallWith(m2, Fair, Outdated, m3, nil))
	if got := l.Active(); !slices.Equal(got, []ID{m3}) {
		t.Fatalf("chain: Active %v, want [%d]", got, m3)
	}
	must(l.Recall(m3, Fair, Untrusted))
	if got := l.Active(); !slices.Equal(got, []ID{m2}) {
		t.Fatalf("after recalling the newest: Active %v, want [%d]", got, m2)
	}
	must(l.RecallWith(m2, Fair, Outdated, 0, nil))
	if got := l.Active(); len(got) != 0 {
		t.Fatalf("retired: Active %v, want none", got)
	}
	if it := must(l.Get(m2)); it.OutdatedRecord == 0 || it.OutdatedBy != 0 {
		t.Fatalf("retired: %+v", it)
	}
}

// Every refusal writes nothing.
func TestOutdateRefused(t *testing.T) {
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	x := must(l.AddLotIn(Place{}, "note", []byte("x")))
	y := must(l.RememberIn(Place{}, []byte("y"), Leg{x}))
	z := must(l.RememberIn(Place{}, []byte("z"), Leg{x}))
	w := must(l.RememberIn(Place{}, []byte("w"), Leg{x}))
	must(l.RecallWith(w, Fair, Outdated, z, nil)) // w hidden by z
	dead := must(l.RememberIn(Place{}, []byte("gone"), Leg{x}))
	must(l.Recall(dead, Fair, Untrusted))
	plainRecall := ID(len(l.st.nodes)) // the RECALL record just written

	cases := []struct {
		name       string
		target, by ID
		m          Mode
		r          Reason
		want       error
	}{
		{"lot", x, 0, Fair, Outdated, ErrBadArgument},
		{"dead target", dead, 0, Fair, Outdated, ErrDeadParent},
		{"dead replacement", y, dead, Fair, Outdated, ErrDeadParent},
		{"replaces itself", y, y, Fair, Outdated, ErrBadArgument},
		{"replacement is a lot", y, x, Fair, Outdated, ErrBadArgument},
		{"replacement hidden", y, w, Fair, Outdated, ErrBadArgument},
		{"already hidden", w, y, Fair, Outdated, ErrBadArgument},
		{"strict", y, z, Strict, Outdated, ErrBadArgument},
		{"plain recall record", plainRecall, 0, Fair, Untrusted, ErrUnknownID},
		{"unknown", 999, 0, Fair, Outdated, ErrUnknownID},
	}
	for _, c := range cases {
		before := len(l.st.nodes)
		if _, err := l.RecallWith(c.target, c.m, c.r, c.by, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if len(l.st.nodes) != before {
			t.Errorf("%s: wrote a record", c.name)
		}
	}

	// Undo takes Fair and Untrusted only.
	rec := must(l.Get(w)).OutdatedRecord
	for _, c := range []struct {
		m Mode
		r Reason
	}{{Strict, Untrusted}, {Fair, Erase}} {
		if _, err := l.RecallWith(rec, c.m, c.r, 0, nil); !errors.Is(err, ErrBadArgument) {
			t.Errorf("undo with %v/%v: %v, want ErrBadArgument", c.m, c.r, err)
		}
	}

	// A memory in a tenant cannot hide one outside it: the root memory
	// may not depend on the tenant. The other way round is fine.
	l3 := mustOpen(t, t.TempDir())
	defer l3.Close()
	must(0, l3.CreateScope("t", Tenant))
	rl := must(l3.AddLotIn(Place{}, "note", []byte("shared fact")))
	root := must(l3.RememberIn(Place{}, []byte("root"), Leg{rl}))
	tl := must(l3.AddLotIn(Place{Scope: "t"}, "note", []byte("t")))
	inT := must(l3.RememberIn(Place{Scope: "t"}, []byte("in t"), Leg{tl}))
	if _, err := l3.RecallWith(root, Fair, Outdated, inT, nil); !errors.Is(err, ErrScopeLink) {
		t.Errorf("tenant hides root: %v, want ErrScopeLink", err)
	}
	inT2 := must(l3.RememberIn(Place{Scope: "t"}, []byte("in t, older"), Leg{tl}))
	must(l3.RecallWith(inT2, Fair, Outdated, inT, nil))
}

// A replacement that expires brings the old memory back, as one that is
// recalled does. (ActiveIn, not Active: Active leaves expiry to its callers.)
func TestOutdateReplacementExpires(t *testing.T) {
	setNow(t, 50)
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	lot := must(l.AddLotIn(Place{}, "note", []byte("n")))
	old := must(l.RememberIn(Place{}, []byte("old"), Leg{lot}))
	nw := must(l.RememberIn(Place{Expires: 100}, []byte("new, for a while"), Leg{lot}))
	must(l.RecallWith(old, Fair, Outdated, nw, nil))
	if got := must(l.ActiveIn()); !slices.Equal(got, []ID{nw}) {
		t.Fatalf("before the expiry: Active %v, want [%d]", got, nw)
	}
	setNow(t, 200)
	if got := must(l.ActiveIn()); !slices.Equal(got, []ID{old}) {
		t.Fatalf("after the expiry: Active %v, want [%d]", got, old)
	}
	if it := must(l.Get(old)); it.OutdatedRecord != 0 {
		t.Fatalf("after the expiry: %+v, want not hidden", it)
	}
}
