package server

import (
	"reflect"
	"testing"
)

// TestSummaryHTTP: a summary is written with kind "summary"; recalling one
// of its sources answers, next to removed, a rewrite list naming the
// sources left; the new summary is an ordinary request.
func TestSummaryHTTP(t *testing.T) {
	e := newEnv(t, Options{})
	tok := e.agent("bot")
	var lots []string
	for _, text := range []string{"cannot log in", "forged ticket", "reset link expired"} {
		lots = append(lots, itoa(e.ok(e.req("POST", "/v1/lots", tok, `{"source_type":"ticket","text":"`+text+`"}`)).num("id")))
	}
	sum := e.ok(e.req("POST", "/v1/memories", tok, `{"text":"login trouble","legs":[[`+lots[0]+`,`+lots[1]+`,`+lots[2]+`]],"kind":"summary"}`)).num("id")
	if got := e.ok(e.req("GET", "/v1/items/"+itoa(sum), tok, "")); got.body["role"] != "summary" {
		t.Errorf("item = %v, want role summary", got.body)
	}
	e.want(e.req("POST", "/v1/memories", tok, `{"text":"x","legs":[[`+lots[0]+`],[`+lots[2]+`]],"kind":"summary"}`), 400, "bad_request")

	got := e.ok(e.req("POST", "/v1/recall", tok, `{"id":`+lots[1]+`,"mode":"fair","action":"retract_and_erase"}`))
	want := []any{map[string]any{"summary": float64(sum), "sources": []any{float64(1), float64(3)}}}
	if !reflect.DeepEqual(got.body["rewrite"], want) {
		t.Fatalf("rewrite = %v, want %v", got.body["rewrite"], want)
	}
	again := e.ok(e.req("POST", "/v1/memories", tok, `{"text":"login trouble: reset links","legs":[[1,3]],"kind":"summary"}`)).num("id")

	// Recalling the summary itself leaves nothing to rewrite: an empty
	// list, not null.
	if got := e.ok(e.req("POST", "/v1/recall", tok, `{"id":`+itoa(again)+`,"mode":"fair","action":"retract"}`)); !reflect.DeepEqual(got.body["rewrite"], []any{}) {
		t.Errorf("rewrite = %#v, want []", got.body["rewrite"])
	}
}
