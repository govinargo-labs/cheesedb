package tools

import (
	"strconv"
	"strings"
	"testing"
)

// Every tool, given arguments in the wrong shape, answers with what is wrong
// and the shape it expects, so the model can fix its next call.
func TestBadArgumentsNameTheExpectedFormat(t *testing.T) {
	a := newAgent(t)
	call(t, a, "add_lot", `{"source_type": "note", "text": "the sky is blue"}`)
	h := hostFor(a, &wordEmbedder{})

	for _, tool := range List(h) {
		if Expected[tool.Name] == "" {
			t.Errorf("%s has no Expected entry", tool.Name)
		}
	}
	cases := []struct{ tool, args, problem string }{
		{"add_lot", `{"text": "x"}`, "source_type and text are both required"},
		{"add_lot", `{"source": "note", "text": "x"}`, `unknown argument "source"`},
		{"add_lot", `{"source_type": 5, "text": "x"}`, "source_type has the wrong type (got a JSON number)"},
		{"add_lot", `["note", "x"]`, "must be a JSON object, not a JSON array"},
		{"add_lot", `{"source_type": "note",`, "not valid JSON"},
		{"remember", `{"text": "x", "legs": [1]}`, "legs"},
		{"remember", `{"text": "x", "legs": "1"}`, "legs has the wrong type (got a JSON string)"},
		{"remember", `{"text": "x"}`, "text and at least one leg are required"},
		{"remember", `{"text": "x", "legs": [[1, 1]]}`, "lists parent 1 twice"},
		{"remember", `{"text": "x", "legs": [[]]}`, "has no parents"},
		{"remember", `{"text": "x", "legs": [[1], [1]]}`, "identical"},
		{"remember", `{"text": "x", "legs": [[1], [1]], "kind": "summary"}`, "a summary takes all its sources as one leg"},
		{"remember", `{"text": "x", "from": [[1]]}`, `unknown argument "from"`},
		{"remember", `{"text": "` + strings.Repeat("x", MaxMemoryText+1) + `", "legs": [[1]]}`, "text is 1001 characters, more than the 1000 a memory holds"},
		{"recall", `{"id": "1"}`, "id has the wrong type (got a JSON string)"},
		{"recall", `{"id": 1, "mode": "soft"}`, `mode must be fair or strict, not "soft"`},
		{"get", `{"id": -1}`, "id has the wrong type"},
		{"get", `{"ids": [1]}`, `unknown argument "ids"`},
		{"trace", `{"id": 1.5}`, "id has the wrong type"},
		{"list_memories", `{"limit": 500}`, "limit must be 1 to 200"},
		{"list_memories", `{"limit": "5"}`, "limit has the wrong type"},
		{"search", `{}`, "query is required"},
		{"search", `{"query": "sky", "limit": 99}`, "limit must be 1 to 50"},
		{"search", `{"q": "sky"}`, `unknown argument "q"`},
	}
	for _, c := range cases {
		_, err := Call(h, c.tool, []byte(c.args))
		if err == nil {
			t.Errorf("%s %s: no error", c.tool, c.args)
			continue
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "bad arguments for "+c.tool+": ") ||
			!strings.Contains(msg, c.problem) ||
			!strings.HasSuffix(msg, ". Expected: "+Expected[c.tool]) {
			t.Errorf("%s %s:\n got: %s\nwant: bad arguments for %s: ...%s... Expected: %s", c.tool, c.args, msg, c.tool, c.problem, Expected[c.tool])
		}
		if strings.Contains(msg, "uint64") || strings.Contains(msg, "Go struct") || strings.Contains(msg, "cheesedb.") {
			t.Errorf("%s %s: Go type names reach the model: %s", c.tool, c.args, msg)
		}
	}

	_, err := Call(h, "forget", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "Expected one of: add_lot, remember, recall, get, list_memories, trace, search") {
		t.Errorf("unknown tool: %v", err)
	}
}

// The limit counts characters, not bytes: a memory in a language with
// accents or another script may use the same number of characters as one
// in English. The limit the model is told is the one enforced.
func TestMemoryLengthLimit(t *testing.T) {
	a := newAgent(t)
	call(t, a, "add_lot", `{"source_type": "note", "text": "the sky is blue"}`)
	h := hostFor(a, nil)
	full := strings.Repeat("é", MaxMemoryText) // 1000 characters, 2000 bytes
	if _, err := Call(h, "remember", []byte(`{"text": "`+full+`", "legs": [[1]]}`)); err != nil {
		t.Errorf("a memory of exactly %d characters: %v", MaxMemoryText, err)
	}
	if _, err := Call(h, "remember", []byte(`{"text": "`+full+`é", "legs": [[1]]}`)); err == nil {
		t.Errorf("a memory of %d characters was stored", MaxMemoryText+1)
	}
	limit := strconv.Itoa(MaxMemoryText)
	if !strings.Contains(Expected["remember"], limit+" characters") {
		t.Errorf("Expected does not say the limit %s: %s", limit, Expected["remember"])
	}
	if !strings.Contains(Instructions(h), "sentence or two") {
		t.Errorf("Instructions do not ask for short memories: %s", Instructions(h))
	}
	for _, tool := range List(h) {
		if tool.Name == "remember" && !strings.Contains(tool.Description, limit+" characters") {
			t.Errorf("remember's description does not say the limit: %s", tool.Description)
		}
	}
}
