#!/bin/sh
# Issue #51 test on Graphiti. Usage (from bench/): compare/graphiti/run.sh
# Part 1 is the demo itself (demo.sh: the same steps as the video), run
# without pauses. Part 2 times deleting a source with 10,000 facts in a fresh
# Neo4j container (127.0.0.1 only), removed however the run ends. The chat
# model comes from LLM_URL, LLM_MODEL and LLM_API_KEY, as in the demo.
set -eu
set -o pipefail  # a failing step must stop the run, even when piped into tee
venv=compare/graphiti/.venv
out=compare/graphiti/results
# Write into results.partial/ and move the files into results/ only after the
# whole run succeeded, so a failed run never empties the published output.
tmp=$out.partial; rm -rf "$tmp"; mkdir -p "$tmp" "$out"
PAUSE=0 compare/graphiti/demo.sh | tee "$tmp/story.txt"

pw=$(python3 -c "import secrets;print(secrets.token_hex(12))")
docker rm -f cmp-neo4j >/dev/null 2>&1 || true
docker volume rm cmp-neo4j-data >/dev/null 2>&1 || true
trap 'docker rm -f cmp-neo4j >/dev/null 2>&1; docker volume rm cmp-neo4j-data >/dev/null 2>&1' EXIT
trap 'exit 130' INT TERM
docker run -d --name cmp-neo4j -p 127.0.0.1:7687:7687 -v cmp-neo4j-data:/data \
  -e NEO4J_AUTH=neo4j/$pw -e NEO4J_server_memory_heap_max__size=1G \
  -e NEO4J_server_memory_pagecache_size=512M -e NEO4J_dbms_usage__report_enabled=false \
  neo4j:5.26.35-community >/dev/null
i=0; until docker logs cmp-neo4j 2>&1 | grep Started >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 180 ] || { echo "Neo4j did not start in 3 minutes"; exit 1; }; sleep 1
done
{ echo "graphiti-core: $("$venv/bin/python" -I -c 'import importlib.metadata as m;print(m.version("graphiti-core"))')"
  docker exec cmp-neo4j neo4j --version; ollama --version | tail -1; ollama list | grep nomic
  echo "chat model: ${LLM_MODEL:-qwen2.5:7b} at ${LLM_URL:-ollama}"; } > "$tmp/env.txt"
NEO4J_PASSWORD=$pw "$venv/bin/python" -I -u compare/graphiti/run.py 2>&1 | tee "$tmp/timing.txt"
mv "$tmp"/* "$out"/ && rmdir "$tmp"
