#!/bin/sh
# mem0 demo for a video. Usage (from bench/): compare/mem0/demo.sh
# Run from bench/. Starts a fresh Qdrant (127.0.0.1 only), runs the story,
# then reads Qdrant's and mem0's files for B's text. Removes Qdrant at the end.
set -eu
# The venv lives next to this script; the data goes to a new temporary
# folder. No arguments, so no personal folder names appear on screen.
venv=compare/mem0/.venv
if [ ! -x "$venv/bin/python" ]; then
  echo "First run once: uv venv -p 3.12 $venv && VIRTUAL_ENV=$venv uv pip install mem0ai==2.2.1"
  exit 1
fi
scratch=$(mktemp -d)
export DEMO_STATE="$scratch/live-count"   # step 4 tells step 5 what is still live
mkdir -p "$scratch/mem0dir"
docker rm -f demo-qdrant >/dev/null 2>&1 || true
docker volume rm demo-qdrant-data >/dev/null 2>&1 || true
# Remove Qdrant however the demo ends, Ctrl+C included.
trap 'docker rm -f demo-qdrant >/dev/null 2>&1; docker volume rm demo-qdrant-data >/dev/null 2>&1; rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
echo "Starting Qdrant..."
docker run -d --name demo-qdrant -p 127.0.0.1:6333:6333 -v demo-qdrant-data:/qdrant/storage \
  -e QDRANT__TELEMETRY_DISABLED=true qdrant/qdrant:v1.20.3 >/dev/null
i=0; until curl -sf 127.0.0.1:6333/readyz >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 180 ] || { echo "Qdrant did not start in 3 minutes"; exit 1; }; sleep 1
done
[ -t 1 ] && clear 2>/dev/null || true  # not when saved by run.sh
export MEM0_DIR="$scratch/mem0dir"
"$venv/bin/python" -I -u compare/mem0/demo.py
# Stop Qdrant so everything is written to its files; then read a copy of them.
docker stop -t 60 demo-qdrant >/dev/null
docker cp -q demo-qdrant:/qdrant/storage "$scratch/qdrant-storage"
"$venv/bin/python" -I -u compare/mem0/demo.py disk "$scratch/qdrant-storage" "$MEM0_DIR"
echo
