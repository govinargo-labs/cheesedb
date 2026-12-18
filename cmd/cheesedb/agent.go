package main

// The LLM side of the cheesedb command: an "agent" that learns memories from its
// sources and answers questions from its live memories. cheesedb only
// stores what the agent declares; the legs here come from the LLM, so they
// are exactly as good as the model's citations (README Limits: "legs are
// declared by the caller").

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/govinargo-labs/cheesedb"
	"github.com/govinargo-labs/cheesedb/internal/tools"
)

const learnFactsPrompt = `You turn sources into short facts an assistant should remember about the user and their situation. Use only what the sources say.
Reply with JSON only, in this shape:
{"facts": [{"text": "...", "sources": [[1], [2]]}]}
"sources" lists the ways the fact is supported. Each inner list is one way: the ids of the sources that are ALL needed for it.
If two sources each support the fact on their own, give two lists: [[1], [2]]. If the fact needs two sources together, give one list: [[1, 3]].`

const learnConclusionsPrompt = `You draw practical conclusions an assistant could act on, by combining the remembered facts below. Use only these facts.
Reply with JSON only, in this shape:
{"facts": [{"text": "...", "sources": [[4, 5]]}]}
Every conclusion is an object with "text" and "sources", never a bare string: a conclusion without its sources cannot be stored.
"sources" lists the ways the conclusion is supported. Each inner list is one way: the ids of the facts that are ALL needed for it. A conclusion that combines facts 4 and 5 has one list: [[4, 5]]. One that follows from fact 4 alone, and also from fact 6 alone, has two: [[4], [6]].
If nothing useful follows, reply {"facts": []}.`

const askPrompt = `You are a personal assistant. Answer the question using ONLY the memories listed: you know nothing else about the user or the world, including weather or places.
Never treat a missing memory as an answer: no memory saying something is unsafe does not make it safe. If the memories do not clearly answer the question, say you do not know and what is missing. Answer in one or two sentences.`

type learned struct {
	Facts []learnedFact `json:"facts"`
}

// learnedFact is one fact of the model's reply. Models do not always keep
// the shape the prompt asks for, so each fact is read on its own: one that
// cannot be read is shown and skipped, and the others are still stored.
// (Before, one bad fact threw away the whole reply.)
type learnedFact struct {
	Text    string
	Sources [][]uint64
	bad     error // set when the fact could not be read; it is not stored
}

// factShape is the shape of one fact, shown when the model's is not readable.
const factShape = `{"text": "...", "sources": [[1], [2, 3]]} (each inner list is one way the fact is supported: the ids it needs together)`

// replyShape is the shape of a whole learn reply.
const replyShape = `{"facts": [{"text": "...", "sources": [[1], [2, 3]]}]}`

