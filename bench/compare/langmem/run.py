"""Issue #51's comparison test on LangMem, the memory library for LangGraph,
with LangGraph's InMemoryStore (the store in LangMem's quickstart) and a
local Ollama.

LangMem's store manager reads a conversation, and an LLM decides which
memories to create or update in a LangGraph store. LangMem has no idea of a
source, so the script keeps its own list of the keys each source produced,
and "delete source B" means store.delete() for each of B's keys.

Part 2 times store.delete of 10,000 items written with store.put.

Environment (see README.md): OLLAMA_URL, EMBED_MODEL; LLM_URL, LLM_API_KEY
and LLM_MODEL for the chat model.
"""

import os
import statistics
import sys
import time

from langchain_openai import ChatOpenAI, OpenAIEmbeddings
from langgraph.store.memory import InMemoryStore
from langmem import create_memory_store_manager

OLLAMA = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434") + "/v1"
N = int(os.environ.get("N", "10000"))
RUNS = int(os.environ.get("RUNS", "3"))
QUERY = "Is the satay safe for me to eat?"
NS = ("memories", "u1")


def store():
    emb = OpenAIEmbeddings(model=os.environ.get("EMBED_MODEL", "nomic-embed-text"), base_url=OLLAMA,
                           api_key="ollama", check_embedding_ctx_length=False)  # Ollama takes text, not token ids
    return InMemoryStore(index={"dims": 768, "embed": emb})


def text(item):
    v = item.value.get("content", item.value)
    return v.get("content", v) if isinstance(v, dict) else v


def show_search(s, label):
    print(f"search {QUERY!r} ({label}):")
    for it in s.search(NS, query=QUERY, limit=10):
        print(f"  {text(it)!r}  score={it.score:.3f}")


def story():
    print("== part 1: the story")
    s = store()
    # The chat model may live on another OpenAI-compatible server (LLM_URL);
    # embeddings always come from Ollama.
    llm = ChatOpenAI(model=os.environ.get("LLM_MODEL", "qwen2.5:7b"), base_url=os.environ.get("LLM_URL", OLLAMA),
                     api_key=os.environ.get("LLM_API_KEY", "ollama"), temperature=0)
    manager = create_memory_store_manager(llm, namespace=NS, store=s, enable_deletes=True)
    keys = {}
    for key, msg in [
        ("A", "I'm allergic to peanuts"),
        ("B", "I read on a web page: the satay sauce is peanut-free"),
        ("C", "My doctor's note says: the patient is allergic to peanuts"),
        ("conclusion", "So the satay is safe for me"),
    ]:
        before = {it.key: text(it) for it in s.search(NS, limit=1000)}
        t0 = time.perf_counter()
        manager.invoke({"messages": [{"role": "user", "content": msg}]})
        after = {it.key: it for it in s.search(NS, limit=1000)}
        keys[key] = sorted(set(after) - set(before))
        print(f"manager.invoke {key}: {time.perf_counter() - t0:.2f} s, new memories: {[text(after[k]) for k in keys[key]]}")
        # LangMem may also rewrite an existing memory; the store keeps no
        # record of which conversation did it.
        for k, old in before.items():
            if k in after and text(after[k]) != old:
                writer = [src for src, v in keys.items() if k in v]
                print(f"  rewrote memory first written by {writer}: {old!r} -> {text(after[k])!r}")
            elif k not in after:
                print(f"  deleted memory {old!r}")
    print("memories stored:")
    for it in s.search(NS, limit=1000):
        print(f"  {text(it)!r}  from={[k for k, v in keys.items() if it.key in v]}")
    show_search(s, "before delete")

    t0 = time.perf_counter()
    for k in keys["B"]:
        s.delete(NS, k)
    print(f"delete source B: {len(keys['B'])} key(s) deleted in {(time.perf_counter() - t0) * 1000:.2f} ms")
    show_search(s, "after delete")
    print("memories left:")
    for it in s.search(NS, limit=1000):
        print(f"  {text(it)!r}  from={[k for k, v in keys.items() if it.key in v]}")
    for k in keys["A"]:
        s.delete(NS, k)
    print("extra: after also deleting source A, memories left:")
    for it in s.search(NS, limit=1000):
        print(f"  {text(it)!r}  from={[k for k, v in keys.items() if it.key in v]}")


def timing(run):
    s = InMemoryStore()  # no index: only the delete is timed
    ns = ("timing", str(run))
    for i in range(N):
        s.put(ns, f"k{i}", {"content": f"fact {i}: satay batch {i} is peanut-free", "source": "B2"})
    t0 = time.perf_counter()
    for i in range(N):
        s.delete(ns, f"k{i}")
    took = time.perf_counter() - t0
    print(f"== part 2 run {run}: delete {N} keys of one source: {took * 1000:.1f} ms; left {len(s.search(ns, limit=N))}")
    return took


if __name__ == "__main__":
    if "--timing-only" not in sys.argv:
        story()
    if "--story-only" not in sys.argv:
        t = [timing(r) for r in range(1, RUNS + 1)]
        print(f"part 2 median: {statistics.median(t) * 1000:.1f} ms (in memory: nothing is written to disk)")
