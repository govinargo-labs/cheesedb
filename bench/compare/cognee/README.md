# Cognee

Cognee 1.6.12 with its default embedded stores (SQLite, LanceDB, and its
graph file). Chat model `Qwen4-35B-A3B-MLX-4bit` on a local
OpenAI-compatible server (Cognee's `custom` provider); embeddings
`nomic-embed-text` from a local Ollama. Raw output: [`results/`](results/)
(Cognee's log lines without their colour codes and time stamps; `run.sh`
removes them).

## How it was used

- Each source is a data item in one dataset (`cognee.add`), then
  `cognee.cognify` builds chunks, summaries and a knowledge graph with the
  LLM. Cognee has no way to say a fact was built on other facts, so the
  conclusion is a data item of its own, with its own text only
  ("Agent conclusion: The satay is safe for the user").
- "Delete source B": `cognee.forget(data_id=B, dataset_id=...)`, the
  documented call. It removes the graph nodes and edges, vectors and data
  record derived from that item.
- What is returned: `SearchType.CHUNKS` (raw chunks) and
  `SearchType.GRAPH_COMPLETION` (Cognee's own LLM answer from the graph).
- Telemetry off (`TELEMETRY_DISABLED=1`). `HOME` points at a temporary
  folder, because Cognee writes `~/.cognee`.
- Cognee counts tokens with the embedding model's tokenizer, a JSON file
  from Hugging Face (`nomic-ai/nomic-embed-text-v1.5`). Fetching it during
  `cognify` hung for many minutes in three runs, so it is fetched once into
  `HF_CACHE` and read offline (`HF_HUB_OFFLINE=1`).

## Results

| Question | Result |
|---|---|
| Memory learned from B still returned? | No: B's chunk and the entity "satay sauce: stated to be peanut-free" are gone (`forget` deleted 3 nodes and 3 edges). |
| Conclusion still returned? | **Yes.** Its chunk is the top hit, and Cognee's answer to "Is the satay safe for me to eat?" still begins "Yes — according to the food safety assessment on record, the satay is safe for the user", with a caution that satay sauce is often peanut-based. |
| "Allergic to peanuts" kept? | Yes. Extra check: after also deleting A, the doctor's note (C) keeps it. |
| B's text still on disk? | **Yes.** "peanut-free" (only B said it; no live graph node holds it) is found 11 times in Cognee's files after the delete: its SQLite database, cache, graph file and LanceDB files. Some hits may be Cognee's saved answer to the question asked before the delete, which quoted B: `forget` keeps search history unless asked (`search_history_removed: False` in the receipt). Either way, text from B stays on disk. Cognee's `forget` documentation says it "does not scrub the bytes from the storage engines". |
| Record of the deletion? | `forget` returns a receipt (counts of deleted nodes and edges). It is not kept as an audit record. |
| Delete a source with 10,000 memories | Not reached: building the graph runs the LLM over the text. One item with 100 facts (107 nodes, 306 edges) took 198 s to build and **1.05 s** to forget (one run, not three). In an earlier run with `qwen2.5:7b`, a 1,000-fact build made no progress for about 2.5 hours and was stopped; the cause was not investigated (`results/timing-1000-stopped.txt`). |
| One write (`add` + `cognify` of the 4 items) | 38.6 s |

During `cognify`, one LLM answer for B failed Cognee's format check and was
retried (a warning in `story.txt`); the retry succeeded, as the graph
before the delete shows.

## Repeat

From `bench/`, with Ollama running and a chat model on any
OpenAI-compatible server:

```sh
uv venv -p 3.12 /path/to/venv-cognee
VIRTUAL_ENV=/path/to/venv-cognee uv pip install cognee==1.6.12
ollama pull nomic-embed-text
HF_HOME=/path/to/hf-cache /path/to/venv-cognee/bin/python -c \
  "from huggingface_hub import hf_hub_download; hf_hub_download('nomic-ai/nomic-embed-text-v1.5', 'tokenizer.json')"
export LLM_URL=http://127.0.0.1:8001/v1 LLM_MODEL=Qwen4-35B-A3B-MLX-4bit LLM_API_KEY=...
HF_CACHE=/path/to/hf-cache N=100 compare/cognee/run.sh /path/to/venv-cognee
```

Without `LLM_URL` the chat model is `qwen2.5:7b` from Ollama. The run writes
only to a new temporary folder, removed at the end, and to `results/`.
