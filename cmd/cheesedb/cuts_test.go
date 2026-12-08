package main

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// After a cut, every command warns, once, even when it opens the agent
// several times (forget, search, ask and remember go through openNoted).
func TestCommandsWarnAfterCut(t *testing.T) {
	useHome(t, "")
	for _, args := range [][]string{
		{"agent", "create", "alice"},
		{"lot", "alice", "contract", "pay account 2044"},
		{"remember", "alice", "pay Acme to account 2044", "1"},
	} {
		if err := run(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	seg := filepath.Join(dataDir, hex.EncodeToString([]byte("alice")), "000001.seg")
	b, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(seg, b, 0o600); err != nil {
		t.Fatal(err)
	}

	cutWarned = false // as run does at the start of each command
	var out bytes.Buffer
	for range 2 {
		s, a, err := openNoted(&out, "alice")
		if err != nil {
			t.Fatal(err)
		}
		a.Close()
		s.Close()
	}
	if n := strings.Count(out.String(), "warning: the end of this agent's log was cut off"); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, out.String())
	}
	if err := run([]string{"verify", "alice"}); err == nil || !strings.Contains(err.Error(), "NOT OK") {
		t.Errorf("verify after a cut = %v, want NOT OK", err)
	}
}
