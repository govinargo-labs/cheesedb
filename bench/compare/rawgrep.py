"""Search every file under a folder, byte by byte and ignoring ASCII case,
for each phrase given. The same rule as `cheesedb find`: it reads the raw
files, not the tool's API, so it shows what is really still on disk.

Usage: python3 rawgrep.py <folder> <phrase> [<phrase> ...]
Prints one line per phrase: how many hits, in which files.
Standard library only, so it runs with any Python 3.
"""

import os
import sys


# Files and folders that could not be read; a search that skipped any cannot
# say for sure that a phrase is gone.
skipped = []


def search(folder, phrases):
    needles = {p: p.encode().lower() for p in phrases}
    hits = {p: {} for p in phrases}
    for root, _, files in os.walk(folder, onerror=skipped.append):
        for name in files:
            path = os.path.join(root, name)
            try:
                with open(path, "rb") as f:
                    data = f.read().lower()
            except OSError as e:
                skipped.append(e)  # sockets, files that vanished or are not readable
                continue
            rel = os.path.relpath(path, folder)
            for p, n in needles.items():
                c = data.count(n)
                if c:
                    hits[p][rel] = c
    return hits


if __name__ == "__main__":
    folder, phrases = sys.argv[1], sys.argv[2:]
    result = search(folder, phrases)
    for p in phrases:
        total = sum(result[p].values())
        if total:
            where = ", ".join(os.path.basename(f) for f in result[p])
            print(f'  "{p}": STILL IN THE FILES ({total} times, in {where})')
        else:
            print(f'  "{p}": not found in the files')
    if skipped:
        print(f"  ({len(skipped)} files or folders could not be read)")
