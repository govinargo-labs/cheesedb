"""Retraction case on Graphiti: not "delete source B" but "source B was
wrong, here is the correction". Graphiti has no retract call; its own way to
change a fact is to add the new information as an episode and let the LLM
mark the facts it contradicts as invalid (invalid_at / expired_at). This
adds correction D and checks what was invalidated and what is returned.

Run it through retract.sh, which starts Neo4j. Uses the helpers of demo.py.
"""

import asyncio
import os
import sys
from datetime import datetime, timezone
from importlib.metadata import version

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))  # -I leaves it out
from demo import LLM, QUESTION, add, bad, came_from, good, graphiti, show, step  # noqa: E402


# When the correction was added; None until then. Output says "before" or
# "after the correction" instead of printing times, so a saved run carries
# no dates.
SINCE = None


def native(t):
    """Neo4j's own time type, or a Python datetime, as a Python datetime."""
    return t.to_native() if hasattr(t, "to_native") else t


def state(when):
    """A fact's validity as Graphiti records it, given its invalidation time."""
    if not when:
        return "valid"
    if SINCE is None:
        return "marked invalid"
    return "marked invalid " + ("before" if native(when) < SINCE else "after") + " the correction"


async def ask(g, sources):
    hits = await g.search(QUESTION, group_ids=["demo"], num_results=10)
    show(f'search("{QUESTION}")', f"{len(hits)} fact{'s' if len(hits) != 1 else ''}:")
    for i, e in enumerate(hits, 1):
        src = ", ".join(sources.get(u, "?") for u in e.episodes)
        print(f"       {i}. {e.fact}   (from {src}; {state(e.expired_at or e.invalid_at)})")
    return hits


def check(hits, sources, label, what, want_gone):
    """want_gone: the fact should not be returned as valid. A fact marked
    invalid before the correction was added was not retracted because of it."""
    valid = [e for e in came_from(hits, sources, label) if not (e.expired_at or e.invalid_at)]
    marked = [e for e in came_from(hits, sources, label) if e.expired_at or e.invalid_at]
    early = [e for e in marked if native(e.expired_at or e.invalid_at) < SINCE]
    if want_gone:
        if valid:
            bad(f'{what} is still returned as valid: "{valid[0].fact}"')
        elif early:
            bad(f"{what} is marked invalid, but before the correction arrived (not because of it)")
        elif marked:
            good(f"{what} is returned, but marked invalid after the correction")
        else:
            good(f"{what} is no longer returned")
    else:
        good(f"{what} is returned") if valid else bad(f"{what} is not returned")


async def story():
    g = graphiti()
    try:
        await g.build_indices_and_constraints()
        await g.driver.execute_query("MATCH (n {group_id: 'demo'}) DETACH DELETE n")
        sources = {}
        print(f"GRAPHITI {version('graphiti-core')}   retraction: source B was wrong, here is the correction"
              f" · chat model {LLM}")

        step(1, "Add three sources, then the agent's conclusion (built on A and B)")
        await add(g, sources, "A", "user message", "I'm allergic to peanuts")
        await add(g, sources, "B", "web page", "The satay sauce is peanut-free")
        await add(g, sources, "C", "doctor's note", "The patient is allergic to peanuts")
        r = await add(g, sources, "conclusion", "agent conclusion", "The satay is safe for the user")
        if not r.edges:
            print("   Graphiti stored no fact from the conclusion this time. Run it again.")
            sys.exit(3)

        step(2, "Ask")
        await ask(g, sources)

        step(3, "A correction arrives: the cook says the sauce contains peanuts (Graphiti's way: a new episode)")
        global SINCE
        SINCE = datetime.now(timezone.utc)
        await add(g, sources, "D", "user message", "The cook says the satay sauce contains peanuts")

        step(4, "Ask again")
        hits = await ask(g, sources)
        check(hits, sources, "B", "The wrong claim (from B)", True)
        check(hits, sources, "conclusion", 'The old conclusion "the satay is safe"', True)
        check(hits, sources, "D", "The correction (from D)", False)
        if any("allerg" in e.fact.lower() and not (e.expired_at or e.invalid_at)
               for e in came_from(hits, sources, "A") + came_from(hits, sources, "C")):
            good("The allergy is kept")
        else:
            bad("The allergy is not returned")
        print("   · Graphiti writes no new conclusion; that is the program's job, as with cheesedb.")

        step(5, "Can it say why the old claims were dropped?")
        rows, _, _ = await g.driver.execute_query(
            "MATCH ()-[r:RELATES_TO {group_id: 'demo'}]->() RETURN r.fact AS fact, r.episodes AS eps, "
            "r.invalid_at AS inv, r.expired_at AS exp ORDER BY r.created_at")
        for row in rows:
            src = ", ".join(sources.get(u, "?") for u in row["eps"])
            show(f'fact "{row["fact"]}"', f"from {src}; {state(row['exp'] or row['inv'])}")
        print("   · Graphiti keeps when a fact became invalid, not which episode made it so.")
    finally:
        await g.close()


if __name__ == "__main__":
    asyncio.run(story())
