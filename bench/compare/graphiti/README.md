# Graphiti

`graphiti-core` 0.32.1 (the open-source engine behind Zep) on Neo4j
Community 5.26.35 in Docker. Chat model `Qwen4-35B-A3B-MLX-4bit` on a local
OpenAI-compatible server; embeddings `nomic-embed-text` from a local Ollama.
The story is the demo ([`demo.py`](demo.py), the steps shown in the video);
the timing is [`run.py`](run.py). Raw output: [`results/`](results/)
(`story.txt`, `timing.txt`, `env.txt`).

## How it was used

- The client setup from Graphiti's README for local models:
  `OpenAIGenericClient` and `OpenAIEmbedder` pointed at OpenAI-compatible
  endpoints (the model server, and Ollama's `/v1`).
- Each source is an episode (`add_episode`). Graphiti extracts facts
  (entity edges) from each episode with the LLM and records, on each fact,
  the episodes that support it.
- Graphiti has no way to say that a fact was built on other facts. The
  conclusion is a fourth episode, with its own text only.
- "Delete source B": `remove_episode(B)`, Graphiti's documented delete. It
  removes facts supported only by B and keeps facts other episodes also
  support.
- Telemetry off (`GRAPHITI_TELEMETRY_ENABLED=false`; Graphiti reports to
  PostHog by default).
- Part 2 builds an episode with 10,000 facts through Graphiti's own bulk
  writer (`add_nodes_and_edges_bulk`, in Graphiti's schema, with a
  ready-made embedding) because 10,000 LLM extractions would take hours on a
  local model. The delete timed is the real `remove_episode`.

## Results

| Question | Result |
|---|---|
| Memory learned from B still returned? | No: the fact supported only by B is deleted. |
| Conclusion still returned? | **Yes.** "The satay is safe for the user, who is allergic to peanuts." stays, and is the top search hit after B is gone. |
| "Allergic to peanuts" kept? | Yes after deleting B. **But** in this run the model extracted no fact from C, so the allergy was supported by A only, and **after also deleting A it was gone**. That part depends on the model: in earlier runs with `qwen2.5:7b`, C's own fact was extracted and stayed. |
| B's text still on disk? | **Yes.** After a clean shutdown (checkpoint), "peanut-free" (only B said it; no live node or fact holds it) is found 12 times in Neo4j's files. Neo4j marks deleted records unused rather than zeroing them; the space may be reused later. |
| Record of the deletion? | None in Graphiti. (Neo4j's transaction log holds the change for its retention period; it is not an audit record.) |
| Delete a source with 10,000 facts | **37.4 s** (median of 3: 40.1, 37.4, 36.2 s) |

The model decides what Graphiti stores, so the wording and the number of
facts change between runs. With this model, two of the three tries made on
the day of this run stored no fact from the conclusion; the demo then stops
and asks for another run, because the later steps would prove nothing. The
run in `results/` is the one that stored it. The delete behaviour above does
not depend on the model: it is Graphiti's code (`remove_episode` in
`graphiti_core/graphiti.py`).

Neo4j packs short text into a compact code that a byte search cannot see,
so "not found" in its files would not prove that the text is gone. Here it
was found.

## Repeat

From `bench/`, with Docker and Ollama running and a chat model on any
OpenAI-compatible server:

```sh
uv venv -p 3.12 compare/graphiti/.venv
VIRTUAL_ENV=compare/graphiti/.venv uv pip install graphiti-core==0.32.1
ollama pull nomic-embed-text
export LLM_URL=http://127.0.0.1:8001/v1 LLM_MODEL=Qwen4-35B-A3B-MLX-4bit LLM_API_KEY=...
compare/graphiti/run.sh
```

Without `LLM_URL` the chat model is `qwen2.5:7b` from Ollama. The run writes
only to new temporary folders, removed at the end, and to `results/`.

## Retraction

The correction case (a source was wrong, here is the correction) is
[`retract.sh`](retract.sh); see "Retraction" in the [comparison
README](../README.md) for what it checks and the results. Raw output:
[`results/retract.txt`](results/retract.txt).
