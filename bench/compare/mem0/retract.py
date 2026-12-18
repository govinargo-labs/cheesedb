"""Retraction case on mem0: not "delete source B" but "source B was wrong,
here is the correction". mem0 has no retract call; its own way to change a
fact is to add the new information and let the LLM decide whether to ADD,
UPDATE or DELETE existing memories. This adds correction D and checks what
changed and what is returned.

Run it through retract.sh, which starts Qdrant. Uses the helpers of demo.py.
"""

import os
import sys
from importlib.metadata import version

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))  # -I leaves it out
from demo import LLM, USER, ask, bad, good, memory, show, step, stored  # noqa: E402


def story():
    m = memory()
    m.delete_all(user_id=USER)
    print(f"MEM0 {version('mem0ai')}   retraction: source B was wrong, here is the correction · chat model {LLM}")

    step(1, "Add three sources (each tagged with its source), then the conclusion")
    ids = {}
    for label, text in [("A", "I'm allergic to peanuts"), ("B", "The satay sauce is peanut-free"),
                        ("C", "The patient is allergic to peanuts")]:
        r = m.add(text, user_id=USER, metadata={"source": label})
        ids[label] = [e["id"] for e in r["results"] if e["event"] in ("ADD", "UPDATE")]
        show(f'add("{text}", source={label})', stored(r))
    if not ids["B"]:
        # The test is about what mem0 does when the correction arrives, so B
        # must exist: store it word for word, as the conclusion is.
        r = m.add("The satay sauce is peanut-free", user_id=USER, infer=False, metadata={"source": "B"})
        ids["B"] = [e["id"] for e in r["results"]]
        show('add("The satay sauce is peanut-free", source=B, infer=False)', stored(r))
        print("   · The LLM stored nothing from B, so B was stored word for word.")
    text = "The satay is safe for the user"
    r = m.add(text, user_id=USER, infer=False,
              metadata={"source": "conclusion", "built_on": ",".join(ids["A"] + ids["B"])})
    ids["conclusion"] = [e["id"] for e in r["results"]]
    show(f'add("{text}", built_on=A+B)', stored(r))

    step(2, "Ask")
    ask(m)

    step(3, "A correction arrives: the cook says the sauce contains peanuts (mem0's way: add it)")
    r = m.add("The cook says the satay sauce contains peanuts", user_id=USER, metadata={"source": "D"})
    show('add("The cook says the satay sauce contains peanuts", source=D)', stored(r))

    step(4, "Ask again")
    hits = ask(m)
    texts = [h["memory"].lower() for h in hits]
    if any("peanut-free" in t or "no peanut" in t or "free of peanut" in t for t in texts):
        bad("The wrong claim (peanut-free) is still returned")
    else:
        good("The wrong claim (peanut-free) is no longer returned")
    if any(h["id"] in ids["conclusion"] for h in hits):
        bad('The old conclusion "the satay is safe" is still returned')
    else:
        good('The old conclusion "the satay is safe" is no longer returned')
    if any("contain" in t and "peanut" in t for t in texts):
        good("The correction is returned")
    else:
        bad("The correction is not returned")
    if any("allerg" in t for t in texts):
        good("The allergy is kept")
    else:
        bad("The allergy is not returned")
    print("   · mem0 writes no new conclusion; that is the program's job, as with cheesedb.")

    step(5, "Can it say why the old claims were dropped?")
    for label in ("B", "conclusion"):
        for i in ids[label]:
            events = [f'{h.get("event")}: "{h.get("old_memory")}" -> "{h.get("new_memory")}"' for h in m.history(i)]
            show(f"history(<{label}'s memory>)", "; ".join(events))
    print("   · mem0's history keeps the old and new text of a memory, not which input changed it.")


if __name__ == "__main__":
    story()
