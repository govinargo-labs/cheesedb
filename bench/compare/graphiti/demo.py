"""Graphiti demo for a video: the story part of the test, on one screen.
Each line shows a real call to Graphiti (▶) and what it returned (◀).

  python demo.py          the story
  python demo.py disk D   look for the deleted word in Neo4j's files in D

Run it through demo.sh, which starts Neo4j. PAUSE=1 stops after each step.
"""

import asyncio
import logging
import os
import sys
from datetime import datetime, timezone

os.environ["GRAPHITI_TELEMETRY_ENABLED"] = "false"  # it reports to PostHog by default
os.environ.setdefault("EMBEDDING_DIM", "768")  # nomic-embed-text

from graphiti_core import Graphiti  # noqa: E402
from graphiti_core.cross_encoder.openai_reranker_client import OpenAIRerankerClient  # noqa: E402
from graphiti_core.embedder.openai import OpenAIEmbedder, OpenAIEmbedderConfig  # noqa: E402
from graphiti_core.llm_client.config import LLMConfig  # noqa: E402
from graphiti_core.llm_client.openai_generic_client import OpenAIGenericClient  # noqa: E402
from graphiti_core.nodes import EpisodeType  # noqa: E402

# Graphiti and Neo4j log internal notices, even harmless "index already
# exists" errors at start-up; the viewer needs none of them. A real failure
# still stops the demo with an exception.
logging.disable(logging.CRITICAL)

OLLAMA = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434") + "/v1"
LLM_URL = os.environ.get("LLM_URL", OLLAMA)
LLM_KEY = os.environ.get("LLM_API_KEY", "ollama")
LLM = os.environ.get("LLM_MODEL", "qwen2.5:7b")
EMB = os.environ.get("EMBED_MODEL", "nomic-embed-text")
QUESTION = "Is the satay safe for me to eat?"
PAUSE = os.environ.get("PAUSE", "0") == "1" and sys.stdin.isatty()

# Colours only on a terminal, so a saved log stays plain text.
TTY = sys.stdout.isatty() and "NO_COLOR" not in os.environ
BOLD, DIM, RED, GREEN, CYAN, YELLOW, END = (
    ("\033[1m", "\033[2m", "\033[31m", "\033[32m", "\033[36m", "\033[33m", "\033[0m") if TTY else ("",) * 7
)


def step(n, title):
    if PAUSE and n > 1:
        input(f"{DIM}(Enter){END}")
    print(f"\n{BOLD}{CYAN}{n}  {title}{END}")


def show(code, result):
    """One real call and what it returned, on one line when it fits."""
    if len(code) + len(result) < 95:
        print(f"   {YELLOW}▶ {code}{END}   ◀ {result}")
    else:
        print(f"   {YELLOW}▶ {code}{END}\n     ◀ {result}")


def good(text):
    print(f"   {GREEN}✓ {text}{END}")


def bad(text):
    print(f"   {RED}✗ {text}{END}")


def graphiti():
    cfg = LLMConfig(api_key=LLM_KEY, model=LLM, small_model=LLM, base_url=LLM_URL)
    llm = OpenAIGenericClient(config=cfg)
    return Graphiti(
        os.environ.get("NEO4J_URI", "bolt://127.0.0.1:7687"), "neo4j", os.environ["NEO4J_PASSWORD"],
        llm_client=llm,
        embedder=OpenAIEmbedder(config=OpenAIEmbedderConfig(
            api_key="ollama", embedding_model=EMB, embedding_dim=768, base_url=OLLAMA)),
        cross_encoder=OpenAIRerankerClient(client=llm, config=cfg),
    )


async def add(g, sources, label, kind, text):
    r = await g.add_episode(name=label, episode_body=text, source_description=kind,
                            reference_time=datetime.now(timezone.utc), source=EpisodeType.text, group_id="demo")
    sources[r.episode.uuid] = label
    facts = ", ".join(f'"{e.fact}"' for e in r.edges) or "no fact"
    show(f'add_episode("{text}")', f"learned {facts}   ({label})")
    return r


async def ask(g, sources):
    hits = await g.search(QUESTION, group_ids=["demo"], num_results=10)
    show(f'search("{QUESTION}")', f"{len(hits)} fact{'s' if len(hits) != 1 else ''}:")
    for i, e in enumerate(hits, 1):
        print(f"       {i}. {e.fact}   {DIM}(from {', '.join(sources.get(u, '?') for u in e.episodes)}){END}")
    return hits


