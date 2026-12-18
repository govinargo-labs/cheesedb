// Command retract is the retraction case of the comparison on cheesedb:
// not "delete source B" but "source B was wrong, here is the correction".
// The same sources as the demo (../demo); then a correction D arrives, B is
// retracted because of D, and the program writes the corrected conclusion.
// Each line shows a real call to cheesedb (▶) and what it returned (◀).
//
// It talks to nothing but a local Ollama (for search embeddings) and writes
// only inside -dir, which must not exist yet. Run it through ../retract.sh.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/govinargo-labs/cheesedb"
)

var (
	dir    = flag.String("dir", "", "data folder to create (must not exist)")
	ollama = flag.String("ollama", "http://127.0.0.1:11434", "local Ollama, for embeddings")
	model  = flag.String("model", "nomic-embed-text", "embedding model")
)

const question = "Is the satay safe for me to eat?"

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
	tok, err := s.CreateAgent("retract")
	check(err)
	a, err := s.OpenAgent(tok)
	check(err)
	defer a.Close()
	check(a.CreateIndex("text", 768, *model))

	fmt.Printf("CHEESEDB   retraction: source B was wrong, here is the correction · no LLM needed · search uses %s\n", *model)

	step(1, "Add three sources, the memories learned from them, then the conclusion")
	A := addLot(a, "user message", "I'm allergic to peanuts", "A")
	B := addLot(a, "web page", "The satay sauce is peanut-free", "B")
	C := addLot(a, "doctor's note", "The patient is allergic to peanuts", "C")
	allergy := remember(a, "The user is allergic to peanuts", "{A} or {C}", cheesedb.Leg{A}, cheesedb.Leg{C})
	sauce := remember(a, "The satay sauce is peanut-free", "{B}", cheesedb.Leg{B})
	safe := remember(a, "The satay is safe for the user", "{allergy AND sauce}", cheesedb.Leg{allergy, sauce})
	from := map[cheesedb.ID]string{allergy: "A, C", sauce: "B", safe: "allergy + sauce"}

	step(2, "Ask")
	ask(a, from)

	step(3, "A correction arrives: the cook says the sauce contains peanuts")
	D := addLot(a, "user message", "The cook says the satay sauce contains peanuts", "D")
	fix := remember(a, "The satay sauce contains peanuts", "{D}", cheesedb.Leg{D})
	from[fix] = "D"

	step(4, "Retract B because of D (not erased: the history stays)")
	res, err := a.RecallWith(B, cheesedb.Fair, cheesedb.Untrusted, cheesedb.RecallOptions{Cause: D})
	check(err)
	show("RecallWith(B, Fair, Untrusted, Cause: D)",
		fmt.Sprintf("removed %v: the sauce and the conclusion built on it", res.Removed))
	// cheesedb does not reason: the program writes the new conclusion and
	// says what it stands on, like the old one.
	notSafe := remember(a, "The satay is NOT safe for the user", "{allergy AND correction}", cheesedb.Leg{allergy, fix})
	from[notSafe] = "allergy + correction"
	note("The new conclusion is written by the program (or the model through MCP); cheesedb only stores it.")

	step(5, "Ask again")
	hits := ask(a, from)
	verdict(!slices.Contains(hits, sauce), "The wrong claim (peanut-free) is no longer returned", "The wrong claim is still returned")
	verdict(!slices.Contains(hits, safe), `The old conclusion "the satay is safe" is no longer returned`, "The old conclusion is still returned")
	verdict(slices.Contains(hits, notSafe), "The corrected conclusion is returned", "The corrected conclusion is not returned")
	verdict(slices.Contains(hits, allergy), "The allergy is kept (A and C back it)", "The allergy is gone")

	step(6, "Can it say why the old claims were dropped?")
	b, err := a.Get(B)
	check(err)
	show("Get(B)", fmt.Sprintf("Alive: %v, RecalledBecause: %d (D), Data: %q", b.Alive, b.RecalledBecause, b.Data))
	verdict(b.RecalledBecause == D, "B records the correction that retracted it, for good", "B does not record why it was retracted")
	old, err := a.Get(safe)
	check(err)
	show("Get(old conclusion)", fmt.Sprintf("Alive: %v, RecalledBecause: %d, built on %v", old.Alive, old.RecalledBecause, legIDs(old.Legs)))
	note("The old conclusion does not name D itself: follow its legs (Trace) to the sauce, then B, which names D.")
	nc, err := a.Get(notSafe)
	check(err)
	show("Get(new conclusion)", fmt.Sprintf("Alive: %v, built on %v", nc.Alive, legIDs(nc.Legs)))
	note("Nothing links the new conclusion to the old one it replaces; both share the allergy, and D explains B.")

	step(7, "Is the history kept? (a retraction is not an erase)")
	n := countOnDisk(filepath.Join(*dir, fmt.Sprintf("%x", "retract")), "peanut-free")
	show(`read every file for "peanut-free"`, fmt.Sprintf("found %d times", n))
	verdict(n > 0, "B's wrong text is kept on disk for audit (Recall with Erase, or Compact, removes it)", "B's text is gone")
	_, err = a.Verify()
	show("Verify()", fmt.Sprintf("error: %v (hash chain intact)", err))
	check(err)
	fmt.Println()
}

