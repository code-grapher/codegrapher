#!/usr/bin/env bash
# Usage: run-one.sh <codegrapher> <clone of the repository> <commit> <new version of sneat-go-core> <work folder>
# Compares the upgrade report with a build and a linter for one upgrade.
# The clone must be complete: a partial one silently lacks files.
set -uo pipefail
bin=$(realpath "$1"); clone=$(realpath "$2"); commit=$3; new=$4; mkdir -p "$5"; out=$(realpath "$5")
library=github.com/sneat-co/sneat-go-core; export GOWORK=off GOFLAGS=-mod=mod
code=$(mktemp -d); trap 'rm -rf "$code"' EXIT
git -C "$clone" archive "$commit" backend | tar x -C "$code" || exit 1
git -C "$code" init -q; cd "$code/backend" || exit 1
go mod download; go mod download "$library@$new"
go vet ./... >"$out/vet-before.txt" 2>&1; echo "vet before: $?"
"$bin" init . >/dev/null
"$bin" upgrade-report "$library@$new" --limit 0 | tee "$out/report.txt"
go get "$library@$new" >"$out/get.txt" 2>&1; echo "get: $?"
go vet ./... >"$out/vet-after.txt" 2>&1; echo "vet after: $?"
golangci-lint run --default=none --enable=staticcheck --no-config ./... >"$out/staticcheck.txt" 2>&1; echo "staticcheck: $?"
