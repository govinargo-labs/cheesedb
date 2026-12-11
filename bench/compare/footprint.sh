#!/bin/sh
# What each tool needs installed to run the test. Usage: compare/footprint.sh <venv-dir-prefix>
# Run from bench/. <venv-dir-prefix>-<tool> are the venvs the runs used.
set -u
p=$1
server() {
  case $1 in
    graphiti) echo "Neo4j server ($(docker image ls neo4j:5.26.35-community --format '{{.Size}}') image, Java)";;
    mem0) echo "Qdrant server ($(docker image ls qdrant/qdrant:v1.20.3 --format '{{.Size}}') image)";;
    langmem) echo "none (RAM only: LangGraph's InMemoryStore)";;
    *) echo "none (embedded files)";;
  esac
}
echo "tool | installed size | third-party packages | server it needs"
bin=$(mktemp -d); (cd .. && go build -o "$bin/cheesedb" ./cmd/cheesedb)
echo "cheesedb | $(du -sh "$bin/cheesedb" | cut -f1) single binary | 0 (Go standard library only) | none (embedded files)"
for t in graphiti mem0 cognee langmem; do
  [ -d "$p-$t" ] || continue
  n=$(ls -d "$p-$t"/lib/python3.12/site-packages/*.dist-info | wc -l | tr -d ' ')
  echo "$t | $(du -sh "$p-$t" | cut -f1) venv (plus Python 3.12, not counted) | $n | $(server $t)"
done
rm -rf "$bin"
