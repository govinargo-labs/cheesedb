# mem0 (open source)

`mem0ai` 2.2.1 with a Qdrant 1.20.3 server. Chat model
`Qwen4-35B-A3B-MLX-4bit` on a local OpenAI-compatible server; embeddings
`nomic-embed-text` from a local Ollama. The story is the demo
([`demo.py`](demo.py), the steps shown in the video); the timing is
[`run.py`](run.py). Raw output: [`results/`](results/) (`story.txt`,
`timing.txt`, `env.txt`).

## How it was used

- `Memory.from_config` with Qdrant as the vector store. The LLM and
  embedder use mem0's `openai` provider pointed at OpenAI-compatible
  endpoints (the model server, and Ollama's `/v1`). mem0's own `ollama`
  provider would need one more package; mem0's optional extras (BM25
  keyword search, spaCy) are not installed, so search is by vector only.
- Each source: `add(text, user_id=..., metadata={"source": ...})` with
  `infer=True` (the default: an LLM extracts facts and decides to add,
  update or skip).
- The conclusion is stored word for word (`infer=False`): with inference
  on, the LLM sometimes dropped it, and the test needs it stored.
- mem0 has no notion of a source or of what a memory was built on. The
  source is kept in `metadata`, the only place mem0 offers for it, and the
  conclusion's grounds are written in its metadata as `built_on` (mem0
  stores it, nothing acts on it).
- "Delete source B": `get_all(filters={"user_id": ..., "source": "B"})`, then
  `delete(id)` for each. mem0 has no delete by metadata; its only bulk delete
  is `delete_all(user_id/agent_id/run_id)`, also timed (with `run_id` used
  as the source's id).
- Telemetry off (`MEM0_TELEMETRY=False`; mem0 reports to PostHog by
  default). `MEM0_DIR` points at a scratch folder (mem0 writes `~/.mem0`
  otherwise).

## Results

| Question | Result |
|---|---|
| Memory learned from B still returned? | No: the one memory tagged B was deleted. |
| Conclusion still returned? | **Yes.** "The satay is safe for the user" is still the top search hit after B is gone. |
| "Allergic to peanuts" kept? | Yes after deleting B. **But** the LLM stored nothing for C (`results: []`), so the allergy is tagged only with A. **After also deleting A, the allergy is gone**, although C still says it. |
| B's text still on disk? | **Yes.** After a clean stop, "peanut-free" (only B said it; no live memory holds it) is found 3 times in Qdrant's files and 3 times in mem0's `history.db`. |
| Record of the deletion? | Yes: `history.db` keeps a `DELETE` event, **with the deleted text** in `old_memory`. Not tamper-evident. |
| Delete a source with 10,000 memories | **56.8 s** (metadata filter + delete each, median of 3: 54.2, 57.1, 56.8 s); **61.5 s** with `delete_all(run_id)` (61.5, 62.8, 52.6 s). |
| One write (`infer=False`, no LLM call) | 46 ms (median) |

The model reworded B as "User was told that the satay sauce is peanut-free,
relevant to their peanut allergy" and A as "User has a peanut allergy". A
different model, or another run, may store different words; `story.txt`
shows what this run stored.

`history.db` keeping deleted text is by design: `_delete_memory` in
`mem0/memory/main.py` writes the old value into the history table with the
event `DELETE`.

## Repeat

From `bench/`, with Docker and Ollama running and a chat model on any
OpenAI-compatible server:

```sh
uv venv -p 3.12 compare/mem0/.venv
VIRTUAL_ENV=compare/mem0/.venv uv pip install mem0ai==2.2.1
ollama pull nomic-embed-text
export LLM_URL=http://127.0.0.1:8001/v1 LLM_MODEL=Qwen4-35B-A3B-MLX-4bit LLM_API_KEY=...
compare/mem0/run.sh
```

Without `LLM_URL` the chat model is `qwen2.5:7b` from Ollama. The run writes
only to new temporary folders, removed at the end, and to `results/`.

## Retraction

The correction case (a source was wrong, here is the correction) is
[`retract.sh`](retract.sh); see "Retraction" in the [comparison
README](../README.md) for what it checks and the results. Raw output:
[`results/retract.txt`](results/retract.txt).
