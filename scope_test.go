package cheesedb_test

import (
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/govinargo-labs/cheesedb"
)

// openRoot opens a fresh store and agent and returns the whole-agent
// handle.
func openRoot(t *testing.T) *cheesedb.Agent {
	t.Helper()
	s := must(cheesedb.Open(t.TempDir()))
	t.Cleanup(func() { s.Close() })
	ag := must(s.OpenAgent(must(s.CreateAgent("bot"))))
	t.Cleanup(func() { ag.Close() })
	return ag
}

func scoped(t *testing.T, a *cheesedb.Agent, path string, cite ...string) *cheesedb.Agent {
	t.Helper()
	h, err := a.Scope(path, cite...)
	if err != nil {
		t.Fatalf("Scope(%q, %q): %v", path, cite, err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

// vec gives each id its own direction, so a search for vec(id) ranks id
// first.
func vec(id cheesedb.ID) []float32 {
	rng := rand.New(rand.NewPCG(uint64(id), 7))
	v := make([]float32, 8)
	for i := range v {
		v[i] = float32(rng.NormFloat64())
	}
	return v
}

// TestScopedHandles is the support-bot story: two tenants and a shared
// policy. Each tenant's handle writes into its own scope, sees only it
// (and the shared policy it cites), and anything else looks as if it did
// not exist.
func TestScopedHandles(t *testing.T) {
	root := openRoot(t)
	must(0, root.CreateScope("acme", cheesedb.ScopeTenant))
	must(0, root.CreateScope("globex", cheesedb.ScopeTenant))
	must(0, root.CreateScope("policies", cheesedb.ScopeShared))
	must(0, root.CreateIndex("default", 8, ""))

	pol := scoped(t, root, "policies")
	acme := scoped(t, root, "acme", "policies")
	globex := scoped(t, root, "globex", "policies")

	refund := must(pol.AddLot("doc", []byte("refunds within 30 days")))
	invoice := must(acme.AddLot("email", []byte("acme: invoice 42 unpaid")))
	mAcme := must(acme.Remember([]byte("acme may get a refund for 42"), cheesedb.Leg{invoice, refund}))
	gLot := must(globex.AddLot("email", []byte("globex: order 7 late")))
	for _, id := range []cheesedb.ID{refund, invoice, mAcme, gLot} {
		must(0, root.Embed("default", id, vec(id)))
	}

	if it := must(root.Get(mAcme)); it.Scope != "acme" {
		t.Fatalf("Acme's memory is in %q, want acme", it.Scope)
	}

	// Globex cannot see, use, search or recall Acme's items.
	if _, err := globex.Get(invoice); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("globex Get(acme's lot) = %v, want ErrUnknownID", err)
	}
	if _, err := globex.Remember([]byte("x"), cheesedb.Leg{invoice}); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("globex Remember from acme's lot = %v, want ErrUnknownID", err)
	}
	if _, err := globex.Recall(invoice, cheesedb.Fair, cheesedb.Erase); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("globex Recall(acme's lot) = %v, want ErrUnknownID", err)
	}
	if _, err := globex.WouldRecall(invoice, cheesedb.Fair); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("globex WouldRecall(acme's lot) = %v, want ErrUnknownID", err)
	}
	if err := globex.Embed("default", invoice, vec(invoice)); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("globex Embed(acme's lot) = %v, want ErrUnknownID", err)
	}
	for _, h := range must(globex.Search("default", vec(invoice), 10)) {
		if h.ID == invoice || h.ID == mAcme {
			t.Errorf("globex's search returned acme's %d", h.ID)
		}
	}
	if got := must(globex.Active()); len(got) != 0 {
		t.Errorf("globex Active = %v, want none (it has no memories)", got)
	}

	// Acme sees its own items and the shared policy, but may not recall
	// the policy (a cite scope is read only).
	if got := must(acme.Active()); !slices.Equal(got, []cheesedb.ID{mAcme}) {
		t.Errorf("acme Active = %v, want [%d]", got, mAcme)
	}
	if _, err := acme.Get(refund); err != nil {
		t.Errorf("acme Get(policy): %v", err)
	}
	if _, err := acme.Recall(refund, cheesedb.Fair, cheesedb.Untrusted); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("acme Recall(policy) = %v, want ErrUnknownID", err)
	}
	if hits := must(acme.Search("default", vec(gLot), 10)); slices.ContainsFunc(hits, func(h cheesedb.Hit) bool { return h.ID == gLot }) {
		t.Error("acme's search returned globex's lot")
	}

	// Recalling the shared policy (from its own handle) reaches Acme's
	// memory; the policy handle cannot see it, so it is not listed.
	removed := must(pol.Recall(refund, cheesedb.Fair, cheesedb.Untrusted))
	if len(removed) != 0 {
		t.Errorf("the policy handle sees removed %v, want none", removed)
	}
	if it := must(root.Get(mAcme)); it.Alive {
		t.Error("Acme's memory survived the recall of the policy it was built on")
	}
}

