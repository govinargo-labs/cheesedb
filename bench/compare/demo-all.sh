#!/bin/sh
# All three demos, one after the other: Graphiti, mem0, then cheesedb.
# Usage (from bench/): compare/demo-all.sh
set -eu
for tool in graphiti mem0 cheesedb; do
  # A demo stops early when the LLM stored nothing to test; go on with the
  # next tool rather than end here.
  rc=0; "compare/$tool/demo.sh" || rc=$?
  [ "$rc" = 130 ] && exit 130   # Ctrl+C stops all of them
  [ "$rc" = 0 ] || echo "($tool stopped early: run compare/$tool/demo.sh again)"
  if [ "$tool" != cheesedb ] && [ -t 0 ] && [ "${PAUSE:-1}" != 0 ]; then
    printf '\n(press Enter for the next tool)'
    read -r _
  fi
done
