// Command demo is the cheesedb demo for a video: the same story as the
// test (../main.go), on one screen. Each line shows a real call to cheesedb
// (▶) and what it returned (◀). PAUSE=1 stops after each step.
//
// It talks to nothing but a local Ollama (for search embeddings) and writes
// only inside -dir, which must not exist yet. Run it through ../demo.sh.
package main

import (
	"bufio"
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

// Colours and pauses only on a terminal, so a saved log stays plain text.
var (
	tty                                      = isTerminal(os.Stdout) && os.Getenv("NO_COLOR") == ""
	pause                                    = isTerminal(os.Stdin) && os.Getenv("PAUSE") == "1"
	bold, dim, red, green, cyan, yellow, end = colours()
	in                                       = bufio.NewReader(os.Stdin)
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
	tok, err := s.CreateAgent("demo")
	check(err)
	a, err := s.OpenAgent(tok)
	check(err)
	defer a.Close()

	fmt.Printf("%sCHEESEDB%s   %sno LLM needed · search uses %s · ▶ real call  ◀ what it returned%s\n",
		bold, end, dim, *model, end)

	step(1, "Add three sources, the memories learned from them, then the conclusion")
	A := addLot(a, "user message", "I'm allergic to peanuts", "A")
	B := addLot(a, "web page", "The satay sauce is peanut-free", "B")
	C := addLot(a, "doctor's note", "The patient is allergic to peanuts", "C")
	// The program says what each memory was learned from (its legs).
	allergy := remember(a, "The user is allergic to peanuts", "{A} or {C}", cheesedb.Leg{A}, cheesedb.Leg{C})
	sauce := remember(a, "The satay sauce is peanut-free", "{B}", cheesedb.Leg{B})
	safe := remember(a, "The satay is safe for the user", "{allergy AND sauce}", cheesedb.Leg{allergy, sauce})
	fmt.Printf("   %scheesedb records what each memory was built on.%s\n", dim, end)

	// Search needs an embedding per memory, from the same model as the others.
	check(a.CreateIndex("text", 768, *model))
	for _, id := range []cheesedb.ID{allergy, sauce, safe} {
		it, err := a.Get(id)
		check(err)
		check(a.Embed("text", id, embed("search_document: "+string(it.Data))))
	}
	from := map[cheesedb.ID]string{allergy: "A, C", sauce: "B", safe: "conclusion"}

	step(2, "Ask")
	ask(a, from)

	step(3, "Source B was wrong. Delete it, then ask again")
	removed, err := a.Recall(B, cheesedb.Fair, cheesedb.Erase)
	check(err)
	show("Recall(B, Fair, Erase)", fmt.Sprintf("removed %v: the sauce and the conclusion built on it, text erased", removed))
	hits := ask(a, from)
	if slices.Contains(hits, sauce) {
		bad("B's memory is still returned")
	} else {
		good("B's memory is gone")
	}
	if slices.Contains(hits, safe) {
		bad("The conclusion built on B is still returned")
	} else {
		good(`The conclusion built on B is gone: "the satay is safe" is no longer returned`)
	}
	it, err := a.Get(B)
	check(err)
	show("Get(B)", fmt.Sprintf("Alive: %v, Data: %s, SourceType: %q", it.Alive, text(it.Data), it.SourceType))
	_, err = a.Verify()
	show("Verify()", fmt.Sprintf("error: %v (hash chain intact)", err))
	check(err)
	good("It keeps a record that B was deleted, but not its text")

	step(4, "Also delete A (the doctor's note C still says allergic), then ask")
	removed, err = a.Recall(A, cheesedb.Fair, cheesedb.Erase)
	check(err)
	show("Recall(A, Fair, Erase)", fmt.Sprintf("removed %v: nothing else, the allergy still has C", removed))
	from[allergy] = "C"
	hits = ask(a, from)
	if slices.Contains(hits, allergy) {
		good("The allergy is kept (C still backs it)")
	} else {
		bad("The allergy is gone, though C still says it")
	}

	step(5, `Is B's word "peanut-free" still in cheesedb's files? (only B said it)`)
	n := countOnDisk(filepath.Join(*dir, fmt.Sprintf("%x", "demo")), "peanut-free")
	show(`read every file for "peanut-free"`, fmt.Sprintf("found %d times", n))
	if n > 0 {
		bad("B was deleted, but its text is still on disk")
	} else {
		good("B's text is gone from the files")
	}
	fmt.Println()
}

func step(n int, title string) {
	if pause && n > 1 {
		fmt.Printf("%s(Enter)%s", dim, end)
		in.ReadString('\n')
	}
	fmt.Printf("\n%s%s%d  %s%s\n", bold, cyan, n, title, end)
}

// show prints one real call and what it returned, on one line when it fits.
func show(code, result string) {
	if len(code)+len(result) < 95 {
		fmt.Printf("   %s▶ %s%s   ◀ %s\n", yellow, code, end, result)
	} else {
		fmt.Printf("   %s▶ %s%s\n     ◀ %s\n", yellow, code, end, result)
	}
}

func good(text string) { fmt.Printf("   %s✓ %s%s\n", green, text, end) }
func bad(text string)  { fmt.Printf("   %s✗ %s%s\n", red, text, end) }

func text(data []byte) string {
	if data == nil {
		return "nil (erased)"
	}
	return fmt.Sprintf("%q", data)
}

func addLot(a *cheesedb.Agent, kind, text, label string) cheesedb.ID {
	id, err := a.AddLot(kind, []byte(text))
	check(err)
	show(fmt.Sprintf("AddLot(%q, %q)", kind, text), fmt.Sprintf("id %d   (%s)", id, label))
	return id
}

func remember(a *cheesedb.Agent, text, legs string, l ...cheesedb.Leg) cheesedb.ID {
	id, err := a.Remember([]byte(text), l...)
	check(err)
	show(fmt.Sprintf("Remember(%q, %s)", text, legs), fmt.Sprintf("id %d", id))
	return id
}

// ask searches and prints each hit's text (read with Get) and its source.
func ask(a *cheesedb.Agent, from map[cheesedb.ID]string) []cheesedb.ID {
	hits, err := a.Search("text", embed("search_query: "+question), 5)
	check(err)
	noun := "memories"
	if len(hits) == 1 {
		noun = "memory"
	}
	show(fmt.Sprintf("Search(%q)", question), fmt.Sprintf("%d %s:", len(hits), noun))
	var ids []cheesedb.ID
	for i, h := range hits {
		it, err := a.Get(h.ID)
		check(err)
		fmt.Printf("       %d. %s   %s(from %s)%s\n", i+1, it.Data, dim, from[h.ID], end)
		ids = append(ids, h.ID)
	}
	return ids
}

// countOnDisk reads every file under folder and counts word, ignoring case:
// the raw bytes, not cheesedb's API.
func countOnDisk(folder, word string) int {
	needle := []byte(strings.ToLower(word))
	total := 0
	check(filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil // a file that vanished: nothing to read
		}
		total += bytes.Count(bytes.ToLower(data), needle)
		return nil
	}))
	return total
}

// embed asks the local Ollama for one embedding.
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

// isTerminal is a standard-library guess: a character device that is not
// /dev/null (which is one too).
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(st, null)
}

func colours() (string, string, string, string, string, string, string) {
	if !tty {
		return "", "", "", "", "", "", ""
	}
	return "\033[1m", "\033[2m", "\033[31m", "\033[32m", "\033[36m", "\033[33m", "\033[0m"
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
