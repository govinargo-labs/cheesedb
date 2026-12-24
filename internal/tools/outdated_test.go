package tools

import (
	"strings"
	"testing"
)

// A status changes: remember the new one with replaces. The old one leaves
// the list but get still reads it, with the record to undo it by; recalling
// that record (no confirm code: nothing is removed) brings it back.
func TestRememberReplaces(t *testing.T) {
	a := newAgent(t)
	h := hostFor(a, nil)
	call(t, a, "add_lot", `{"source_type":"note","text":"Monday: not built"}`)                           // 1
	call(t, a, "remember", `{"text":"design not built","legs":[[1]]}`)                                   // 2
	call(t, a, "add_lot", `{"source_type":"note","text":"Tuesday: built"}`)                              // 3
	out := call(t, a, "remember", `{"text":"design built","legs":[[3]],"kind":"update","replaces":[2]}`) // 4, record 5
	if want := "memory 4; 2 is now outdated (record 5)"; out != want {
		t.Fatalf("remember: %q, want %q", out, want)
	}
	if out := call(t, a, "list_memories", `{}`); strings.Contains(out, "not built") || !strings.Contains(out, "design built") {
		t.Fatalf("list after replace:\n%s", out)
	}
	if out := call(t, a, "get", `{"id":2}`); !strings.Contains(out, "outdated by record 5, see 4") || !strings.Contains(out, "design not built") {
		t.Fatalf("get 2: %q", out)
	}
	if out := call(t, a, "trace", `{"id":2}`); !strings.Contains(out, "outdated by record 5, see 4") {
		t.Fatalf("trace 2: %q", out)
	}

	out, err := Call(h, "recall", []byte(`{"id":5}`))
	if err != nil || !strings.Contains(out, "shows again") {
		t.Fatalf("undo: %q, %v", out, err)
	}
	if out := call(t, a, "list_memories", `{}`); !strings.Contains(out, "not built") {
		t.Fatalf("list after undo:\n%s", out)
	}
	if out := call(t, a, "get", `{"id":2}`); strings.Contains(out, "outdated") {
		t.Fatalf("get 2 after undo: %q", out)
	}
}

// Bad replaces are refused before anything is written, in plain words.
func TestRememberReplacesRefused(t *testing.T) {
	a := newAgent(t)
	h := hostFor(a, nil)
	call(t, a, "add_lot", `{"source_type":"note","text":"n"}`) // 1
	call(t, a, "remember", `{"text":"old","legs":[[1]]}`)      // 2
	call(t, a, "remember", `{"text":"new","legs":[[1]],"kind":"update","replaces":[2]}`)
	for args, want := range map[string]string{
		`{"text":"x","legs":[[1]],"kind":"update","replaces":[1]}`:   "which is a lot",
		`{"text":"x","legs":[[1]],"kind":"update","replaces":[2]}`:   "already outdated",
		`{"text":"x","legs":[[1]],"kind":"update","replaces":[3,3]}`: "each once",
		`{"text":"x","legs":[[1]],"kind":"update","replaces":[99]}`:  "99",
		`{"text":"x","legs":[[1]],"replaces":[1]}`:                   "only goes with kind update or duplicate",
		`{"text":"x","legs":[[1]],"kind":"update"}`:                  "kind update needs replaces",
		`{"text":"x","legs":[[1]],"kind":"duplicate"}`:               "kind duplicate needs replaces",
		`{"text":"x","legs":[[1]],"kind":"summary","replaces":[2]}`:  "only goes with kind update or duplicate",
		`{"text":"x","legs":[[1]],"kind":"merge","replaces":[2]}`:    "not one of memory, summary, update, duplicate",
	} {
		before, _ := a.Active()
		_, err := Call(h, "remember", []byte(args))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %q", args, err, want)
		}
		if after, _ := a.Active(); len(after) != len(before) {
			t.Errorf("%s: wrote a memory", args)
		}
	}
	if _, err := Call(h, "recall", []byte(`{"id":2,"action":"delete"}`)); err == nil || !strings.Contains(err.Error(), "retract_and_erase or retract") {
		t.Errorf("unknown action: %v", err)
	}
}

// A second source says the same thing: kind duplicate hides the old memory.
// The new one stands on its own source only, so recalling that source
// brings the old one back.
func TestRememberDuplicate(t *testing.T) {
	a := newAgent(t)
	call(t, a, "add_lot", `{"source_type":"email","text":"meeting is Tuesday"}`) // 1
	call(t, a, "remember", `{"text":"meeting is Tuesday","legs":[[1]]}`)         // 2
	call(t, a, "add_lot", `{"source_type":"chat","text":"see you Tuesday"}`)     // 3
	out := call(t, a, "remember", `{"text":"meeting is Tuesday","legs":[[3]],"kind":"duplicate","replaces":[2]}`)
	if want := "memory 4; 2 is now outdated (record 5)"; out != want {
		t.Fatalf("remember: %q, want %q", out, want)
	}
	call(t, a, "recall", `{"id":3}`)
	if it, err := a.Get(4); err != nil || it.Alive {
		t.Fatalf("memory 4 after recalling its source: %+v, %v, want dead", it, err)
	}
	if it, err := a.Get(2); err != nil || !it.Alive || it.OutdatedRecord != 0 {
		t.Fatalf("memory 2 after recalling the new source: %+v, %v, want shown again", it, err)
	}
}
