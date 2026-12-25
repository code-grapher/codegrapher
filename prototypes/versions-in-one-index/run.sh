#!/usr/bin/env bash
# Usage: run.sh <codegrapher v0.27.0> <work folder>
# Indexes 13 revisions of a public repository, one after the other, and measures
# how many rows and bytes it takes to store them together. Takes about two minutes.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); bin=$(realpath "$1"); mkdir -p "$2"; work=$(realpath "$2")
[ -d "$work/repo" ] || git clone -q https://github.com/sneat-co/contactus "$work/repo"
cd "$work/repo"; rm -rf .codegraph; i=0
while read -r revision; do
  git checkout -q "$revision"
  if [ "$i" = 0 ]; then "$bin" init . ; else "$bin" sync . ; fi >/dev/null 2>&1
  python3 -I "$here/dump.py" "$work/repo" "$work/d$i.pkl"; i=$((i+1))
done < "$here/revisions.txt"
python3 -I "$here/measure.py" "$work"
