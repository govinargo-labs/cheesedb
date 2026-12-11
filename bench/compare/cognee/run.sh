#!/bin/sh
# Issue #51 test on Cognee. Usage (from bench/): compare/cognee/run.sh <venv>
# Cognee's stores are embedded files in a new temporary folder, removed at
# the end; HOME points inside it so nothing is written to the real home
# folder. The chat model comes from LLM_URL, LLM_MODEL and LLM_API_KEY.
set -eu
set -o pipefail  # a failing step must stop the run, even when piped into tee
venv=$1
out=compare/cognee/results
# Write into results.partial/ and move the files into results/ only after the
# whole run succeeded, so a failed run never empties the published output.
tmp=$out.partial; rm -rf "$tmp"; mkdir -p "$tmp" "$out"
scratch=$(mktemp -d)   # a new folder, so nothing of yours is touched
trap 'rm -rf "$scratch"' EXIT
trap 'exit 130' INT TERM
# Cognee logs in colour, with a time stamp on every line. Keep only the
# words: colour codes and time stamps removed, the scratch folder shown as
# <scratch> (macOS also names it through /private).
esc=$(printf '\033')
clean() {
  sed -E -e "s/${esc}\[[0-9;]*m//g" -e 's/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+ //' \
    -e 's/[0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9-]+\.log/<time>.log/g' -e "s/os_info='[^']*'/os_info=<os>/" -e "s|/private$scratch|<scratch>|g" -e "s|$scratch|<scratch>|g"
}
mkdir -p "$scratch/home" "$scratch/root"
{ echo "cognee: $("$venv/bin/python" -I -c 'import importlib.metadata as m;print(m.version("cognee"))')"
  ollama --version | tail -1; ollama list | grep nomic
  echo "chat model: ${LLM_MODEL:-qwen2.5:7b} at ${LLM_URL:-ollama}"; } > "$tmp/env.txt"
export HOME="$scratch/home" COGNEE_ROOT="$scratch/root" TIKTOKEN_CACHE_DIR="$scratch/tiktoken"
# The tokenizer is fetched once into HF_CACHE (fetching it during cognify can
# hang for minutes), then read offline.
export HF_HOME="${HF_CACHE:?set HF_CACHE to a folder holding the nomic-ai/nomic-embed-text-v1.5 tokenizer}" HF_HUB_OFFLINE=1
"$venv/bin/python" -I compare/cognee/run.py --story-only 2>&1 | clean | tee "$tmp/story.txt"
for d in data system; do
  echo "== raw bytes after the delete: Cognee's $d folder" | tee -a "$tmp/story.txt"
  # Only B said "peanut-free"; the conclusion is still alive, so its words
  # are always in the files and prove nothing.
  python3 -I -B compare/rawgrep.py "$COGNEE_ROOT/$d" "peanut-free" | tee -a "$tmp/story.txt"
done
"$venv/bin/python" -I compare/cognee/run.py --timing-only 2>&1 | clean | tee "$tmp/timing.txt"
echo "== files Cognee wrote outside its root (in HOME), first 10:" | tee -a "$tmp/story.txt"
find "$scratch/home" -type f | sed -n -e "s|$scratch|<scratch>|" -e 1,10p | tee -a "$tmp/story.txt"
mv "$tmp"/* "$out"/ && rmdir "$tmp"
