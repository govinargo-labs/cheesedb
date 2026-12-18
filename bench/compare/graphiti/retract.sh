#!/bin/sh
# Retraction case on Graphiti. Usage (from bench/): compare/graphiti/retract.sh
# Starts a fresh Neo4j (127.0.0.1 only), runs retract.py RUNS times (default
# 3), saves the output to results/retract.txt, and removes the container at
# the end. Same LLM_* settings as demo.sh.
set -eu
set -o pipefail
venv=compare/graphiti/.venv
[ -x "$venv/bin/python" ] || { echo "First run once: uv venv -p 3.12 $venv && VIRTUAL_ENV=$venv uv pip install graphiti-core==0.32.1"; exit 1; }
scratch=$(mktemp -d)
pw=$(python3 -c "import secrets;print(secrets.token_hex(12))")
docker rm -f demo-neo4j >/dev/null 2>&1 || true
docker volume rm demo-neo4j-data >/dev/null 2>&1 || true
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
# The LLM decides what is stored, so one run proves little: RUNS runs
# (default 3), all saved in one file.
runs=${RUNS:-3}
for r in $(seq "$runs"); do
  echo "=== run $r of $runs"
  NEO4J_PASSWORD=$pw "$venv/bin/python" -I -u compare/graphiti/retract.py
  echo
done | tee "$scratch/retract.txt"
mv "$scratch/retract.txt" compare/graphiti/results/retract.txt
