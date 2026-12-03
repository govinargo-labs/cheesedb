package cheesedb_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/govinargo-labs/cheesedb"
)

// TestSummarize: a summary of three notes loses one to a recall; it dies,
// Rewritable names the two left, and a new summary of those is stored. A
// tenant handle cannot summarize another tenant's notes.
func TestSummarize(t *testing.T) {
	root := openRoot(t)
	acme := scoped(t, root, "acme")
	a := must(acme.AddLot("note", []byte("acme pays late")))
	b := must(acme.AddLot("note", []byte("acme wants a discount (forged)")))
	c := must(acme.AddLot("note", []byte("acme renews in March")))
	s := must(acme.Summarize([]byte("acme: late payer, renews in March, wants a discount"), a, b, c))
	if it := must(acme.Get(s)); it.Role != cheesedb.RoleSummary || it.Scope != "acme" {
		t.Fatalf("Get(summary) = role %d in %q, want a summary in acme", it.Role, it.Scope)
	}

	removed := must(acme.Recall(b, cheesedb.Fair, cheesedb.Erase))
	got := must(acme.Rewritable(b, removed))
	want := []cheesedb.Rewrite{{Summary: s, Sources: []cheesedb.ID{a, c}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Rewritable = %+v, want %+v", got, want)
	}
	if it := must(acme.Get(s)); it.Alive {
		t.Fatal("the summary of a recalled note is still alive")
	}
	if _, err := acme.Summarize([]byte("acme: late payer, renews in March"), got[0].Sources...); err != nil {
		t.Fatalf("a new summary from the rest: %v", err)
	}

	// A summary that also used a cited policy: a handle without the
	// cite is told only the sources it can see.
	pol := must(scoped(t, root, "policies").AddLot("doc", []byte("discounts need approval")))
	withPol := scoped(t, root, "acme", "policies")
	d := must(acme.AddLot("note", []byte("acme asked again")))
	s2 := must(withPol.Summarize([]byte("acme: discount needs approval"), a, d, pol))
	removed = must(acme.Recall(d, cheesedb.Fair, cheesedb.Untrusted))
	want = []cheesedb.Rewrite{{Summary: s2, Sources: []cheesedb.ID{a}}}
	if got := must(acme.Rewritable(d, removed)); !reflect.DeepEqual(got, want) {
		t.Errorf("without the cite, Rewritable = %+v, want %+v (no policy id)", got, want)
	}

	globex := scoped(t, root, "globex")
	if _, err := globex.Summarize([]byte("x"), a); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("globex summarizing acme's note: %v, want ErrUnknownID", err)
	}
	if _, err := acme.Summarize([]byte("x")); !errors.Is(err, cheesedb.ErrBadLegs) {
		t.Errorf("a summary of nothing: %v, want ErrBadLegs", err)
	}
}
