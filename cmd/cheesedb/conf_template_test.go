package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// templateHome points the command at a home folder that does not exist yet,
// with no model settings in the environment, and returns where llm.conf goes.
func templateHome(t *testing.T) string {
	t.Helper()
	old := homeDir
	homeDir = filepath.Join(t.TempDir(), "home")
	t.Cleanup(func() { homeDir = old })
	for _, v := range llmSettings {
		t.Setenv(v, "")
	}
	return filepath.Join(homeDir, "llm.conf")
}

// checkTemplate fails unless path holds exactly the template, private to
// this user.
func checkTemplate(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no template: %v", err)
	}
	if string(b) != confTemplate {
		t.Errorf("llm.conf is not the template:\n%s", b)
	}
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("llm.conf mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestFirstLLMCommandWritesATemplateOnce(t *testing.T) {
	path := templateHome(t)
	_, err := newLLM()
	if err == nil || !strings.Contains(err.Error(), "Edit "+path+" (just created") {
		t.Fatalf("newLLM without llm.conf: %v", err)
	}
	checkTemplate(t, path)
	if conf, err := readConf(path); err != nil || len(conf) != 0 {
		t.Errorf("the template sets something or does not parse: %v, %v", conf, err)
	}

	// The second run finds the template, says to edit it, and leaves it alone.
	_, err = newLLM()
	if err == nil || !strings.Contains(err.Error(), "Edit "+path) || strings.Contains(err.Error(), "just created") {
		t.Fatalf("newLLM with the template: %v", err)
	}
	checkTemplate(t, path)
}

// Every command that needs a model writes it. ask, search, forget and embed
// look for an embedding model before anything else, so they stop there.
func TestModelCommandsWriteTheTemplate(t *testing.T) {
	for name, run := range map[string]func() error{
		"learn":  func() error { return learnCommand([]string{"alice"}) },
		"ask":    func() error { return askCommand([]string{"alice", "is it raining?"}) },
		"demo":   demo,
		"search": func() error { return searchCommand([]string{"alice", "rain"}) },
		"forget": func() error { return forgetCommand([]string{"alice", "rain"}) },
		"embed":  func() error { return embedCommand([]string{"alice"}) },
	} {
		t.Run(name, func(t *testing.T) {
			path := templateHome(t)
			if err := run(); err == nil || !strings.Contains(err.Error(), path+" (just created") {
				t.Fatalf("%s without llm.conf: %v", name, err)
			}
			checkTemplate(t, path)
		})
	}
}

func TestTheTemplateNeverReplacesAFile(t *testing.T) {
	path := templateHome(t)
	if err := makeHome(); err != nil {
		t.Fatal(err)
	}
	const mine = "# my notes\nbase_url = http://localhost:8000/v1\n"
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"newLLM": func() error { _, err := newLLM(); return err },
		"ask":    func() error { return askCommand([]string{"alice", "is it raining?"}) },
	} {
		err := run()
		if err == nil || !strings.Contains(err.Error(), "Edit "+path) || strings.Contains(err.Error(), "just created") {
			t.Errorf("%s with an incomplete llm.conf: %v", name, err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != mine {
		t.Errorf("llm.conf was changed:\n%s", b)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o644) {
		t.Errorf("llm.conf mode changed: %v, %v", info.Mode(), err)
	}
}

// Commands that work without a model, and the MCP server, never write it.
func TestNoModelNeededNoTemplate(t *testing.T) {
	path := templateHome(t)
	if e, err := newEmbedder(); e != nil || err != nil {
		t.Fatalf("newEmbedder: %v, %v", e, err)
	}
	if _, err := agentHost("alice"); err != nil {
		t.Fatalf("agentHost: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("llm.conf was written by a command that needs no model: %v", err)
	}
}

// Each example works once its # is removed: a value runs to the end of its
// line, so no example may carry a comment after it.
func TestEveryTemplateExampleParses(t *testing.T) {
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.TrimSuffix(confTemplate, "\n"), "\n") {
		if !strings.HasPrefix(line, "#") {
			t.Fatalf("template line %d is not a comment: %q", i+1, line)
		}
		setting, ok := strings.CutPrefix(line, "# ")
		name, value, isSetting := strings.Cut(setting, "=")
		name = strings.TrimSpace(name)
		if _, known := llmSettings[name]; !ok || !isSetting || !known {
			continue
		}
		seen[name] = true
		value = strings.TrimSpace(value)
		if value == "" || strings.ContainsAny(value, "# \t") {
			t.Errorf("template line %d: the value of %s would be %q", i+1, name, value)
		}
		path := filepath.Join(t.TempDir(), "llm.conf")
		if err := os.WriteFile(path, []byte(setting+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if conf, err := readConf(path); err != nil || conf[name] != value {
			t.Errorf("template line %d uncommented: %v, %v", i+1, conf, err)
		}
	}
	for name := range llmSettings {
		if !seen[name] {
			t.Errorf("the template has no example for %s", name)
		}
	}
}
