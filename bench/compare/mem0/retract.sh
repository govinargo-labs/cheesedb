#!/bin/sh
# Retraction case on mem0. Usage (from bench/): compare/mem0/retract.sh
# Starts a fresh Qdrant (127.0.0.1 only), runs retract.py RUNS times (default
# 3), saves the output to results/retract.txt, and removes the container at
# the end. Same LLM_* settings as demo.sh.
set -eu
set -o pipefail
venv=compare/mem0/.venv
[ -x "$venv/bin/python" ] || { echo "First run once: uv venv -p 3.12 $venv && VIRTUAL_ENV=$venv uv pip install mem0ai==2.2.1"; exit 1; }
scratch=$(mktemp -d)
mkdir -p "$scratch/mem0dir"
docker rm -f demo-qdrant >/dev/null 2>&1 || true
docker volume rm demo-qdrant-data >/dev/null 2>&1 || true
trap 'docker rm -f demo-qdrant >/dev/null 2>&1; docker volume rm demo-qdrant-data >/dev/null 2>&1; rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
echo "Starting Qdrant..."
docker run -d --name demo-qdrant -p 127.0.0.1:6333:6333 -v demo-qdrant-data:/qdrant/storage \
  -e QDRANT__TELEMETRY_DISABLED=true qdrant/qdrant:v1.20.3 >/dev/null
i=0; until curl -sf 127.0.0.1:6333/readyz >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 180 ] || { echo "Qdrant did not start in 3 minutes"; exit 1; }; sleep 1
done
# The LLM decides what is stored, so one run proves little: RUNS runs
# (default 3), all saved in one file.
runs=${RUNS:-3}
for r in $(seq "$runs"); do
  echo "=== run $r of $runs"
  MEM0_DIR="$scratch/mem0dir" "$venv/bin/python" -I -u compare/mem0/retract.py
  echo
done | tee "$scratch/retract.txt"
mv "$scratch/retract.txt" compare/mem0/results/retract.txt
