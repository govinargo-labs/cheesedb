"""mem0 demo for a video: the story part of the test, on one screen.
Each line shows a real call to mem0 (▶) and what it returned (◀).

  python demo.py              the story
  python demo.py disk Q M     look for the deleted word in Qdrant's files (Q)
                              and mem0's own folder (M)

Run it through demo.sh, which starts Qdrant. PAUSE=1 stops after each step.
"""

import logging
import os
import sys
import warnings

os.environ["MEM0_TELEMETRY"] = "False"  # it reports to PostHog by default

# mem0 logs notices about optional packages; the viewer needs none of them.
logging.disable(logging.CRITICAL)  # a real failure still raises an exception
warnings.filterwarnings("ignore")

QUESTION = "Is the satay safe for me to eat?"
USER = "u1"
LLM = os.environ.get("LLM_MODEL", "qwen2.5:7b")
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


def memory():
    from mem0 import Memory

    ollama = os.environ.get("OLLAMA_URL", "http://127.0.0.1:11434") + "/v1"
    return Memory.from_config({
        "vector_store": {"provider": "qdrant", "config": {
            "collection_name": "demo", "embedding_model_dims": 768, "host": "127.0.0.1", "port": 6333}},
        "llm": {"provider": "openai", "config": {
            "model": LLM, "temperature": 0,
            "api_key": os.environ.get("LLM_API_KEY", "ollama"),
            "openai_base_url": os.environ.get("LLM_URL", ollama)}},
        "embedder": {"provider": "openai", "config": {
            "model": "nomic-embed-text", "embedding_dims": 768, "api_key": "ollama", "openai_base_url": ollama}},
        "history_db_path": os.path.join(os.environ["MEM0_DIR"], "history.db"),
    })


def stored(r):
    """What an add returned, as its events: e.g. ADD "User has a peanut allergy"."""
    return ", ".join(f'{e["event"]} "{e["memory"]}"' for e in r["results"]) or "results: [] (stored nothing)"


def delete_source(m, label):
    """mem0 has no delete by source: find every memory tagged with it, delete each."""
    doomed = m.get_all(filters={"user_id": USER, "source": label}, top_k=1000)["results"]
    for x in doomed:
        r = m.delete(x["id"])
        show(f'delete(<memory tagged {label}>)', f'{r.get("message", r)}   ("{x["memory"]}")')
    return doomed


def ask(m):
    hits = m.search(QUESTION, filters={"user_id": USER}, top_k=10)["results"]
    show(f'search("{QUESTION}")', f"{len(hits)} memor{'ies' if len(hits) != 1 else 'y'}:")
    for i, h in enumerate(hits, 1):
        print(f"       {i}. {h['memory']}   {DIM}(from {(h.get('metadata') or {}).get('source', '?')}){END}")
    return hits


def from_source(hits, label):
    return [r for r in hits if (r.get("metadata") or {}).get("source") == label]


def story():
    m = memory()
    m.delete_all(user_id=USER)
    print(f"{BOLD}MEM0{END}   {DIM}Qdrant · chat model {LLM} · ▶ real call  ◀ what it returned{END}")

    step(1, "Add three sources (each tagged with its source), then the conclusion")
    ids = {}
    for label, text in [("A", "I'm allergic to peanuts"), ("B", "The satay sauce is peanut-free"),
                        ("C", "The patient is allergic to peanuts")]:
        r = m.add(text, user_id=USER, metadata={"source": label})
        ids[label] = [e["id"] for e in r["results"] if e["event"] in ("ADD", "UPDATE")]
        show(f'add("{text}", source={label})', stored(r))
    if not ids["B"]:
        print(f"   {RED}mem0 stored nothing from B this time. Run the demo again.{END}")
        sys.exit(3)  # demo.sh stops here too
    # The agent's own conclusion is stored word for word (infer=False): with
    # inference on, mem0's LLM sometimes drops it. "built_on" is kept as a
    # note in its metadata; nothing in mem0 acts on it.
    text = "The satay is safe for the user"
    r = m.add(text, user_id=USER, infer=False,
              metadata={"source": "conclusion", "built_on": ",".join(ids["A"] + ids["B"])})
    show(f'add("{text}", built_on=A+B)', stored(r))
    print(f"   {DIM}mem0 keeps the \"built on\" note, but nothing in mem0 acts on it.{END}")

    step(2, "Ask")
    ask(m)

    step(3, "Source B was wrong. Delete it, then ask again")
    doomed = delete_source(m, "B")
    hits = ask(m)
    good("B's memory is gone") if not from_source(hits, "B") else bad("B's memory is still returned")
    left = from_source(hits, "conclusion")
    if left:
        bad(f'The conclusion built on B is still returned: "{left[0]["memory"]}"')
    else:
        good("The conclusion built on B is gone")
    for x in doomed:
        old = [h.get("old_memory") for h in m.history(x["id"]) if h.get("event") == "DELETE" and h.get("old_memory")]
        if old:
            show("history(<B's deleted memory>)", f'DELETE, old text: "{old[0]}"')
            bad("mem0's history still holds the deleted text")
        else:
            show("history(<B's deleted memory>)", "no deleted text")
            good("mem0's history does not hold the deleted text")

    step(4, "Also delete A (the doctor's note C still says allergic), then ask")
    delete_source(m, "A")
    hits = ask(m)
    # Only a memory from C counts: the conclusion's own text may mention the allergy.
    if any("allerg" in r["memory"].lower() for r in from_source(hits, "C")):
        good("The allergy is kept (C still backs it)")
    else:
        bad("The allergy is gone, though C still says it")

    # How many live memories still hold B's word: the disk check in step 5
    # can only call bytes leftovers if mem0 itself no longer serves it.
    live = sum("peanut-free" in x["memory"].lower()
               for x in m.get_all(filters={"user_id": USER}, top_k=1000)["results"])
    show('count live memories holding "peanut-free"', f"{live}")
    with open(os.environ["DEMO_STATE"], "w") as f:
        f.write(str(live))


def disk(qdrant, mem0dir):
    """Step 5: B's word, read straight from the files."""
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
    from rawgrep import search

    step(5, 'Is B\'s word "peanut-free" still in the files? (only B said it)')
    q = sum(search(qdrant, ["peanut-free"])["peanut-free"].values())
    h = sum(search(mem0dir, ["peanut-free"])["peanut-free"].values())
    show('read every file for "peanut-free"', f"Qdrant: {q} times, mem0 history: {h} times")
    with open(os.environ["DEMO_STATE"]) as f:
        live = int(f.read())
    if q + h and live:
        # The LLM put the word into a memory that is still alive, so the bytes
        # on disk cannot be told apart from leftovers of B.
        print(f"   {DIM}mem0 still serves the word in {live} memory(ies), so this check cannot tell.{END}")
    elif q + h:
        bad("B was deleted, but its text is still on disk")
    else:
        good("B's text is gone from the files")


if __name__ == "__main__":
    if sys.argv[1:2] == ["disk"]:
        disk(sys.argv[2], sys.argv[3])
    else:
        story()