async def remove(g, sources, label):
    uuid = next(u for u, l in sources.items() if l == label)
    r = await g.remove_episode(uuid, group_id="demo")
    show(f"remove_episode({label})", f"{r}")


def came_from(hits, sources, label):
    return [e for e in hits if label in [sources.get(u) for u in e.episodes]]


async def story():
    g = graphiti()
    try:
        await g.build_indices_and_constraints()
        await g.driver.execute_query("MATCH (n {group_id: 'demo'}) DETACH DELETE n")
        sources = {}  # Graphiti's id for each text -> our label

        print(f"{BOLD}GRAPHITI{END}   {DIM}Neo4j · chat model {LLM} · ▶ real call  ◀ what it returned{END}")

        step(1, "Add three sources, then the agent's conclusion (built on A and B)")
        await add(g, sources, "A", "user message", "I'm allergic to peanuts")
        await add(g, sources, "B", "web page", "The satay sauce is peanut-free")
        await add(g, sources, "C", "doctor's note", "The patient is allergic to peanuts")
        r = await add(g, sources, "conclusion", "agent conclusion", "The satay is safe for the user")
        if not r.edges:
            # The LLM decides what to store; a small or busy model sometimes skips it.
            print(f"   {RED}Graphiti stored no fact from the conclusion this time. Run the demo again.{END}")
            sys.exit(3)  # demo.sh stops here too
        print(f"   {DIM}Graphiti has no way to record that the conclusion was built on A and B.{END}")

        step(2, "Ask")
        await ask(g, sources)

        step(3, "Source B was wrong. Delete it, then ask again")
        await remove(g, sources, "B")
        hits = await ask(g, sources)
        good("B's fact is gone") if not came_from(hits, sources, "B") else bad("B's fact is still returned")
        left = came_from(hits, sources, "conclusion")
        if left:
            bad(f'The conclusion built on B is still returned: "{left[0].fact}"')
        else:
            good("The conclusion built on B is gone")

        step(4, "Also delete A (the doctor's note C still says allergic), then ask")
        await remove(g, sources, "A")
        hits = await ask(g, sources)
        # Only a fact from C counts: the conclusion's own text may mention the allergy.
        if any("allerg" in e.fact.lower() for e in came_from(hits, sources, "C")):
            good("The allergy is kept (C still backs it)")
        else:
            bad("The allergy is gone, though C still says it")

        # How many live places still hold B's word: the disk check in step 5
        # can only call bytes leftovers if Graphiti itself no longer serves it.
        live = 0
        for q in ("MATCH (n) WHERE any(k IN keys(n) WHERE CASE WHEN n[k] IS :: STRING "
                  "THEN toLower(n[k]) CONTAINS 'peanut-free' ELSE false END) RETURN count(n) AS c",
                  "MATCH ()-[r]->() WHERE any(k IN keys(r) WHERE CASE WHEN r[k] IS :: STRING "
                  "THEN toLower(r[k]) CONTAINS 'peanut-free' ELSE false END) RETURN count(r) AS c"):
            rows, _, _ = await g.driver.execute_query(q)
            live += rows[0]["c"]
        show('count live nodes and facts holding "peanut-free"', f"{live}")
        with open(os.environ["DEMO_STATE"], "w") as f:
            f.write(str(live))
    finally:
        await g.close()


def disk(folder):
    """Step 5: B's word, read straight from Neo4j's files."""
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
    from rawgrep import search

    step(5, 'Is B\'s word "peanut-free" still in Neo4j\'s files? (only B said it)')
    found = search(folder, ["peanut-free"])["peanut-free"]
    show('read every file for "peanut-free"', f"found {sum(found.values())} times")
    with open(os.environ["DEMO_STATE"]) as f:
        live = int(f.read())
    if found and live:
        # The LLM put the word into a fact that is still alive, so the bytes
        # on disk cannot be told apart from leftovers of B.
        print(f"   {DIM}Graphiti still serves the word in {live} place(s), so this check cannot tell.{END}")
    elif found:
        bad("B was deleted, but its text is still on disk")
    else:
        # Neo4j packs short text into a compact code, which a byte search
        # cannot see, so "not found" does not prove the text is gone.
        print(f"   {DIM}Not found as plain text; Neo4j packs short text, so this check cannot tell.{END}")


if __name__ == "__main__":
    if sys.argv[1:2] == ["disk"]:
        disk(sys.argv[2])
    else:
        asyncio.run(story())
