// Command cheesedb runs the timing part of issue #51's comparison test on
// cheesedb, the reference the other tools in bench/compare are measured
// against: delete a source that n memories depend on. The story part is
// ./demo (run.sh runs both).
//
// It talks to nothing and writes only inside -dir, which must not exist yet.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"time"

	"github.com/govinargo-labs/cheesedb"
)

var (
	dir  = flag.String("dir", "", "data folder to create (must not exist)")
	n    = flag.Int("n", 10000, "memories that depend on the deleted source in part 2")
	runs = flag.Int("runs", 3, "repeats of part 2")
)

func main() {
	flag.Parse()
	if *dir == "" {
		log.Fatal("-dir is required")
	}
	if _, err := os.Stat(*dir); err == nil {
		log.Fatalf("%s exists; give a new folder so nothing of yours is touched", *dir)
	}
	s, err := cheesedb.Open(*dir)
	check(err)
	defer s.Close()

	for _, deep := range []bool{false, true} {
		for _, reason := range []cheesedb.Reason{cheesedb.Untrusted, cheesedb.Erase} {
			for r := 1; r <= *runs; r++ {
				timing(s, r, deep, reason)
			}
		}
	}
}

// timing is part 2: a source with n memories built on it, then one delete.
// deep=false: every memory depends on the source directly (what the other
// tools can model). deep=true: 10% depend on it directly and each of the
// rest is a conclusion built on an earlier memory and a second, unrelated
// source, so the delete has to follow chains of conclusions.
//
// reason Untrusted hides the memories (their text stays on disk until
// Compact); Erase also removes their text from disk before it returns.
func timing(s *cheesedb.Store, run int, deep bool, reason cheesedb.Reason) {
	kind := "direct"
	if deep {
		kind = "deep"
	}
	rname := "Untrusted"
	if reason == cheesedb.Erase {
		rname = "Erase"
	}
	name := fmt.Sprintf("timing-%s-%s-%d", kind, rname, run)
	tok, err := s.CreateAgent(name)
	check(err)
	a, err := s.OpenAgent(tok)
	check(err)
	defer a.Close()

	src, err := a.AddLot("web page", []byte("source with many dependants"))
	check(err)
	other, err := a.AddLot("user message", []byte("an unrelated source that stays"))
	check(err)
	ids := make([]cheesedb.ID, 0, *n)
	writes := make([]time.Duration, 0, *n)
	for i := 0; i < *n; i++ {
		text := []byte(fmt.Sprintf("fact %d: satay batch %d is peanut-free", i, i))
		leg := cheesedb.Leg{src}
		if deep && i >= *n/10 {
			leg = cheesedb.Leg{ids[i-*n/10], other} // built on an earlier memory
		}
		t0 := time.Now()
		id, err := a.Remember(text, leg)
		writes = append(writes, time.Since(t0))
		check(err)
		ids = append(ids, id)
	}
	t0 := time.Now()
	removed, err := a.Recall(src, cheesedb.Fair, reason) // removed lists the dependants, not src
	took := time.Since(t0)
	check(err)
	fmt.Printf("== part 2 %s %s run %d: remember median %v; delete source with %d dependants: %v, removed %d\n",
		kind, rname, run, median(writes), *n, took, len(removed))
	left, err := a.Active()
	check(err)
	fmt.Printf("   memories still active after delete: %d\n", len(left))
}

func median(d []time.Duration) time.Duration {
	c := slices.Clone(d)
	slices.Sort(c)
	return c[len(c)/2]
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