func step(n int, title string) { fmt.Printf("\n%d  %s\n", n, title) }

func show(code, result string) {
	if len(code)+len(result) < 95 {
		fmt.Printf("   ▶ %s   ◀ %s\n", code, result)
	} else {
		fmt.Printf("   ▶ %s\n     ◀ %s\n", code, result)
	}
}

func verdict(ok bool, yes, no string) {
	if ok {
		fmt.Printf("   ✓ %s\n", yes)
	} else {
		fmt.Printf("   ✗ %s\n", no)
	}
}

func note(text string) { fmt.Printf("   · %s\n", text) }

func legIDs(legs []cheesedb.Leg) string {
	var parts []string
	for _, l := range legs {
		parts = append(parts, fmt.Sprint([]cheesedb.ID(l)))
	}
	return strings.Join(parts, " or ")
}

func addLot(a *cheesedb.Agent, kind, text, label string) cheesedb.ID {
	id, err := a.AddLot(kind, []byte(text))
	check(err)
	show(fmt.Sprintf("AddLot(%q, %q)", kind, text), fmt.Sprintf("id %d   (%s)", id, label))
	return id
}

// remember stores a memory and makes it searchable, as the demo does.
func remember(a *cheesedb.Agent, text, legs string, l ...cheesedb.Leg) cheesedb.ID {
	id, err := a.Remember([]byte(text), l...)
	check(err)
	check(a.Embed("text", id, embed("search_document: "+text)))
	show(fmt.Sprintf("Remember(%q, %s)", text, legs), fmt.Sprintf("id %d", id))
	return id
}

func ask(a *cheesedb.Agent, from map[cheesedb.ID]string) []cheesedb.ID {
	hits, err := a.Search("text", embed("search_query: "+question), 5)
	check(err)
	show(fmt.Sprintf("Search(%q)", question), fmt.Sprintf("%d memories:", len(hits)))
	var ids []cheesedb.ID
	for i, h := range hits {
		it, err := a.Get(h.ID)
		check(err)
		fmt.Printf("       %d. %s   (from %s)\n", i+1, it.Data, from[h.ID])
		ids = append(ids, h.ID)
	}
	return ids
}

// countOnDisk reads every file under folder and counts word, ignoring case:
// the raw bytes, not cheesedb's API (the same rule as ../demo).
func countOnDisk(folder, word string) int {
	needle := []byte(strings.ToLower(word))
	total := 0
	check(filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		total += bytes.Count(bytes.ToLower(data), needle)
		return nil
	}))
	return total
}

func embed(text string) []float32 {
	body, _ := json.Marshal(map[string]any{"model": *model, "input": text})
	resp, err := http.Post(*ollama+"/api/embed", "application/json", bytes.NewReader(body))
	check(err)
	defer resp.Body.Close()
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	check(json.NewDecoder(resp.Body).Decode(&out))
	if len(out.Embeddings) != 1 {
		log.Fatalf("ollama: no embedding (status %s)", resp.Status)
	}
	return out.Embeddings[0]
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
