package server

import (
	"strconv"
	"testing"
	"time"
)

// TestScopes: the Cheesedb-Scope and Cheesedb-Cite headers limit a
// request to a scope, exactly as Agent.Scope does: writes land there,
// other tenants' items answer unknown_id, cite scopes are read only,
// whole-agent calls answer need_root.
func TestScopes(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("bot")
	for _, body := range []string{
		`{"path":"acme","kind":"tenant"}`,
		`{"path":"globex","kind":"tenant"}`,
		`{"path":"policies","kind":"shared"}`,
	} {
		e.ok(e.req("POST", "/v1/scopes", tok, body))
	}
	e.want(e.req("POST", "/v1/scopes", tok, `{"path":"acme","kind":"shared"}`), 409, "scope_exists")
	e.want(e.req("POST", "/v1/scopes", tok, `{"path":"x","kind":"big"}`), 400, "bad_request")

	acme := []string{"Cheesedb-Scope", "acme", "Cheesedb-Cite", "policies, other"}
	globex := []string{"Cheesedb-Scope", "globex"}
	pol := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"doc","text":"refunds within 30 days"}`, "Cheesedb-Scope", "policies")).num("id")
	inv := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"email","text":"acme invoice 42"}`, acme...)).num("id")
	mem := e.ok(e.req("POST", "/v1/memories", tok, `{"text":"acme may get a refund","legs":[[`+itoa(inv)+`,`+itoa(pol)+`]]}`, acme...)).num("id")

	got := e.ok(e.req("GET", "/v1/items/"+itoa(mem), tok, "", acme...))
	if got.body["scope"] != "acme" || got.num("written") == 0 {
		t.Errorf("item = %v, want scope acme and a written time", got.body)
	}
	e.want(e.req("GET", "/v1/items/"+itoa(inv), tok, "", globex...), 404, "unknown_id")
	e.want(e.req("POST", "/v1/memories", tok, `{"text":"stolen","legs":[[`+itoa(inv)+`]]}`, globex...), 404, "unknown_id")
	e.want(e.req("POST", "/v1/recall", tok, `{"id":`+itoa(inv)+`,"mode":"fair","reason":"erase"}`, globex...), 404, "unknown_id")
	e.want(e.req("POST", "/v1/recall", tok, `{"id":`+itoa(pol)+`,"mode":"fair","reason":"untrusted"}`, acme...), 404, "unknown_id")
	if ids := e.ok(e.req("GET", "/v1/memories", tok, "", globex...)).body["ids"].([]any); len(ids) != 0 {
		t.Errorf("globex lists %v, want none", ids)
	}

	e.want(e.req("POST", "/v1/compact", tok, "", acme...), 403, "need_root")
	e.want(e.req("POST", "/v1/scopes", tok, `{"path":"acme/x","kind":"plain"}`, acme...), 403, "need_root")
	e.want(e.req("GET", "/v1/items/"+itoa(mem), tok, "", "Cheesedb-Scope", "Acme"), 400, "bad_request")
	e.want(e.req("GET", "/v1/items/"+itoa(mem), tok, "", "Cheesedb-Scope", "acme", "Cheesedb-Cite", "globex"), 200, "")

	// Without the headers the request sees the whole agent.
	if got := e.ok(e.req("GET", "/v1/items/"+itoa(inv), tok, "")); got.body["scope"] != "acme" {
		t.Errorf("whole-agent item = %v", got.body)
	}
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }

// TestTTLHeader: Cheesedb-TTL makes what a request writes expire; a bad
// one is refused; POST /v1/expire needs the whole agent.
func TestTTLHeader(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("bot")
	id := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"chat","text":"hi"}`, "Cheesedb-TTL", "30d")).num("id")
	got := e.ok(e.req("GET", "/v1/items/"+itoa(id), tok, ""))
	want := float64(time.Now().Add(30 * 24 * time.Hour).Unix())
	if exp, _ := got.body["expires"].(float64); exp < want-5 || exp > want+5 {
		t.Errorf("expires = %v, want about %v", got.body["expires"], want)
	}
	e.want(e.req("POST", "/v1/lots", tok, `{"source_type":"chat","text":"hi"}`, "Cheesedb-TTL", "soon"), 400, "bad_request")
	e.want(e.req("POST", "/v1/expire", tok, "", "Cheesedb-Scope", "acme"), 403, "need_root")
	if n := e.ok(e.req("POST", "/v1/expire", tok, "")).num("expired"); n != 0 {
		t.Errorf("expired %d, want 0", n)
	}
}

// TestEraseScopeHTTP: DELETE /v1/scopes/<path> erases a tenant and answers
// with the memories that died; the other tenant is untouched; it needs the
// whole agent, and a missing scope is unknown_id.
func TestEraseScopeHTTP(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("bot")
	e.ok(e.req("POST", "/v1/scopes", tok, `{"path":"customers/acme","kind":"tenant"}`))
	acme := []string{"Cheesedb-Scope", "customers/acme"}
	inv := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"email","text":"acme invoice 42"}`, acme...)).num("id")
	mem := e.ok(e.req("POST", "/v1/memories", tok, `{"text":"acme owes 42","legs":[[`+itoa(inv)+`]]}`, acme...)).num("id")
	other := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"email","text":"globex"}`, "Cheesedb-Scope", "customers/globex")).num("id")

	e.want(e.req("DELETE", "/v1/scopes/customers/acme", tok, "", acme...), 403, "need_root")
	got := e.ok(e.req("DELETE", "/v1/scopes/customers/acme", tok, ""))
	if ids := got.body["removed"].([]any); len(ids) != 1 || uint64(ids[0].(float64)) != mem {
		t.Errorf("removed = %v, want [%d]", got.body["removed"], mem)
	}
	if it := e.ok(e.req("GET", "/v1/items/"+itoa(mem), tok, "")); it.body["alive"] != false || it.body["text"] != nil {
		t.Errorf("erased memory = %v", it.body)
	}
	if it := e.ok(e.req("GET", "/v1/items/"+itoa(other), tok, "")); it.body["alive"] != true {
		t.Errorf("globex lot = %v", it.body)
	}
	e.want(e.req("DELETE", "/v1/scopes/customers/acme", tok, ""), 404, "unknown_id")
}
