package ledger

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/govinargo-labs/cheesedb/internal/record"
)

// ttlStory writes, with the clock at t0: lot a (expires t0+100), lot b
// (never), memory m from [a] (expires with a), memory n from [a] or [b]
// (b keeps it alive), memory own from [b] with its own expiry t0+100, and
// embeds them all.
func ttlStory(t *testing.T, l *Ledger, t0 uint32) (a, b, m, n, own ID) {
	t.Helper()
	if err := l.CreateIndex("default", testDims, ""); err != nil {
		t.Fatal(err)
	}
	a = must(l.AddLotIn(Place{Expires: t0 + 100}, "x", []byte("a")))
	b = must(l.AddLot("x", []byte("b")))
	m = must(l.RememberIn(Place{}, []byte("m"), Leg{a}))
	n = must(l.RememberIn(Place{}, []byte("n"), Leg{a}, Leg{b}))
	own = must(l.RememberIn(Place{Expires: t0 + 100}, []byte("own"), Leg{b}))
	for _, id := range []ID{a, b, m, n, own} {
		if err := l.Embed("default", id, vecFor(id)); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// TestExpiryHides: once its time has passed, an item is gone from Get,
// Active and Search, and cannot be a parent, before Expire records
// anything; replay (which never reads the clock) gives the same state,
// and the clock alone hides the same items.
func TestExpiryHides(t *testing.T) {
	t0 := time.Now().Unix() + 1000
	setNow(t, t0)
	dir := t.TempDir()
	l := mustOpen(t, dir)
	a, b, m, n, own := ttlStory(t, l, uint32(t0))
	if got := must(l.ActiveIn()); !slices.Equal(got, []ID{m, n, own}) {
		t.Fatalf("before expiry, Active = %v", got)
	}

	setNow(t, t0+200)
	check := func(l *Ledger) {
		t.Helper()
		for _, id := range []ID{a, m, own} {
			it := must(l.Get(id))
			if !it.Expired || it.Alive || it.Data != nil {
				t.Errorf("Get(%d) = %+v, want expired, not alive, no text", id, it)
			}
		}
		if it := must(l.Get(n)); it.Expired || !it.Alive {
			t.Errorf("Get(n) = %+v: b keeps it alive", it)
		}
		got := must(l.ActiveIn())
		if !slices.Contains(got, n) || slices.ContainsFunc(got, func(id ID) bool { return id == m || id == own }) {
			t.Errorf("Active = %v, want n (%d) and no expired memory", got, n)
		}
		for _, h := range must(l.Search("default", vecFor(a), 10)) {
			if h.ID == a || h.ID == m || h.ID == own {
				t.Errorf("Search returned expired %d", h.ID)
			}
		}
		if _, err := l.RememberIn(Place{}, []byte("x"), Leg{a}); !errors.Is(err, ErrDeadParent) {
			t.Errorf("Remember from an expired lot: %v, want ErrDeadParent", err)
		}
		if _, err := l.RememberIn(Place{}, []byte("x"), Leg{b}); err != nil {
			t.Errorf("Remember from b: %v", err)
		}
	}
	check(l)
	closeNoSnapshot(l)
	l = mustOpen(t, dir)
	defer l.Close()
	if l.st.node(a).dead {
		t.Fatal("replay made an expiry permanent: only Expire may")
	}
	check(l)
}

// TestExpire: Expire recalls (Fair, reason Expired) each item whose own
// expiry passed; the cascade removes what depended on it alone; text
// stays until Compact; a second Expire does nothing; replay agrees.
func TestExpire(t *testing.T) {
	t0 := time.Now().Unix() + 1000
	setNow(t, t0)
	dir := t.TempDir()
	l := mustOpen(t, dir)
	a, b, m, n, own := ttlStory(t, l, uint32(t0))
	if k := must(l.Expire()); k != 0 {
		t.Fatalf("Expire before any expiry recalled %d", k)
	}

	setNow(t, t0+200)
	if k := must(l.Expire()); k != 2 {
		t.Fatalf("Expire recalled %d, want 2 (a and own; m dies with a)", k)
	}
	for id, alive := range map[ID]bool{a: false, b: true, m: false, n: true, own: false} {
		if l.st.node(id).dead == alive {
			t.Errorf("%d: dead = %v, want alive = %v", id, l.st.node(id).dead, alive)
		}
	}
	last := must(l.log.Read(uint64(len(l.st.nodes))))
	if r, _, reason, _, err := decodeRecall(last.Structure, ID(last.ID)); err != nil || reason != Expired || r != own {
		t.Fatalf("the last record recalls %d with reason %d (%v), want %d Expired", r, reason, err, own)
	}
	if it := must(l.Get(a)); it.Redacted {
		t.Error("Expire erased the text; only Compact does")
	}
	if k := must(l.Expire()); k != 0 {
		t.Errorf("a second Expire recalled %d", k)
	}
	if k := must(l.Compact()); k == 0 {
		t.Error("Compact erased nothing after Expire")
	}

	live := l.st
	closeNoSnapshot(l)
	setNow(t, t0) // replay never reads the clock: the same state at any time
	l = mustOpen(t, dir)
	defer l.Close()
	if !reflect.DeepEqual(l.st, live) {
		t.Fatal("replayed state differs from the live one")
	}
}

// TestExpireClockGuard: while the clock reads earlier than the newest
// record's write time, Expire refuses (ErrClock) and changes nothing.
func TestExpireClockGuard(t *testing.T) {
	setNow(t, 1_000_000_000) // 2001; the log stamps records with the real time
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	must(l.AddLotIn(Place{Expires: 1}, "x", nil))
	n := len(l.st.nodes)
	if _, err := l.Expire(); !errors.Is(err, ErrClock) {
		t.Fatalf("Expire with the clock behind: %v, want ErrClock", err)
	}
	if len(l.st.nodes) != n {
		t.Fatal("a refused Expire wrote records")
	}
}

// TestExpireReadsTheLog: Expire acts on the expiry in each item's record,
// not on the state alone, so a state that says "expired" for an item that
// never expires (as a forged snapshot could) makes it hide that item, but
// never recall it.
func TestExpireReadsTheLog(t *testing.T) {
	setNow(t, time.Now().Unix()+1000)
	l := mustOpen(t, t.TempDir())
	defer l.Close()
	id := must(l.AddLot("x", []byte("never expires")))
	l.st.node(id).expires, l.st.expiring = 1, true // what a forged snapshot could say
	if k := must(l.Expire()); k != 0 || l.st.node(id).dead {
		t.Fatalf("Expire recalled %d, dead %v: it trusted the state over the log", k, l.st.node(id).dead)
	}
	if l.st.nodes[len(l.st.nodes)-1].kind == record.TypeRecall {
		t.Fatal("Expire wrote a RECALL")
	}
}

// TestExpireMany: more expired items than one batch holds are all
// recalled, one RECALL each, and replay agrees.
func TestExpireMany(t *testing.T) {
	expireBatch = 10
	t.Cleanup(func() { expireBatch = 1000 })
	t0 := time.Now().Unix() + 1000
	setNow(t, t0)
	dir := t.TempDir()
	l := mustOpen(t, dir)
	n := 2*expireBatch + 7
	for range n {
		must(l.AddLotIn(Place{Expires: uint32(t0 + 10)}, "chat", []byte("old chat line")))
	}
	keep := must(l.AddLot("doc", []byte("kept")))
	before := len(l.st.nodes)
	setNow(t, t0+20)
	if k := must(l.Expire()); k != n {
		t.Fatalf("Expire recalled %d, want %d", k, n)
	}
	if got := len(l.st.nodes) - before; got != n {
		t.Errorf("Expire wrote %d records, want %d", got, n)
	}
	for id := ID(1); id <= ID(n); id++ {
		if !l.st.node(id).dead {
			t.Fatalf("lot %d is alive after Expire", id)
		}
	}
	if l.st.node(keep).dead {
		t.Error("a lot without an expiry died")
	}
	live := l.st
	closeNoSnapshot(l)
	l = mustOpen(t, dir)
	defer l.Close()
	if !reflect.DeepEqual(l.st, live) {
		t.Fatal("replayed state differs from the live one")
	}
}
