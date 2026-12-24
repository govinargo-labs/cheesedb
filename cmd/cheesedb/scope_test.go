package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/govinargo-labs/cheesedb"
)

// cli runs one cheesedb command line in a temporary home (set by
// withScopeHome), as a person would type it.
func cli(t *testing.T, line ...string) error {
	t.Helper()
	return run(line)
}

func withScopeHome(t *testing.T) {
	t.Helper()
	t.Setenv("CHEESEDB_DIR", t.TempDir())
	if err := setDirs(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { scopeFlag, citeFlags, ttlFlag = "", nil, "" })
}

// TestScopeCommandLine: --scope puts writes into a scope and limits what
// a command sees; --cite adds read-only scopes; tenants cannot see or use
// each other; find, which reads the raw files, refuses a scope.
func TestScopeCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"scope", "bot", "acme", "tenant"},
		{"scope", "bot", "globex", "tenant"},
		{"scope", "bot", "policies", "shared"},
		{"--scope", "policies", "lot", "bot", "doc", "refunds within 30 days"},                 // 4
		{"--scope", "acme", "lot", "bot", "email", "acme: invoice 42 unpaid"},                  // 5
		{"--scope=acme", "--cite=policies", "remember", "bot", "acme may get a refund", "5,4"}, // 6
		{"--scope", "globex", "lot", "bot", "email", "globex: order 7 late"},                   // 7
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}

	// Look at the result with the whole-agent handle.
	scopeFlag, citeFlags = "", nil
	s, a, err := openAgent(dataDir, "bot")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[cheesedb.ID]string{4: "policies", 5: "acme", 6: "acme", 7: "globex"} {
		if it, err := a.Get(id); err != nil || it.Scope != want {
			t.Errorf("Get(%d) = scope %q, %v; want %q", id, it.Scope, err, want)
		}
	}
	a.Close()
	s.Close()

	refused := []struct {
		line []string
		want error
	}{
		{[]string{"--scope", "globex", "get", "bot", "5"}, cheesedb.ErrUnknownID},
		{[]string{"--scope", "globex", "remember", "bot", "stolen", "5"}, cheesedb.ErrUnknownID},
		{[]string{"--scope", "globex", "recall", "bot", "5", "fair", "retract_and_erase"}, cheesedb.ErrUnknownID},
		{[]string{"--scope", "acme", "remember", "bot", "no cite given", "4"}, cheesedb.ErrUnknownID},
		{[]string{"--scope", "acme", "--cite", "policies", "recall", "bot", "4", "fair", "retract"}, cheesedb.ErrUnknownID},
		{[]string{"--scope", "acme", "compact", "bot"}, cheesedb.ErrNeedRoot},
		{[]string{"--scope", "acme", "scope", "bot", "acme/x", "plain"}, cheesedb.ErrNeedRoot},
		{[]string{"--scope", "Acme", "get", "bot", "5"}, cheesedb.ErrBadArgument},
	}
	for _, r := range refused {
		if err := cli(t, r.line...); !errors.Is(err, r.want) {
			t.Errorf("%q: got %v, want %v", r.line, err, r.want)
		}
	}
	for _, line := range [][]string{
		{"--scope", "acme", "find", "bot", "invoice"},
		{"--scope", "acme", "agent", "create", "x"},
		{"--scope"},
	} {
		if err := cli(t, line...); err == nil {
			t.Errorf("%q was accepted", line)
		}
	}
}

// TestScopeMCP: an MCP session started with --scope sees only that
// scope: the model can neither read nor use another tenant's items, and
// list_memories shows only its own.
func TestScopeMCP(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"scope", "bot", "acme", "tenant"},
		{"scope", "bot", "globex", "tenant"},
		{"--scope", "globex", "lot", "bot", "email", "globex secret"},  // 3
		{"--scope", "globex", "remember", "bot", "globex owes 9", "3"}, // 4
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	if _, err := takeScopeFlags([]string{"--scope", "acme"}); err != nil {
		t.Fatal(err)
	}
	open := func() (*cheesedb.Store, *cheesedb.Agent, error) { return openAgent(dataDir, "bot") }
	sess := startSession(t, host(open, nil))
	if got := sess.tool("1", "add_lot", `{"source_type":"chat","text":"acme hello"}`); got != "lot 5" {
		t.Fatalf("add_lot = %q", got)
	}
	if got := sess.tool("2", "list_memories", `{}`); strings.Contains(got, "globex") {
		t.Errorf("list_memories shows globex: %q", got)
	}
	if got := sess.tool("3", "get", `{"id":4}`); strings.Contains(got, "globex owes") {
		t.Errorf("get of globex's memory: %q", got)
	}
	if got := sess.tool("4", "remember", `{"text":"x","legs":[[3]]}`); strings.HasPrefix(got, "memory ") {
		t.Errorf("remember from globex's lot was accepted: %q", got)
	}
}

