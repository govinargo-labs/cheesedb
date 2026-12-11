#!/bin/sh
# Issue #51 test on LangMem. Usage (from bench/): compare/langmem/run.sh <venv>
# Everything stays in RAM (LangGraph's InMemoryStore). The chat model comes
# from LLM_URL, LLM_MODEL and LLM_API_KEY.
set -eu
set -o pipefail  # a failing step must stop the run, even when piped into tee
venv=$1
out=compare/langmem/results
# Write into results.partial/ and move the files into results/ only after the
# whole run succeeded, so a failed run never empties the published output.
tmp=$out.partial; rm -rf "$tmp"; mkdir -p "$tmp" "$out"
# langsmith comes with LangChain; never send the story to a tracing service.
unset LANGSMITH_TRACING LANGCHAIN_TRACING_V2 LANGSMITH_API_KEY LANGCHAIN_API_KEY
{ for p in langmem langgraph; do echo "$p: $("$venv/bin/python" -I -c "import importlib.metadata as m;print(m.version('$p'))")"; done
  ollama --version | tail -1; ollama list | grep nomic
  echo "chat model: ${LLM_MODEL:-qwen2.5:7b} at ${LLM_URL:-ollama}"; } > "$tmp/env.txt"
"$venv/bin/python" -I compare/langmem/run.py 2>&1 | tee "$tmp/run.txt"
mv "$tmp"/* "$out"/ && rmdir "$tmp"
