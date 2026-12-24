package main

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/govinargo-labs/cheesedb"
)

// cliOut is cli, returning what the command printed.
func cliOut(t *testing.T, line ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	err = cli(t, line...)
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out), err
}

// TestSummaryCommandLine: a summary of three notes in a tenant loses one;
// recall prints the two left and the exact command to store a new summary
// (cheesedb writes none itself), and that command works.
func TestSummaryCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"scope", "bot", "acme", "tenant"},                                                                              // 1
		{"--scope", "acme", "lot", "bot", "note", "acme pays late"},                                                     // 2
		{"--scope", "acme", "lot", "bot", "note", "acme wants 50% off"},                                                 // 3
		{"--scope", "acme", "lot", "bot", "note", "acme renews in March"},                                               // 4
		{"--scope", "acme", "remember", "--kind", "summary", "bot", "acme: late payer, renews, wants 50% off", "2,3,4"}, // 5
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	if err := cli(t, "remember", "--kind", "summary", "bot", "x", "2", "4"); err == nil {
		t.Error("a summary with two legs was accepted")
	}

	out, err := cliOut(t, "--scope", "acme", "recall", "bot", "3", "fair", "retract_and_erase")
	if err != nil {
		t.Fatal(err)
	}
	want := `cheesedb --scope acme remember --kind summary bot "<new summary>" 2,4`
	if !strings.Contains(out, "summary 5 lost a source; 2 left: [2 4]") || !strings.Contains(out, want) {
		t.Fatalf("recall printed:\n%s\nwant the summary hint and %s", out, want)
	}
	if err := cli(t, "--scope", "acme", "remember", "--kind", "summary", "bot", "acme: late payer, renews in March", "2,4"); err != nil {
		t.Fatalf("the printed command: %v", err)
	}

	scopeFlag = ""
	s, a, err := openAgent(dataDir, "bot")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer a.Close()
	for id, alive := range map[cheesedb.ID]bool{5: false, 7: true} {
		if it, err := a.Get(id); err != nil || it.Role != cheesedb.RoleSummary || it.Alive != alive || it.Scope != "acme" {
			t.Errorf("Get(%d) = %+v, %v; want a summary in acme, alive %v", id, it, err, alive)
		}
	}
}

// TestRecallBecauseCommandLine: "because <id>" keeps the reason, and get
// prints it.
func TestRecallBecauseCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"lot", "bot", "web_page", "Alice studies at Oxford"},           // 1
		{"lot", "bot", "user_message", "the page is wrong: Birmingham"}, // 2
		{"recall", "bot", "1", "fair", "retract_and_erase", "because", "2"},
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%v: %v", line, err)
		}
	}
	out, err := cliOut(t, "get", "bot", "1")
	if err != nil || !strings.Contains(out, "DEAD (because of 2)") {
		t.Fatalf("get: %q, %v", out, err)
	}
	if err := cli(t, "recall", "bot", "2", "fair", "retract_and_erase", "since", "1"); err == nil {
		t.Fatal("a wrong fourth word was accepted")
	}
}