// TestTTLCommandLine: --ttl makes what a command writes expire; once the
// time has passed it is hidden at once, and the next command records the
// expiry for good (a RECALL with reason Expired), with what depended on
// it alone. A bad --ttl is refused before anything is written.
func TestTTLCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"lot", "bot", "--ttl", "1s", "chat", "the door code is 4321"}, // 1
		{"remember", "bot", "door code 4321", "1"},                     // 2, dies with 1
		{"lot", "bot", "note", "keep me"},                              // 3
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	if err := cli(t, "lot", "bot", "--ttl", "1y", "x", "y"); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Fatalf("--ttl 1y: %v, want ErrBadArgument", err)
	}
	time.Sleep(2100 * time.Millisecond)

	scopeFlag, citeFlags, ttlFlag = "", nil, ""
	s, a, err := openAgent(dataDir, "bot") // runs Expire first, as every command does
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer a.Close()
	for id, alive := range map[cheesedb.ID]bool{1: false, 2: false, 3: true} {
		if it, err := a.Get(id); err != nil || it.Alive != alive {
			t.Errorf("Get(%d) = alive %v, %v; want %v", id, it.Alive, err, alive)
		}
	}
	if it, _ := a.Get(1); it.Expired {
		t.Error("lot 1 is only hidden: the command did not record its expiry")
	}
	if n, err := a.Expire(); err != nil || n != 0 {
		t.Errorf("Expire after the command's: %d, %v; want nothing left", n, err)
	}
}

// TestTTLMCP: the model can give remember and add_lot a ttl.
func TestTTLMCP(t *testing.T) {
	withScopeHome(t)
	if err := cli(t, "agent", "create", "bot"); err != nil {
		t.Fatal(err)
	}
	open := func() (*cheesedb.Store, *cheesedb.Agent, error) { return openAgent(dataDir, "bot") }
	sess := startSession(t, host(open, nil))
	if got := sess.tool("1", "add_lot", `{"source_type":"chat","text":"hi","ttl":"30d"}`); got != "lot 1" {
		t.Fatalf("add_lot = %q", got)
	}
	if got := sess.tool("2", "remember", `{"text":"said hi","legs":[[1]],"ttl":"12h"}`); got != "memory 2" {
		t.Fatalf("remember = %q", got)
	}
	if got := sess.tool("3", "remember", `{"text":"x","legs":[[1]],"ttl":"soon"}`); strings.HasPrefix(got, "memory") {
		t.Fatalf("a bad ttl was accepted: %q", got)
	}
	s, a, err := openAgent(dataDir, "bot")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer a.Close()
	lot, mem := must(a.Get(1)), must(a.Get(2))
	day := time.Now().Add(30 * 24 * time.Hour).Unix()
	half := time.Now().Add(12 * time.Hour).Unix()
	if lot.Expires < day-5 || lot.Expires > day+5 || mem.Expires < half-5 || mem.Expires > half+5 {
		t.Fatalf("expires lot %d, memory %d; want about %d and %d", lot.Expires, mem.Expires, day, half)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestEraseScopeCommandLine: erase-scope erases a tenant and refuses a
// scoped handle.
func TestEraseScopeCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"scope", "bot", "acme", "tenant"},
		{"--scope", "acme", "lot", "bot", "email", "acme: invoice 42 unpaid"}, // 2
		{"--scope", "acme", "remember", "bot", "acme owes 42", "2"},           // 3
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%v: %v", line, err)
		}
	}
	if err := cli(t, "--scope", "acme", "erase-scope", "bot", "acme"); !errors.Is(err, cheesedb.ErrNeedRoot) {
		t.Errorf("erase-scope under --scope: %v, want ErrNeedRoot", err)
	}
	out, err := cliOut(t, "erase-scope", "bot", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "memories removed: [3]") {
		t.Errorf("erase-scope printed %q", out)
	}
	if err := cli(t, "erase-scope", "bot", "acme"); !errors.Is(err, cheesedb.ErrUnknownID) {
		t.Errorf("erasing it again: %v, want ErrUnknownID", err)
	}
}

// TestFilterCommandLine: --type, --from, --since and --until narrow
// active; other commands refuse them.
func TestFilterCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"lot", "bot", "email", "invoice 42 unpaid"}, // 1
		{"lot", "bot", "chat", "customer is angry"},  // 2
		{"remember", "bot", "owes 42", "1"},          // 3
		{"remember", "bot", "is angry", "2"},         // 4
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%v: %v", line, err)
		}
	}
	for _, tc := range []struct {
		line       []string
		has, hasnt string
	}{
		{[]string{"active", "bot", "--type", "email"}, "owes 42", "is angry"},
		{[]string{"--from=2", "active", "bot"}, "is angry", "owes 42"},
		{[]string{"active", "bot", "--since", "1h"}, "is angry", "(no live memories)"},
		{[]string{"active", "bot", "--until", "2000-01-01"}, "(no live memories)", "owes"},
	} {
		out, err := cliOut(t, tc.line...)
		if err != nil {
			t.Fatalf("%v: %v", tc.line, err)
		}
		if !strings.Contains(out, tc.has) || strings.Contains(out, tc.hasnt) {
			t.Errorf("%v printed %q, want %q and not %q", tc.line, out, tc.has, tc.hasnt)
		}
	}
	if err := cli(t, "show", "bot", "--type", "email"); err == nil {
		t.Error("show took --type")
	}
	if err := cli(t, "active", "bot", "--since", "yesterday"); !errors.Is(err, cheesedb.ErrBadArgument) {
		t.Errorf("a bad --since: %v, want ErrBadArgument", err)
	}
}
