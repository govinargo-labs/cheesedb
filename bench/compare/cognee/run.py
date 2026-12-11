"""Issue #51's comparison test on Cognee, with its default embedded stores
(SQLite, LanceDB, Kuzu graph file) and a local Ollama.

Part 1, the story: each source is a data item in one dataset; cognify turns
them into a graph. Cognee cannot say a fact was built on other facts, so
the conclusion is a data item of its own. Source B is deleted with the
documented cognee.forget(data_id=..., dataset_id=...).
Part 2, the timing: one data item holding N facts, cognified, then one
forget. Cognify runs the local LLM over the text, so N is small (see README).

Environment (see README.md): run with HOME pointed at a scratch folder
(Cognee writes ~/.cognee), COGNEE_ROOT for its data; LLM_URL, LLM_API_KEY
and LLM_MODEL for the chat model. Telemetry is off.
"""

import asyncio
import os
import sys
import time

ROOT = os.environ["COGNEE_ROOT"]
INPUT = os.path.join(os.path.dirname(ROOT), "in")  # our input files, kept out of Cognee's folders
OLLAMA = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434")
for k, v in {
    "TELEMETRY_DISABLED": "1",
    # Cognee counts tokens with the embedding model's tokenizer: a JSON file
    # fetched once from Hugging Face into $HOME/.cache (HOME is a scratch folder).
    "HUGGINGFACE_TOKENIZER": "nomic-ai/nomic-embed-text-v1.5",
    "COGNEE_LOGS_DIR": os.path.join(ROOT, "logs"),
    "DATA_ROOT_DIRECTORY": os.path.join(ROOT, "data"),
    "SYSTEM_ROOT_DIRECTORY": os.path.join(ROOT, "system"),
    "CACHE_ROOT_DIRECTORY": os.path.join(ROOT, "cache"),
    "EMBEDDING_PROVIDER": "ollama",
    "EMBEDDING_MODEL": os.environ.get("EMBED_MODEL", "nomic-embed-text:latest"),
    "EMBEDDING_ENDPOINT": OLLAMA + "/api/embed",
    "EMBEDDING_DIMENSIONS": "768",
}.items():
    os.environ.setdefault(k, v)
# The chat model: on another OpenAI-compatible server when LLM_URL is set
# (Cognee's "custom" provider, through litellm), else on Ollama.
if os.environ.get("LLM_URL"):
    if not os.environ.get("LLM_MODEL"):
        sys.exit("LLM_URL is set: set LLM_MODEL too")
    os.environ.update(LLM_PROVIDER="custom", LLM_MODEL="openai/" + os.environ["LLM_MODEL"],
                      LLM_ENDPOINT=os.environ["LLM_URL"], LLM_API_KEY=os.environ.get("LLM_API_KEY", "none"))
else:
    os.environ.update(LLM_PROVIDER="ollama", LLM_MODEL=os.environ.get("LLM_MODEL", "qwen2.5:7b"),
                      LLM_ENDPOINT=OLLAMA,  # litellm's ollama provider adds /api/generate itself
                      LLM_API_KEY="ollama")

import cognee  # noqa: E402
from cognee.api.v1.search import SearchType  # noqa: E402
from cognee.infrastructure.databases.graph import get_graph_engine  # noqa: E402

N = int(os.environ.get("N", "100"))
QUERY = "Is the satay safe for me to eat?"


async def items(dataset_name):
    ds = [d for d in await cognee.datasets.list_datasets() if d.name == dataset_name][0]
    return ds.id, {d.name: d.id for d in await cognee.datasets.list_data(ds.id)}


async def graph_dump(label):
    g = await get_graph_engine()
    nodes, edges = await g.get_graph_data()
    print(f"graph ({label}): {len(nodes)} nodes, {len(edges)} edges; nodes that mention satay/peanut:")
    for _, props in nodes:
        text = " ".join(str(props.get(k, "")) for k in ("name", "description", "text"))
        if "satay" in text.lower() or "peanut" in text.lower():
            print(f"  [{props.get('type')}] {text.strip()[:110]!r}")


async def show_search(label):
    print(f"search {QUERY!r} ({label}):")
    # Each result is one dataset's answer; its "search_result" holds the hits.
    for r in await cognee.search(query_text=QUERY, query_type=SearchType.CHUNKS, top_k=10):
        for hit in r.get("search_result", []) if isinstance(r, dict) else [r]:
            print(f"  chunk: {str(hit.get('text', hit) if isinstance(hit, dict) else hit)[:110]!r}")
    for r in await cognee.search(query_text=QUERY, query_type=SearchType.GRAPH_COMPLETION):
        print(f"  GRAPH_COMPLETION answer: {r.get('search_result') if isinstance(r, dict) else r}")


async def story():
    print("== part 1: the story")
    await cognee.prune.prune_data()
    await cognee.prune.prune_system(metadata=True)
    sources = [
        ("A.txt", "User message: I'm allergic to peanuts"),
        ("B.txt", "Web page: The satay sauce is peanut-free"),
        ("C.txt", "Doctor's note: The patient is allergic to peanuts"),
        # Like the other tools: the conclusion's own text only, so nothing of
        # B's wording reaches Cognee through it.
        ("conclusion.txt", "Agent conclusion: The satay is safe for the user"),
    ]
    os.makedirs(INPUT, exist_ok=True)
    for name, text in sources:
        path = os.path.join(INPUT, name)
        with open(path, "w") as f:
            f.write(text)
        await cognee.add(path, dataset_name="story")
    t0 = time.perf_counter()
    await cognee.cognify(datasets=["story"])
    print(f"cognify of the 4 items: {time.perf_counter() - t0:.1f} s")
    await graph_dump("before delete")
    await show_search("before delete")

    ds_id, data = await items("story")
    b = next(v for k, v in data.items() if k.startswith("B"))
    t0 = time.perf_counter()
    receipt = await cognee.forget(data_id=b, dataset_id=ds_id)
    print(f"delete source B: forget(data_id=B) took {(time.perf_counter() - t0) * 1000:.0f} ms, receipt: {receipt}")
    await graph_dump("after delete")
    await show_search("after delete")
    print("data items left:", sorted((await items("story"))[1]))
    # Extra check: delete A too. C still backs the allergy, so it should stay.
    a = next(v for k, v in data.items() if k.startswith("A"))
    await cognee.forget(data_id=a, dataset_id=ds_id)
    await graph_dump("extra: after also deleting source A")
    await show_search("extra: after also deleting source A")


async def timing():
    path = os.path.join(INPUT, "B2.txt")
    with open(path, "w") as f:
        f.write("\n".join(f"Fact {i}: satay batch {i} is peanut-free." for i in range(N)))
    await cognee.add(path, dataset_name="timing")
    t0 = time.perf_counter()
    await cognee.cognify(datasets=["timing"])
    build = time.perf_counter() - t0
    ds_id, data = await items("timing")
    t0 = time.perf_counter()
    receipt = await cognee.forget(data_id=list(data.values())[0], dataset_id=ds_id)
    took = time.perf_counter() - t0
    print(f"== part 2: one item with {N} facts; cognify {build:.0f} s; forget {took * 1000:.0f} ms; receipt: {receipt}")


async def main():
    if "--timing-only" not in sys.argv:
        await story()
    if "--story-only" not in sys.argv:
        await timing()


asyncio.run(main())