// TestScopeHandleRules: a handle only narrows, cite scopes must be visible,
// whole-agent calls need the root handle, and "acme" is not "acme-corp".
func TestScopeHandleRules(t *testing.T) {
	root := openRoot(t)
	acme := scoped(t, root, "acme")

	if _, err := acme.Scope("globex"); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("widening to a sibling: %v, want ErrBadArgument", err)
	}
	if _, err := acme.Scope(""); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("widening to the root: %v, want ErrBadArgument", err)
	}
	if _, err := acme.Scope("acme/billing", "globex"); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("citing what the handle cannot see: %v, want ErrBadArgument", err)
	}
	if _, err := root.Scope("Acme"); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("a bad path: %v, want ErrBadArgument", err)
	}
	billing := scoped(t, acme, "acme/billing")
	if billing.ScopePath() != "acme/billing" {
		t.Errorf("ScopePath = %q", billing.ScopePath())
	}

	for name, call := range map[string]func() error{
		"Compact":     func() error { _, err := acme.Compact(); return err },
		"CreateIndex": func() error { return acme.CreateIndex("x", 8, "") },
		"DropIndex":   func() error { return acme.DropIndex("x") },
		"CreateScope": func() error { return acme.CreateScope("acme/x", cheesedb.ScopePlain) },
	} {
		if err := call(); !errors.Is(err, cheesedb.ErrNeedRoot) {
			t.Errorf("%s on a scoped handle: %v, want ErrNeedRoot", name, err)
		}
	}

	corp := scoped(t, root, "acme-corp")
	lot := must(corp.AddLot("x", []byte("corp")))
	if _, err := acme.Get(lot); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("acme Get(acme-corp's lot) = %v, want ErrUnknownID", err)
	}
	inBilling := must(billing.AddLot("x", []byte("bill")))
	if _, err := acme.Get(inBilling); err != nil {
		t.Errorf("acme cannot see acme/billing below it: %v", err)
	}
	if _, err := billing.Get(must(acme.AddLot("x", []byte("top")))); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("acme/billing sees its parent scope: %v, want ErrUnknownID", err)
	}
}

// TestScopedHandleClose: closing a scoped handle leaves the others open,
// and a closed one refuses calls.
func TestScopedHandleClose(t *testing.T) {
	root := openRoot(t)
	h := must(root.Scope("acme"))
	must(h.AddLot("x", nil))
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AddLot("x", nil); !errors.Is(err, cheesedb.ErrClosed) {
		t.Errorf("a closed scoped handle: %v, want ErrClosed", err)
	}
	if _, err := root.AddLot("x", nil); err != nil {
		t.Errorf("the root handle after closing a scoped one: %v", err)
	}
}

