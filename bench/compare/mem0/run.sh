#!/bin/sh
# Issue #51 test on mem0. Usage (from bench/): compare/mem0/run.sh
# Part 1 is the demo itself (demo.sh: the same steps as the video), run
# without pauses. Part 2 times deleting a source with 10,000 memories in a
# fresh Qdrant container (127.0.0.1 only), removed however the run ends. The
# chat model comes from LLM_URL, LLM_MODEL and LLM_API_KEY, as in the demo.
set -eu
set -o pipefail  # a failing step must stop the run, even when piped into tee
venv=compare/mem0/.venv
out=compare/mem0/results
# Write into results.partial/ and move the files into results/ only after the
# whole run succeeded, so a failed run never empties the published output.
tmp=$out.partial; rm -rf "$tmp"; mkdir -p "$tmp" "$out"
PAUSE=0 compare/mem0/demo.sh | tee "$tmp/story.txt"

scratch=$(mktemp -d)   # a new folder, so nothing of yours is touched
docker rm -f cmp-qdrant >/dev/null 2>&1 || true
docker volume rm cmp-qdrant-data >/dev/null 2>&1 || true
trap 'docker rm -f cmp-qdrant >/dev/null 2>&1; docker volume rm cmp-qdrant-data >/dev/null 2>&1; rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
docker run -d --name cmp-qdrant -p 127.0.0.1:6333:6333 -v cmp-qdrant-data:/qdrant/storage \
  -e QDRANT__TELEMETRY_DISABLED=true qdrant/qdrant:v1.20.3 >/dev/null
i=0; until curl -sf 127.0.0.1:6333/readyz >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 180 ] || { echo "Qdrant did not start in 3 minutes"; exit 1; }; sleep 1
done
{ echo "mem0ai: $("$venv/bin/python" -I -c 'import importlib.metadata as m;print(m.version("mem0ai"))')"
  curl -s 127.0.0.1:6333 | python3 -c "import json,sys;print('qdrant:',json.load(sys.stdin)['version'])"
  ollama --version | tail -1; ollama list | grep nomic
  echo "chat model: ${LLM_MODEL:-qwen2.5:7b} at ${LLM_URL:-ollama}"; } > "$tmp/env.txt"
MEM0_DIR="$scratch" PYTHONUNBUFFERED=1 "$venv/bin/python" -I compare/mem0/run.py 2>&1 | tee "$tmp/timing.txt"
mv "$tmp"/* "$out"/ && rmdir "$tmp"
