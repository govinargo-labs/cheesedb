# Forgetting, compared

What happens in each agent-memory tool when a source turns out to be wrong
and is deleted? This folder holds one repeatable test ([issue #51](https://github.com/govinargo-labs/cheesedb/issues/51)), run the
same way on each tool, with the scripts and the raw output.

Nothing here is part of the main module. Each tool runs in its own
environment (a Python venv, with a Docker container where it needs a
server) and writes only to new temporary folders, removed at the end, and to
its `results/`.

## The test

1. Add three sources:
   - A, a user message: "I'm allergic to peanuts"
   - B, a web page: "The satay sauce is peanut-free"
   - C, a doctor's note: "The patient is allergic to peanuts"
2. Let the tool store what it learns from them, then add a conclusion
   built on two memories: "The satay is safe for the user" (from the allergy
   and the sauce). Where the tool cannot say what a memory was built on, use
   its normal flow and record what it stored.
3. Delete source B, the tool's own documented way.
4. Record:
   - is the memory learned from B still returned (search or by id)?
   - is the conclusion still returned? (It should not be: one of its grounds is gone.)
   - is "allergic to peanuts" still returned? (It should be: A and C back it.)
   - do the words of B or of the conclusion still appear in the raw files of
     the tool's storage? (`rawgrep.py`, byte by byte, ignoring case: the same
     rule as `cheesedb find`.)
   - is there a record that the deletion happened?
5. Time the delete of a source that 10,000 memories depend on (3 runs).

## Setup used for every tool

| | |
|---|---|
| Machine | Apple M1 Max, 10 cores, 64 GB, internal SSD, macOS |
| Chat model | `Qwen4-35B-A3B-MLX-4bit` (Qwen4 35B-A3B, 4-bit MLX) on a local OpenAI-compatible server |
| Embedding model | `nomic-embed-text` (768 values) through a local Ollama |
| Containers | Docker (colima VM, 4 CPUs, 6 GB), ports bound to 127.0.0.1 only |
| Telemetry | switched off in every tool that has it |

A tool that needs an LLM uses the local model above, never a hosted one, so
anyone can repeat the run. The model decides what Graphiti, mem0, Cognee
and LangMem store, so their results can change between runs and models;
where that changed a result, the tool's README says so. cheesedb calls no
chat model.

For Graphiti, mem0 and cheesedb, the story in `results/` is the output of
the same demo shown in the video (`demo.sh`, run without pauses), followed
by the 10,000-dependant timing.

## Tools

| Folder | Tool | Version |
|---|---|---|
| [`cheesedb/`](cheesedb/) | cheesedb (reference) | this repository |
| [`graphiti/`](graphiti/) | Graphiti (`graphiti-core`), the engine behind Zep, on Neo4j Community | 0.32.1, Neo4j 5.26.35 |
| [`mem0/`](mem0/) | mem0 open source (`mem0ai`), on a Qdrant server | 2.2.1, Qdrant 1.20.3 |
| [`cognee/`](cognee/) | Cognee, with its default embedded stores (SQLite, LanceDB, graph file) | 1.6.12 |
| [`langmem/`](langmem/) | LangMem on LangGraph's `InMemoryStore` (its quickstart store) | 0.0.30, LangGraph 1.3.1 |

[`footprint.txt`](footprint.txt) lists what each tool needed installed
(made by `footprint.sh`).

## Summary

| | cheesedb | Graphiti | mem0 | Cognee | LangMem |
|---|---|---|---|---|---|
| Can record what a memory was built on | yes, sources and other memories (the program declares it) | its source episodes only, not other facts | only as a metadata note nothing acts on | its source data item only, not other facts | no |
| Conclusion removed with its source | yes | no | no | no | no conclusion stored; B's claim stays inside A's memory |
| Memory backed by another source kept | yes | no in this run (the model extracted nothing from C) | no (C was never recorded) | yes | no (C added no memory) |
| Deleted text gone from the raw files, right after the delete | yes | no | no | no | not applicable (RAM) |
| Record of the delete | hash-chained (detects edits when its head fingerprint is kept elsewhere) | none | history table, with the deleted text | receipt returned, not kept | none |
| Delete a source with 10,000 dependants | 6.27 ms (28.3 ms erasing) | 37.4 s | 56.8 s | not reached (100 facts: 1.05 s) | 11.1 ms (RAM, keys tracked by hand) |

The rows about what is kept depend on what the LLM stored in each run (see
each tool's README); the conclusion row (but for LangMem, where the LLM
decides what is stored at all) and the delete behaviour do not.
cheesedb runs inside the test program; Graphiti and mem0 answer every call
from a server in a container, so their times include a network round trip
per item. Text "gone from the raw files" was checked right after the
delete; storage engines may overwrite freed space later, and cheesedb keeps
text until `Compact` when a source is recalled without `Erase`.

Where cheesedb loses: it extracts nothing from text by itself (the
program, or the MCP tools, declare the memories and links), and it does
not merge duplicates or resolve contradictions. Recall quality (does the
right memory come back for a question) was not measured.

Each folder has a README with the exact commands, the script, and
`results/` with the raw output of the run the numbers come from.

## Retraction: a source was wrong, here is the correction

Deleting a source tests the plumbing. The common case is a correction:
source B ("The satay sauce is peanut-free") turns out to be wrong, and
correction D arrives ("The cook says the satay sauce contains peanuts").
Each tool gets D its own way:

- cheesedb: `RecallWith(B, Fair, Untrusted, Cause: D)` (the text is kept for
  audit), then the program writes the new conclusion on the allergy and D.
- Graphiti and mem0: D is added as new input; their LLM decides what it
  invalidates or changes. Neither has a retract call.

| | cheesedb | Graphiti (3 runs) | mem0 (3 runs) |
|---|---|---|---|
| Wrong claim no longer valid | yes | 3 of 3, but in 2 runs it was marked invalid before D arrived, not because of it | 0 of 3 |
| Conclusion built on B no longer valid | yes | 1 of 3 | 0 of 3 |
| Correction stored | yes | 3 of 3 | 0 of 3 (the LLM stored nothing from D) |
| Allergy kept | yes | 3 of 3 | 3 of 3 |
| Says why a claim was dropped | yes: B names D as its cause | no: when, not why | no |

Chat model `Qwen4-35B-A3B-MLX-4bit` for Graphiti and mem0. In every mem0 run
the LLM stored nothing from B, so the script stored B word for word (as the
conclusion is) to test what D does. No tool, cheesedb included, writes the
new conclusion: the program does. Cognee and LangMem were not run for this
case. Raw output: `<tool>/results/retract.txt`.

```sh
compare/cheesedb/retract.sh                 # needs Ollama (nomic-embed-text)
compare/graphiti/retract.sh                 # + Docker, the LLM_* settings below
compare/mem0/retract.sh                     # RUNS=n changes the 3 runs
```

The model server must return the answer in the message `content`. A server
that moves a structured answer into a separate reasoning field (LM Studio
with "separate reasoning content" on, for this model) makes both tools fail
with an empty response.

## Try it yourself

There are two ways, both run from `bench/`:

- **See it** (a few minutes): `demo.sh` plays the story step by step in plain
  words and marks each result ✓ or ✗ (`PAUSE=1` waits for Enter at each
  step). It saves nothing. `compare/demo-all.sh` plays all three.
- **Reproduce the numbers** (longer): `run.sh` runs the full test, the
  10,000-dependant timing included, and saves the output to `results/`.

```sh
export LLM_URL=http://127.0.0.1:8001/v1 LLM_MODEL=Qwen4-35B-A3B-MLX-4bit LLM_API_KEY=...
compare/demo-all.sh
```

Graphiti and mem0 need their Python environment once, next to the script
(`compare/<tool>/.venv`); the demo prints the exact command if it is
missing. Each demo stores its data in a new temporary folder and removes it,
and its database container, at the end. Any OpenAI-compatible server works
through `LLM_URL`, `LLM_MODEL` and `LLM_API_KEY`; without them the demos use
`qwen2.5:7b` through Ollama. The LLM decides what Graphiti and mem0 store,
so their wording changes between runs, and sometimes it stores nothing from
a step the test needs. That demo then stops and asks for another run, and
`demo-all.sh` goes on with the next tool.
