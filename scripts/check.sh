#!/usr/bin/env bash
# Runs every check, cheapest first. Steps in one stage run together.
# Prints only failures. Usage: check.sh [--fast]
set -uo pipefail
cd "$(dirname "$0")/.."
export NO_COLOR=1
fast=${1:-}
logs=$(mktemp -d)
trap 'rm -rf "$logs"' EXIT
mkdir -p web/dist && touch web/dist/.gitkeep

names=() pids=()
step() { # step <name> <command...>
  local name=$1
  shift
  "$@" >"$logs/$name" 2>&1 &
  names+=("$name") pids+=($!)
}
finish() { # wait for the stage; stop everything if a step failed
  local failed=0 i
  for i in "${!pids[@]}"; do
    if ! wait "${pids[$i]}"; then
      failed=1
      echo "✗ ${names[$i]}"
      grep -vE '^(ok|\?) ' "$logs/${names[$i]}" | tail -60
    fi
  done
  names=() pids=()
  [ "$failed" = 0 ] || exit 1
}
go_format() { local bad; bad=$(gofmt -l cmd internal web/*.go) && [ -z "$bad" ] || { echo "$bad"; return 1; }; }
web() { npm --prefix web run --silent "$@"; }

if [ "$fast" = --fast ]; then
  gofmt -w cmd internal web/*.go
  step biome web fix
  finish
  step go-vet go vet ./...
  step types web types
  step go-test go test ./... # Go skips packages that did not change
  step web-test web test -- --changed
  finish
  echo "✓ check:fast"
  exit
fi

step go-format go_format
step biome web lint
finish
step go-vet go vet ./...
step staticcheck go tool staticcheck ./...
step go-mod go mod tidy -diff
step types web types
finish
step go-test go test -race -shuffle=1 ./...
step web-test web test
finish
step web-build web build
finish
step go-build env CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/...
finish
step e2e web e2e
finish
echo "✓ check"