// TestTTLHandle: a TTL handle's writes carry an expiry; it combines with
// a scope; ParseTTL reads days, hours and Go durations and refuses the
// rest; Expire needs the whole-agent handle.
func TestTTLHandle(t *testing.T) {
	root := openRoot(t)
	d := must(cheesedb.ParseTTL("30d"))
	h := must(scoped(t, root, "acme").TTL(d))
	defer h.Close()
	id := must(h.AddLot("x", []byte("short-lived")))
	it := must(root.Get(id))
	want := time.Now().Add(d).Unix()
	if it.Scope != "acme" || it.Expires < want-5 || it.Expires > want+5 {
		t.Fatalf("Get = scope %q, expires %d; want acme and about %d", it.Scope, it.Expires, want)
	}
	if it := must(root.Get(must(root.AddLot("x", nil)))); it.Expires != 0 {
		t.Errorf("the root handle's write expires at %d, want never", it.Expires)
	}
	for in, want := range map[string]time.Duration{"30d": 30 * 24 * time.Hour, "12h": 12 * time.Hour, "90m": 90 * time.Minute, "1h30m": 90 * time.Minute} {
		if got, err := cheesedb.ParseTTL(in); err != nil || got != want {
			t.Errorf("ParseTTL(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0d", "-1h", "d", "1y", "forever"} {
		if _, err := cheesedb.ParseTTL(in); !errors.Is(err, cheesedb.ErrBadArgument) {
			t.Errorf("ParseTTL(%q): %v, want ErrBadArgument", in, err)
		}
	}
	if _, err := root.TTL(time.Millisecond); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("TTL of 1ms: %v, want ErrBadArgument", err)
	}
	if _, err := h.Expire(); !errors.Is(err, cheesedb.ErrNeedRoot) {
		t.Errorf("Expire on a scoped handle: %v, want ErrNeedRoot", err)
	}
	if n, err := root.Expire(); err != nil || n != 0 {
		t.Errorf("Expire with nothing expired: %d, %v", n, err)
	}
}

// TestEraseScopeHandle: EraseScope erases one tenant from the root handle;
// a scoped handle may not, and the other tenant keeps everything.
func TestEraseScopeHandle(t *testing.T) {
	root := openRoot(t)
	for _, p := range []string{"acme", "globex"} {
		if err := root.CreateScope(p, cheesedb.ScopeTenant); err != nil {
			t.Fatal(err)
		}
	}
	acme, globex := scoped(t, root, "acme"), scoped(t, root, "globex")
	a := must(acme.AddLot("email", []byte("acme invoice 42")))
	m := must(acme.Remember([]byte("acme owes 42"), cheesedb.Leg{a}))
	g := must(globex.Remember([]byte("globex is fine"), cheesedb.Leg{must(globex.AddLot("email", []byte("globex")))}))
	if _, err := acme.EraseScope("acme"); !errors.Is(err, cheesedb.ErrNeedRoot) {
		t.Errorf("scoped EraseScope: %v, want ErrNeedRoot", err)
	}
	if got := must(root.EraseScope("acme")); len(got) != 1 || got[0] != m {
		t.Errorf("EraseScope = %v, want [%d]", got, m)
	}
	if it := must(root.Get(m)); it.Alive || it.Data != nil {
		t.Errorf("erased memory: alive %v, text %q", it.Alive, it.Data)
	}
	if got := must(globex.Active()); len(got) != 1 || got[0] != g {
		t.Errorf("globex Active = %v, want [%d]", got, g)
	}
}

// TestFilterHandle: a Filter works inside a scoped handle's view, and
// From must name something the handle can see.
func TestFilterHandle(t *testing.T) {
	root := openRoot(t)
	for _, p := range []string{"acme", "globex"} {
		if err := root.CreateScope(p, cheesedb.ScopeTenant); err != nil {
			t.Fatal(err)
		}
	}
	acme, globex := scoped(t, root, "acme"), scoped(t, root, "globex")
	mail := must(acme.AddLot("email", []byte("acme invoice")))
	chat := must(acme.AddLot("chat", []byte("acme angry")))
	m1 := must(acme.Remember([]byte("acme owes"), cheesedb.Leg{mail}))
	must(acme.Remember([]byte("acme is angry"), cheesedb.Leg{chat}))
	g := must(globex.AddLot("email", []byte("globex invoice")))
	must(globex.Remember([]byte("globex owes"), cheesedb.Leg{g}))

	if got := must(acme.ActiveWhere(cheesedb.Filter{SourceType: "email"})); len(got) != 1 || got[0] != m1 {
		t.Errorf("acme emails = %v, want [%d] (not globex's)", got, m1)
	}
	if _, err := acme.ActiveWhere(cheesedb.Filter{From: g}); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("From globex's lot: %v, want ErrUnknownID", err)
	}
	future := cheesedb.Filter{Since: time.Now().Add(time.Hour)}
	if got := must(root.ActiveWhere(future)); len(got) != 0 {
		t.Errorf("since an hour from now = %v", got)
	}
	week, _ := cheesedb.ParseWhen("7d", time.Unix(1_000_000, 0))
	if week.Unix() != 1_000_000-7*86400 {
		t.Errorf("ParseWhen(7d) = %v", week)
	}
}

// TestScopesAndSources: Scopes lists kinds and live counts, and leaves out
// erased scopes; a scoped handle lists only what it sees. Get shows a
// memory's legs and a lot's source type, and a scoped handle is shown
// only the parents it can see (the rest are counted in Hidden).
func TestScopesAndSources(t *testing.T) {
	root := openRoot(t)
	for p, k := range map[string]cheesedb.ScopeKind{"acme": cheesedb.ScopeTenant, "globex": cheesedb.ScopeTenant, "policies": cheesedb.ScopeShared, "old": cheesedb.ScopePlain} {
		if err := root.CreateScope(p, k); err != nil {
			t.Fatal(err)
		}
	}
	pol := must(scoped(t, root, "policies").AddLot("doc", []byte("refunds within 30 days")))
	acme := scoped(t, root, "acme")
	mail := must(acme.AddLot("email", []byte("acme invoice")))
	withPol := scoped(t, root, "acme", "policies")
	m := must(withPol.Remember([]byte("acme may get a refund"), cheesedb.Leg{mail, pol}, cheesedb.Leg{mail}))
	if _, err := root.EraseScope("old"); err != nil {
		t.Fatal(err)
	}

	got := must(root.Scopes())
	want := []cheesedb.ScopeInfo{{Path: "acme", Kind: cheesedb.ScopeTenant, Live: 2}, {Path: "globex", Kind: cheesedb.ScopeTenant},
		{Path: "policies", Kind: cheesedb.ScopeShared, Live: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("root Scopes = %+v, want %+v", got, want)
	}
	if got := must(acme.Scopes()); len(got) != 1 || got[0].Path != "acme" {
		t.Errorf("acme Scopes = %+v, want only acme", got)
	}

	if it := must(root.Get(mail)); it.SourceType != "email" {
		t.Errorf("lot SourceType = %q", it.SourceType)
	}
	if it := must(withPol.Get(m)); !reflect.DeepEqual(it.Legs, []cheesedb.Leg{{pol, mail}, {mail}}) || it.Hidden != 0 {
		t.Errorf("with the cite: legs %v, hidden %d", it.Legs, it.Hidden)
	}
	if it := must(acme.Get(m)); !reflect.DeepEqual(it.Legs, []cheesedb.Leg{{mail}, {mail}}) || it.Hidden != 1 {
		t.Errorf("without the cite: legs %v, hidden %d, want the policy left out and counted", it.Legs, it.Hidden)
	}
}
