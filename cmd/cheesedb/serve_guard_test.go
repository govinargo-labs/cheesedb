package main

import (
	"io"
	"strings"
	"testing"
)

// serve --guard uses llm.conf's guard and does not start without one; with
// no flag it checks nothing.
func TestServeGuard(t *testing.T) {
	useHome(t, "")
	t.Setenv(llmSettings["guard"], "")
	if _, err := serveGuard(true, io.Discard); err == nil || !strings.Contains(err.Error(), "needs a guard") {
		t.Errorf("--guard with none set: %v", err)
	}
	t.Setenv(llmSettings["guard"], "tiny")
	var notes strings.Builder
	if g, err := serveGuard(false, &notes); g != nil || err != nil || !strings.Contains(notes.String(), "without --guard") {
		t.Errorf("no flag: guard %v, %v, note %q", g != nil, err, notes.String())
	}
	g, err := serveGuard(true, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s := newHTTPSession(nil, nil, io.Discard, g)
	if s.h.Guard == nil || s.h.Confirm != nil {
		t.Error("/mcp must check texts and have nobody to ask")
	}
}
