# cheesedb (reference run)

The library from this repository, embedded in two small Go programs: the
story is the demo ([`demo/main.go`](demo/main.go), the steps shown in the
video), the timing is [`main.go`](main.go). Search embeddings come from a
local Ollama (`nomic-embed-text`). Raw output: [`results/`](results/)
(`story.txt`, `timing.txt`, `env.txt`).

## How it was used

- Sources are lots (`AddLot`); memories declare what they were learned
  from (`Remember(text, legs...)`). The allergy has two legs, `{A}` and
  `{C}`; the conclusion has one leg `{allergy, sauce}`.
- "Delete source B": `Recall(B, Fair, Erase)`, the documented way to forget
  a source and erase its text and what depended on it.
- No LLM is called: the program declares the links. cheesedb does not
  extract facts from text; a host program (or the MCP tools) does that.

## Results

| Question | Result |
|---|---|
| Memory learned from B still returned? | No, by search or by id (`alive=false`, text erased). |
| Conclusion still returned? | No: it was built on the sauce memory, so the delete removed it too. |
| "Allergic to peanuts" kept? | Yes. Extra check: after also deleting A, it is still kept, because C backs it. |
| B's text still on disk? | No. The demo's byte search (the same rule as `rawgrep.py`) finds "peanut-free" (only B said it) 0 times in the store's files after the delete. |
| Record of the deletion? | Yes: the delete is a RECALL record in the hash chain; `Get(B)` still shows that B existed and its source type, without its text, and `Verify` checks the whole chain. The chain detects edits only when its head fingerprint is kept somewhere else (no signing yet; see the main README's Limits). |
| Delete a source with 10,000 memories, plain (text kept until `Compact`) | **6.27 ms** direct (5.38, 6.27, 7.20), **5.33 ms** deep (5.33, 4.39, 6.46); median of 3 |
| Same, erasing the text from disk before returning | **28.3 ms** direct (28.3, 30.5, 21.3), **27.5 ms** deep (28.4, 24.2, 27.5); median of 3 |
| One write (`Remember`, flushed to the physical disk) | 4.5 ms |

"Direct": all 10,000 memories depend on the source. "Deep": 1,000 do, and
each of the other 9,000 is a conclusion built on an earlier memory and a
second source that stays, so the delete follows chains of conclusions.

Every write is flushed to the physical disk (`F_FULLFSYNC` on macOS) before
it returns; that flush is most of the 4.5 ms. cheesedb runs inside the
test program, with no server and no network round trip; Graphiti and mem0
talk to a server in a container for every call.

## Repeat

From `bench/`, on macOS, with Ollama running and `nomic-embed-text` pulled:

```sh
compare/cheesedb/run.sh
```

It writes only to a new temporary folder, removed at the end, and to
`results/`.

## Retraction

The correction case (a source was wrong, here is the correction) is
[`retract.sh`](retract.sh); see "Retraction" in the [comparison
README](../README.md) for what it checks and the results. Raw output:
[`results/retract.txt`](results/retract.txt).
