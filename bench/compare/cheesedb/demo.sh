#!/bin/sh
# cheesedb demo for a video. Usage (from bench/): compare/cheesedb/demo.sh
# Run from bench/. Needs a local Ollama with nomic-embed-text (for search).
# No container: cheesedb is a library, the store is a folder in <scratch>.
set -eu
# A new temporary folder, removed at the end: no arguments, so no personal
# folder names appear on screen.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
# Build first, so compiler output never shows in the video.
go build -o "$scratch/demo" ./compare/cheesedb/demo
[ -t 1 ] && clear 2>/dev/null || true  # not when saved by run.sh
"$scratch/demo" -dir "$scratch/data"
