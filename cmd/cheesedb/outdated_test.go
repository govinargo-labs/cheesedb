package main

import (
	"strings"
	"testing"
)

// remember --replaces hides the old memory from active; recalling the
// outdated record with retract shows it again.
func TestRememberReplacesCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"lot", "bot", "note", "status"},      // 1
		{"remember", "bot", "not built", "1"}, // 2
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	out, err := cliOut(t, "remember", "--kind", "update", "--replaces", "2", "bot", "built", "1")
	if err != nil || !strings.Contains(out, "memory 3; 2 is now outdated (record 4)") {
		t.Fatalf("remember --replaces: %q, %v", out, err)
	}
	if out, _ := cliOut(t, "active", "bot"); strings.Contains(out, "not built") {
		t.Fatalf("active still shows the old memory:\n%s", out)
	}
	if err := cli(t, "remember", "--replaces", "x", "bot", "y", "1"); err == nil || !strings.Contains(err.Error(), "--replaces 56,57") {
		t.Errorf("bad --replaces: %v", err)
	}
	if err := cli(t, "recall", "bot", "4", "fair", "retract"); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if out, _ := cliOut(t, "active", "bot"); !strings.Contains(out, "not built") {
		t.Fatalf("active after undo lacks the old memory:\n%s", out)
	}
}

// remember --kind duplicate hides the old memory and adds a leg for it.
func TestRememberDuplicateCommandLine(t *testing.T) {
	withScopeHome(t)
	for _, line := range [][]string{
		{"agent", "create", "bot"},
		{"lot", "bot", "email", "Tuesday"},             // 1
		{"remember", "bot", "meeting is Tuesday", "1"}, // 2
		{"lot", "bot", "chat", "see you Tuesday"},      // 3
	} {
		if err := cli(t, line...); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	out, err := cliOut(t, "remember", "--kind=duplicate", "--replaces", "2", "bot", "meeting is Tuesday", "3")
	if err != nil || !strings.Contains(out, "memory 4; 2 is now outdated (record 5); this memory also stands on it") {
		t.Fatalf("remember --kind duplicate: %q, %v", out, err)
	}
	if err := cli(t, "remember", "--kind", "update", "bot", "x", "3"); err == nil || !strings.Contains(err.Error(), "kind update needs replaces") {
		t.Errorf("update without --replaces: %v", err)
	}
	if err := cli(t, "remember", "--kind"); err == nil || !strings.Contains(err.Error(), "--kind takes") {
		t.Errorf("--kind without a value: %v", err)
	}
}
