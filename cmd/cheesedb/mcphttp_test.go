package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/govinargo-labs/cheesedb"
)

// mcpPost sends one JSON-RPC message to /mcp and returns the status and
// the decoded answer (nil for an empty body).
func mcpPost(t *testing.T, url, tok, body string, hdr ...string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest("POST", url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if len(strings.TrimSpace(string(b))) == 0 {
		return resp.StatusCode, nil
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("answer is not JSON: %q", b)
	}
	return resp.StatusCode, out
}

// mcpTool calls one tool and returns its text, failing on a protocol error.
func mcpTool(t *testing.T, r running, tool, args string) (string, bool) {
	t.Helper()
	st, out := mcpPost(t, r.url, r.token, callLine("1", tool, args))
	if st != 200 {
		t.Fatalf("%s: status %d %v", tool, st, out)
	}
	return toolText(t, out)
}

var confirmRE = regexp.MustCompile(`confirm "([0-9a-f]+)"`)

// The whole story over HTTP: hello, the tool list, a source, a memory,
// and a recall that needs its preview's code.
func TestServeMCP(t *testing.T) {
	r := startServer(t, serveConfig{mcp: true})

	// An app that offers elicitation still gets no question from the
	// server: one request, one answer.
	st, out := mcpPost(t, r.url, r.token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"elicitation":{}}}}`)
	res, _ := out["result"].(map[string]any)
	if st != 200 || res["protocolVersion"] != "2025-06-18" || res["instructions"] == "" {
		t.Fatalf("initialize: %d %v", st, out)
	}
	if st, out := mcpPost(t, r.url, r.token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); st != http.StatusAccepted || out != nil {
		t.Fatalf("notification: %d %v, want 202 and no body", st, out)
	}

	_, out = mcpPost(t, r.url, r.token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "MCP-Protocol-Version", "2025-06-18")
	var names []string
	for _, tl := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if slices.Contains(names, "search") || !slices.Contains(names, "recall") {
		t.Fatalf("tools: %v (no search: the server calls no model)", names)
	}

	if text, isErr := mcpTool(t, r, "add_lot", `{"source_type":"user_message","text":"Alice studies at Oxford"}`); isErr || text != "lot 1" {
		t.Fatalf("add_lot: %q", text)
	}
	if text, isErr := mcpTool(t, r, "remember", `{"text":"Alice is at Oxford","legs":[[1]]}`); isErr || text != "memory 2" {
		t.Fatalf("remember: %q", text)
	}
	if text, _ := mcpTool(t, r, "get", `{"id":2}`); !strings.Contains(text, "Alice is at Oxford") {
		t.Fatalf("get: %q", text)
	}

	preview, _ := mcpTool(t, r, "recall", `{"id":1}`)
	m := confirmRE.FindStringSubmatch(preview)
	if m == nil || !strings.Contains(preview, "Nothing recalled yet") {
		t.Fatalf("preview: %q", preview)
	}
	if text, _ := mcpTool(t, r, "recall", `{"id":1,"confirm":"000000000000"}`); !strings.HasPrefix(text, "Nothing recalled") {
		t.Fatalf("made-up code: %q", text)
	}
	if text, _ := mcpTool(t, r, "recall", fmt.Sprintf(`{"id":1,"confirm":%q}`, m[1])); text != "recalled 1; memories removed: 2" {
		t.Fatalf("recall: %q", text)
	}
}

// A memory that comes to depend on the target after the preview (here
// through /v1, as another app would) voids the code: nothing is removed
// that the preview did not show.
func TestServeMCPStalePreview(t *testing.T) {
	r := startServer(t, serveConfig{mcp: true})
	mcpTool(t, r, "add_lot", `{"source_type":"note","text":"a"}`)
	preview, _ := mcpTool(t, r, "recall", `{"id":1}`)
	code := confirmRE.FindStringSubmatch(preview)[1]
	if st, out := call(t, http.DefaultClient, "POST", r.url+"/v1/memories", r.token, `{"text":"b","legs":[[1]]}`); st != 200 {
		t.Fatalf("remember over /v1: %d %v", st, out)
	}
	text, _ := mcpTool(t, r, "recall", fmt.Sprintf(`{"id":1,"confirm":%q}`, code))
	if !strings.HasPrefix(text, "Nothing recalled") || !strings.Contains(text, "2:") {
		t.Fatalf("stale confirm: %q, want a refusal with a fresh preview listing 2", text)
	}
	if text, _ := mcpTool(t, r, "get", `{"id":2}`); !strings.Contains(text, "alive") {
		t.Fatalf("memory 2 after the refused recall: %q", text)
	}
}

// /mcp keeps every refusal /v1 has, and is off unless asked for.
func TestServeMCPRefuses(t *testing.T) {
	off := startServer(t, serveConfig{})
	if st, _ := mcpPost(t, off.url, off.token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); st != http.StatusNotFound {
		t.Errorf("without --mcp: %d, want 404", st)
	}
	off.stop()

	r := startServer(t, serveConfig{mcp: true})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for name, c := range map[string]struct {
		tok  string
		body string
		hdr  []string
		want int
	}{
		"no token":         {"", ping, nil, http.StatusUnauthorized},
		"wrong token":      {strings.Repeat("ab", 32), ping, nil, http.StatusUnauthorized},
		"from a web page":  {r.token, ping, []string{"Origin", "https://evil.example"}, http.StatusForbidden},
		"other host":       {r.token, ping, []string{"Host", "evil.example"}, http.StatusForbidden},
		"batch":            {r.token, "[" + ping + "]", nil, http.StatusBadRequest},
		"unknown version":  {r.token, ping, []string{"MCP-Protocol-Version", "1999-01-01"}, http.StatusBadRequest},
		"too large":        {r.token, `{"x":"` + strings.Repeat("a", 3<<20) + `"}`, nil, http.StatusRequestEntityTooLarge},
		"ping (the check)": {r.token, ping, nil, http.StatusOK},
	} {
		req, _ := http.NewRequest("POST", r.url+"/mcp", strings.NewReader(c.body))
		if c.tok != "" {
			req.Header.Set("Authorization", "Bearer "+c.tok)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			if c.hdr[i] == "Host" {
				req.Host = c.hdr[i+1]
			} else {
				req.Header.Set(c.hdr[i], c.hdr[i+1])
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, resp.StatusCode, c.want)
		}
	}

	// No event stream and no session: GET and DELETE get 405, so an app
	// knows to stay with POST.
	for _, m := range []string{"GET", "DELETE"} {
		req, _ := http.NewRequest(m, r.url+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+r.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
			t.Errorf("%s /mcp: %d Allow=%q, want 405 POST", m, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

// A file error must not reach the model over the network: its path names
// the store folder and, in hex, the agent. A mistake of the caller's own
// keeps its message, so the model can correct the call.
func TestToolErrTextHidesFiles(t *testing.T) {
	var log strings.Builder
	f := toolErrText(&log)
	perr := fmt.Errorf("ledger: %w", &fs.PathError{Op: "open", Path: "/data/616c696365/000001.seg", Err: errors.New("permission denied")})
	if got := f(perr); strings.Contains(got, "/data") || !strings.Contains(got, "internal error") {
		t.Errorf("file error shown as %q", got)
	}
	if strings.Contains(log.String(), "616c696365") || !strings.Contains(log.String(), "permission denied") {
		t.Errorf("log line %q: want the error without its path", log.String())
	}
	if got := f(fmt.Errorf("%w: 7", cheesedb.ErrDeadParent)); !strings.Contains(got, "7") {
		t.Errorf("caller's mistake shown as %q", got)
	}
	if got := f(cheesedb.ErrCorrupt); !strings.Contains(got, "internal error") {
		t.Errorf("corrupt store shown as %q", got)
	}
}

// The session /mcp builds for each request never asks the app a question
// (it could not wait for the answer) and hides file errors.
func TestHTTPSessionSetup(t *testing.T) {
	s := newHTTPSession(nil, nil, io.Discard, nil)
	s.initialize(json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{"elicitation":{}}}`))
	if s.h.Confirm != nil {
		t.Error("an HTTP session would ask the app a question")
	}
	if s.errText == nil || strings.Contains(s.errText(&fs.PathError{Op: "open", Path: "/data/x", Err: errors.New("no")}), "/data") {
		t.Error("an HTTP session shows file paths to the model")
	}
}