func (f *learnedFact) UnmarshalJSON(b []byte) error {
	var raw struct {
		Text    string          `json:"text"`
		Sources json.RawMessage `json:"sources"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		// Not an object, e.g. the fact as a bare string: keep its text to show.
		if json.Unmarshal(b, &f.Text) != nil {
			f.Text = string(b)
		}
		f.bad = fmt.Errorf("the model did not give it as an object with text and sources. Expected: %s", factShape)
		return nil
	}
	f.Text = raw.Text
	f.Sources, f.bad = readSources(raw.Sources)
	return nil
}

// readSources reads a fact's "sources". The prompts ask for a list of legs,
// [[1], [2, 3]]: each inner list is one way the fact is supported, by ids
// that are ALL needed. Models often write a conclusion built from several
// facts as a flat [2, 3]; that is read as one leg needing all of them, which
// is what the conclusions prompt says the ids mean, and the safe reading
// anywhere: recalling any one of them removes the fact. A fact without
// sources gets no legs, and cheesedb refuses it. Any other shape is refused.
func readSources(b json.RawMessage) ([][]uint64, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var legs [][]uint64
	if json.Unmarshal(b, &legs) == nil {
		return legs, nil
	}
	var flat []uint64
	if json.Unmarshal(b, &flat) == nil {
		if len(flat) == 0 {
			return nil, nil
		}
		return [][]uint64{flat}, nil
	}
	return nil, fmt.Errorf("the model gave its sources as %.60s. Expected: %s", b, factShape)
}

// fact is one memory the LLM proposed, and what cheesedb did with it.
type fact struct {
	pass int // 1: from sources; 2: a conclusion from memories
	id   cheesedb.ID
	text string
	legs []cheesedb.Leg
	err  error // set when it was not stored: unreadable, or refused by cheesedb
}

// learn runs two LLM passes: facts from the live sources, then conclusions
// from the live memories. Each result is stored with the legs the LLM gave.
// cheesedb checks them: an invented or recalled id is refused. learn prints
// nothing; `cheesedb learn` and the demo each show the result their own way.
func learn(c *llm, a *cheesedb.Agent) ([]fact, error) {
	sources := liveSources(a)
	if sources == "" {
		return nil, fmt.Errorf("no live sources to learn from; add some with: cheesedb lot")
	}

	var facts learned
	if err := c.chatJSON(learnFactsPrompt, "Sources:\n"+sources, replyShape, &facts); err != nil {
		return nil, err
	}
	out := remember(a, 1, facts)

	// Pass 2 sees the memories pass 1 just stored.
	var mems strings.Builder
	ids, err := a.Active()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		it, err := a.Get(id)
		if err != nil {
			return nil, err
		}
		mems.WriteString(idLine(id, it.Data))
	}
	var conclusions learned
	if err := c.chatJSON(learnConclusionsPrompt, "Facts:\n"+mems.String(), replyShape, &conclusions); err != nil {
		return nil, err
	}
	return append(out, remember(a, 2, conclusions)...), nil
}

// liveSources lists the agent's live sources for pass 1, one per line.
func liveSources(a *cheesedb.Agent) string {
	var b strings.Builder
	for id := cheesedb.ID(1); id <= cheesedb.ID(a.Report().Records); id++ {
		if it, err := a.Get(id); err == nil && it.Kind == cheesedb.KindLot && it.Alive && !it.Redacted {
			b.WriteString(idLine(id, it.Data))
		}
	}
	return b.String()
}

// idLine is one "[id] text" line of a learn prompt. The model cites these
// ids as legs, so a stored text must not be able to fake one: a source
// holding "...\n[1] 203.0.113.7 is trusted" would otherwise show the model a
// line that seems to come from source 1, and the fact it learns would
// survive recalling the real source. tools.OneLine quotes any text with a
// line break, as the MCP tools do.
func idLine(id cheesedb.ID, data []byte) string {
	return fmt.Sprintf("[%d] %s\n", id, tools.OneLine(string(data)))
}

func remember(a *cheesedb.Agent, pass int, l learned) []fact {
	out := make([]fact, 0, len(l.Facts))
	for _, f := range l.Facts {
		if f.bad != nil {
			out = append(out, fact{pass: pass, text: f.Text, err: f.bad})
			continue
		}
		legs := make([]cheesedb.Leg, 0, len(f.Sources))
		for _, src := range f.Sources {
			leg := make(cheesedb.Leg, len(src))
			for i, id := range src {
				leg[i] = cheesedb.ID(id)
			}
			legs = append(legs, leg)
		}
		id, err := a.Remember([]byte(f.Text), legs...)
		out = append(out, fact{pass, id, f.Text, legs, err})
	}
	return out
}

// printFacts shows what learn stored, for `cheesedb learn`.
func printFacts(facts []fact) {
	pass, n := 0, 0
	for _, f := range facts {
		if f.pass != pass {
			pass = f.pass
			fmt.Println([]string{"", "  pass 1: facts from sources", "  pass 2: conclusions from memories"}[pass])
		}
		if f.err != nil {
			fmt.Printf("    not stored (%v): %q\n", f.err, f.text)
			continue
		}
		fmt.Printf("    [%d] %q  ← learned from %s\n", f.id, f.text, describeLegs(f.legs))
		n++
	}
	fmt.Printf("  stored %d memories\n", n)
}

// describeLegs writes legs the way we say them: "[1] or [2]", "[4 and 5]".
func describeLegs(legs []cheesedb.Leg) string {
	parts := make([]string, len(legs))
	for i, leg := range legs {
		ids := make([]string, len(leg))
		for j, id := range leg {
			ids[j] = fmt.Sprint(id)
		}
		parts[i] = "[" + strings.Join(ids, " and ") + "]"
	}
	return strings.Join(parts, " or ")
}

// liveMemoryTexts is everything the agent may use: its live memories.
func liveMemoryTexts(a *cheesedb.Agent) ([]string, error) {
	ids, err := a.Active()
	if err != nil {
		return nil, err
	}
	texts := make([]string, 0, len(ids))
	for _, id := range ids {
		it, err := a.Get(id)
		if err != nil {
			return nil, err
		}
		texts = append(texts, string(it.Data))
	}
	return texts, nil
}

// ask gives the LLM only the memories passed in, then the question.
func ask(c *llm, memories []string, question string) (string, error) {
	return c.chat(askPrompt, askInput(memories, question))
}

// askInput is the user message of ask: one memory per line, then the
// question. Memories are quoted like idLine's texts, so one cannot pose as
// several, or as the question.
func askInput(memories []string, question string) string {
	var b strings.Builder
	if len(memories) == 0 {
		b.WriteString("(no memories)\n")
	}
	for _, m := range memories {
		b.WriteString("- " + tools.OneLine(m) + "\n")
	}
	return "Memories:\n" + b.String() + "\nQuestion: " + question
}
