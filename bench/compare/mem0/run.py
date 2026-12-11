"""Issue #51's timing part on mem0 (open-source `mem0ai`), with a local
Qdrant server and a local Ollama.

mem0 has no idea of a source, so each memory is tagged with the source it
came from in its metadata (mem0's documented way to attach your own data),
and "delete source B" means: list the memories whose metadata says B, then
delete each one (mem0 has no delete by metadata).

This is the timing part: delete the 10,000 memories of one source, two
ways: (a) metadata filter + delete each; (b) delete_all on a run_id used as
the source's id (mem0's only bulk delete). The story part is demo.py
(run.sh runs both). Memories are added with infer=False, so no chat
model is called here.

Environment (see README.md): QDRANT_HOST/QDRANT_PORT, OLLAMA_URL, LLM_MODEL,
EMBED_MODEL, MEM0_DIR (mem0 otherwise writes to ~/.mem0). Telemetry is
switched off before the import.
"""

import os
import statistics
import sys
import time

os.environ["MEM0_TELEMETRY"] = "False"  # it reports to PostHog by default
if "MEM0_DIR" not in os.environ:
    sys.exit("set MEM0_DIR to a scratch folder (mem0 writes to ~/.mem0 otherwise)")

from mem0 import Memory  # noqa: E402

OLLAMA = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434") + "/v1"
LLM = os.environ.get("LLM_MODEL", "qwen2.5:7b")
EMB = os.environ.get("EMBED_MODEL", "nomic-embed-text")
N = int(os.environ.get("N", "10000"))
RUNS = int(os.environ.get("RUNS", "3"))
USER = "u1"


def memory(collection):
    # mem0's OpenAI provider pointed at Ollama's OpenAI-compatible API (the
    # same models; mem0's "ollama" provider would need one more package).
    return Memory.from_config({
        "vector_store": {"provider": "qdrant", "config": {
            "collection_name": collection, "embedding_model_dims": 768,
            "host": os.environ.get("QDRANT_HOST", "127.0.0.1"), "port": int(os.environ.get("QDRANT_PORT", "6333"))}},
        "llm": {"provider": "openai", "config": {
            "model": LLM, "temperature": 0, "api_key": "ollama", "openai_base_url": OLLAMA}},
        "embedder": {"provider": "openai", "config": {
            "model": EMB, "embedding_dims": 768, "api_key": "ollama", "openai_base_url": OLLAMA}},
        "history_db_path": os.path.join(os.environ["MEM0_DIR"], "history.db"),
    })


def timing(run, how):
    m = memory(f"timing_{how}_{run}")
    tag = f"B2-{run}"
    writes = []
    for i in range(N):
        t0 = time.perf_counter()
        meta = {"source": tag}
        if how == "run_id":
            m.add(f"fact {i}: satay batch {i} is peanut-free", user_id=USER, run_id=tag, metadata=meta, infer=False)
        else:
            m.add(f"fact {i}: satay batch {i} is peanut-free", user_id=USER, metadata=meta, infer=False)
        writes.append(time.perf_counter() - t0)
    t0 = time.perf_counter()
    if how == "run_id":
        m.delete_all(user_id=USER, run_id=tag)
    else:
        doomed = m.get_all(filters={"user_id": USER, "source": tag}, top_k=N)["results"]
        for x in doomed:
            m.delete(x["id"])
    took = time.perf_counter() - t0
    left = len(m.get_all(filters={"user_id": USER}, top_k=N)["results"])
    print(f"== part 2 {how} run {run}: add (infer=False) median {statistics.median(writes) * 1000:.1f} ms; "
          f"delete source with {N} dependants: {took * 1000:.0f} ms; memories left {left}")
    return took


if __name__ == "__main__":
    for how in ("metadata", "run_id"):
        t = [timing(r, how) for r in range(1, RUNS + 1)]
        print(f"part 2 {how} median: {statistics.median(t) * 1000:.0f} ms")
