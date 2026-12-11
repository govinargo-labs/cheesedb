# LangMem

`langmem` 0.0.30 on LangGraph 1.3.1, with LangGraph's `InMemoryStore` (the
store in LangMem's quickstart). Chat model `Qwen4-35B-A3B-MLX-4bit` on a
local OpenAI-compatible server; embeddings `nomic-embed-text` from a local
Ollama. Raw output: [`results/`](results/).

## How it was used

- `create_memory_store_manager(llm, namespace=..., store=..., enable_deletes=True)`:
  for each conversation, an LLM decides which memories to create, rewrite
  or delete in the store. The chat model and embeddings are LangChain's
  OpenAI classes pointed at OpenAI-compatible endpoints.
- Each source is one user message; the conclusion is a fourth message.
- LangMem has no notion of a source. The script keeps its own list of the
  keys each message created, and also prints every memory an LLM step
  rewrote, since the store keeps no record of which conversation did it.
- "Delete source B": `store.delete(namespace, key)` for each key B created.
- LangSmith tracing is switched off in `run.sh`, so no text leaves the
  machine.

## Results

| Question | Result |
|---|---|
| Memory learned from B still returned? | **Yes.** B created no memory of its own: the LLM folded B's claim into A's memory ("...I read on a web page: the satay sauce is peanut-free..."), as a claim to doubt. The delete of B finds nothing to remove (0 keys), and B's words stay inside A's memory. |
| Conclusion still returned? | No separate conclusion was stored: C and the conclusion added nothing new. The one memory left still carries B's claim. |
| "Allergic to peanuts" kept? | After deleting B, yes (A's memory). **After also deleting A, nothing is left**: C added no memory of its own, so the allergy it states is gone. |
| B's text still on disk? | Not applicable: the quickstart store is in RAM. LangGraph's persistent stores (for example Postgres) were not tested. |
| Record of the deletion? | None. |
| Delete 10,000 keys of one source | 11.1 ms (median of 3: 12.2, 10.8, 11.1 ms), in RAM with no disk writes, keys tracked by the script (LangMem cannot find them by source). |
| One write (`manager.invoke`, LLM) | 8-57 s |

What the LLM merges and rewrites changes from run to run and from model to
model: an earlier run with `qwen2.5:7b` stored the conclusion twice and
overwrote C's memory. The design point does not change with the model:
memories carry no source, an update can fold one source's claim into
another source's memory, and nothing records it.

## Repeat

From `bench/`, with Ollama running and a chat model on any
OpenAI-compatible server:

```sh
uv venv -p 3.12 /path/to/venv-langmem
VIRTUAL_ENV=/path/to/venv-langmem uv pip install langmem==0.0.30
ollama pull nomic-embed-text
export LLM_URL=http://127.0.0.1:8001/v1 LLM_MODEL=Qwen4-35B-A3B-MLX-4bit LLM_API_KEY=...
compare/langmem/run.sh /path/to/venv-langmem
```

Without `LLM_URL` the chat model is `qwen2.5:7b` from Ollama.
