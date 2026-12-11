#!/bin/sh
# Issue #51 test on cheesedb. Usage (from bench/): compare/cheesedb/run.sh
# Part 1 is the demo itself (demo.sh: the same steps as the video), run
# without pauses. Part 2 times deleting a source with 10,000 memories, in a
# new temporary folder removed at the end. Needs a local Ollama with
# nomic-embed-text (for the demo's search) and macOS (for env.txt).
set -eu
set -o pipefail  # a failing step must stop the run, even when piped into tee
out=compare/cheesedb/results
# Write into results.partial/ and move the files into results/ only after the
# whole run succeeded, so a failed run never empties the published output.
tmp=$out.partial; rm -rf "$tmp"; mkdir -p "$tmp" "$out"
{ echo "commit: $(git rev-parse --short HEAD) (plus uncommitted changes: $(git status --porcelain | wc -l | tr -d ' ') files)"
  go version; sw_vers | tr '\n' ' '; echo; sysctl -n machdep.cpu.brand_string
  echo "ollama: $(ollama --version 2>&1 | tail -1)"; ollama list | grep nomic; } > "$tmp/env.txt"
PAUSE=0 compare/cheesedb/demo.sh | tee "$tmp/story.txt"

scratch=$(mktemp -d)   # a new folder, so nothing of yours is touched
trap 'rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
go run ./compare/cheesedb -dir "$scratch/data" -n 10000 -runs 3 | tee "$tmp/timing.txt"
mv "$tmp"/* "$out"/ && rmdir "$tmp"
