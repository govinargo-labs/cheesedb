#!/bin/sh
# Graphiti demo for a video. Usage (from bench/): compare/graphiti/demo.sh
# Run from bench/. Starts a fresh Neo4j (127.0.0.1 only), runs the story,
# then reads Neo4j's files for B's text. Removes the container at the end.
set -eu
# The venv lives next to this script; the data goes to a new temporary
# folder. No arguments, so no personal folder names appear on screen.
venv=compare/graphiti/.venv
if [ ! -x "$venv/bin/python" ]; then
  echo "First run once: uv venv -p 3.12 $venv && VIRTUAL_ENV=$venv uv pip install graphiti-core==0.32.1"
  exit 1
fi
scratch=$(mktemp -d)
export DEMO_STATE="$scratch/live-count"   # step 4 tells step 5 what is still live
pw=$(python3 -c "import secrets;print(secrets.token_hex(12))")
docker rm -f demo-neo4j >/dev/null 2>&1 || true
docker volume rm demo-neo4j-data >/dev/null 2>&1 || true
# Remove Neo4j however the demo ends, Ctrl+C included.
trap 'docker rm -f demo-neo4j >/dev/null 2>&1; docker volume rm demo-neo4j-data >/dev/null 2>&1; rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
echo "Starting Neo4j..."
docker run -d --name demo-neo4j -p 127.0.0.1:7687:7687 -v demo-neo4j-data:/data \
  -e NEO4J_AUTH=neo4j/$pw -e NEO4J_server_memory_heap_max__size=1G \
  -e NEO4J_server_memory_pagecache_size=512M -e NEO4J_dbms_usage__report_enabled=false \
  neo4j:5.26.35-community >/dev/null
i=0; until docker logs demo-neo4j 2>&1 | grep Started >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 180 ] || { echo "Neo4j did not start in 3 minutes"; exit 1; }; sleep 1
done
[ -t 1 ] && clear 2>/dev/null || true  # not when saved by run.sh
NEO4J_PASSWORD=$pw "$venv/bin/python" -I -u compare/graphiti/demo.py
# A clean stop writes everything to the files; then read a copy of them.
docker stop -t 60 demo-neo4j >/dev/null
rm -rf "$scratch/neo4j-data"; docker cp -q demo-neo4j:/data "$scratch/neo4j-data"
"$venv/bin/python" -I -u compare/graphiti/demo.py disk "$scratch/neo4j-data"
echo
