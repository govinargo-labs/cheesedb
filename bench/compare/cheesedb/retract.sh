#!/bin/sh
# Retraction case on cheesedb. Usage (from bench/): compare/cheesedb/retract.sh
# Needs a local Ollama with nomic-embed-text (for search). Saves its output
# to results/retract.txt; the store is a new temporary folder, removed at
# the end.
set -eu
set -o pipefail  # a failing step must stop the run, even when piped into tee
out=compare/cheesedb/results
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
go build -o "$scratch/retract" ./compare/cheesedb/retract
"$scratch/retract" -dir "$scratch/data" | tee "$scratch/retract.txt"
mv "$scratch/retract.txt" "$out/retract.txt"
