package server

import (
	"fmt"
	"strings"
	"testing"
)

// Over HTTP: remember with replaces hides the old memory from the list,
// the item says by what, and recalling the outdated record (retract) shows
// it again. A bad replaces is refused before anything is written.
func TestReplacesOverHTTP(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("alice")
	lot := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"note","text":"n"}`)).num("id")
	mem := func(body string) uint64 { return e.ok(e.req("POST", "/v1/memories", tok, body)).num("id") }
	old := mem(fmt.Sprintf(`{"text":"not built","legs":[[%d]]}`, lot))
	nw := mem(fmt.Sprintf(`{"text":"built","legs":[[%d]],"kind":"update","replaces":[%d]}`, lot, old))

	r := e.ok(e.req("GET", fmt.Sprintf("/v1/items/%d", old), tok, ""))
	rec := r.num("outdated_record")
	if r.body["alive"] != true || r.num("outdated_by") != nw || rec == 0 {
		t.Fatalf("old item: %v", r.body)
	}
	ids := func() string { return fmt.Sprint(e.ok(e.req("GET", "/v1/memories", tok, "")).body["ids"]) }
	if got, want := ids(), fmt.Sprintf("[%d]", nw); got != want {
		t.Fatalf("list after replace: %s, want %s", got, want)
	}
	e.want(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"x","legs":[[%d]],"kind":"update","replaces":[%d]}`, lot, lot)), 400, "bad_request")
	e.want(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"x","legs":[[%d]],"kind":"update","replaces":[%d]}`, lot, old)), 400, "bad_request")

	e.want(e.req("POST", "/v1/recall", tok, fmt.Sprintf(`{"id":%d,"mode":"fair","action":"retract_and_erase"}`, rec)), 400, "bad_request")
	e.ok(e.req("POST", "/v1/recall", tok, fmt.Sprintf(`{"id":%d,"mode":"fair","action":"retract"}`, rec)))
	if r := e.ok(e.req("GET", fmt.Sprintf("/v1/items/%d", old), tok, "")); r.body["outdated_record"] != nil {
		t.Fatalf("after undo: %v", r.body)
	}
	if got, want := ids(), fmt.Sprintf("[%d %d]", nw, old); got != want {
		t.Fatalf("list after undo: %s, want %s", got, want)
	}
}

// Over HTTP: kind duplicate hides the old memory and keeps only its own leg;
// kind needs replaces, and replaces needs a kind that takes it.
func TestDuplicateOverHTTP(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("alice")
	email := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"email","text":"Tuesday"}`)).num("id")
	chat := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"chat","text":"Tuesday"}`)).num("id")
	old := e.ok(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"meeting is Tuesday","legs":[[%d]]}`, email))).num("id")
	nw := e.ok(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"meeting is Tuesday","legs":[[%d]],"kind":"duplicate","replaces":[%d]}`, chat, old))).num("id")

	if r := e.ok(e.req("GET", fmt.Sprintf("/v1/items/%d", old), tok, "")); r.num("outdated_by") != nw {
		t.Fatalf("old item: %v", r.body)
	}
	if r := e.ok(e.req("GET", fmt.Sprintf("/v1/items/%d", nw), tok, "")); len(r.body["legs"].([]any)) != 1 {
		t.Fatalf("new item should have one leg: %v", r.body)
	}
	e.want(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"x","legs":[[%d]],"kind":"duplicate"}`, chat)), 400, "bad_request")
	e.want(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"x","legs":[[%d]],"replaces":[%d]}`, chat, nw)), 400, "bad_request")
	e.want(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"x","legs":[[%d]],"kind":"merge","replaces":[%d]}`, chat, nw)), 400, "bad_request")
	// the message is plain words, without the package prefix
	r := e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"x","legs":[[%d]],"kind":"update"}`, chat))
	if msg, _ := r.body["message"].(string); !strings.Contains(msg, "kind update needs replaces") || strings.Contains(msg, "ledger:") {
		t.Fatalf("message: %q", msg)
	}
}

// Many calls replace one memory at once: exactly one hides it. Any other
// is refused before it writes (400), or was saved too late (409
// not_replaced, naming the saved id), never a plain 400 for a saved one.
func TestReplaceRace(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("alice")
	lot := e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"note","text":"n"}`)).num("id")
	old := e.ok(e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"old","legs":[[%d]]}`, lot))).num("id")
	const calls = 8
	type answer struct {
		status    int
		code, msg string
	}
	got := make(chan answer, calls)
	for i := 0; i < calls; i++ {
		go func() {
			r := e.req("POST", "/v1/memories", tok, fmt.Sprintf(`{"text":"new %d","legs":[[%d]],"kind":"update","replaces":[%d]}`, i, lot, old))
			code, _ := r.body["error"].(string)
			msg, _ := r.body["message"].(string)
			got <- answer{r.status, code, msg}
		}()
	}
	won, saved := 0, 0
	for i := 0; i < calls; i++ {
		a := <-got
		switch {
		case a.status == 200:
			won++
			saved++
		case a.status == 409 && a.code == "not_replaced" && strings.Contains(a.msg, "is saved") && strings.Contains(a.msg, "do not send it again") && !strings.Contains(a.msg, "ledger:"):
			saved++
		case a.status == 400 && !strings.Contains(a.msg, "saved"):
		default:
			t.Errorf("answer: %+v", a)
		}
	}
	live, _ := e.ok(e.req("GET", "/v1/memories", tok, "")).body["ids"].([]any)
	if won != 1 || len(live) != saved {
		t.Fatalf("%d calls won (want 1), %d said saved, %d are live", won, saved, len(live))
	}
}
