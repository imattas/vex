#!/usr/bin/env bash
set -u
if [[ $# -lt 1 ]]; then
  echo "usage: expect-panic.sh <program> [--expect <diagnostic>] [arguments...]" >&2
  exit 2
fi
program="$1"
shift
expected=""
if [[ $# -gt 0 && "$1" == "--expect" ]]; then
  if [[ $# -lt 2 ]]; then
    echo "expect-panic.sh: --expect requires a diagnostic" >&2
    exit 2
  fi
  shift
  expected="$1"
  shift
fi
set +e
output="$("$program" "$@" 2>&1)"
status=$?
set -e
if [[ "$status" != 101 ]]; then
  printf 'expected panic exit status 101, got %s\n' "$status" >&2
  exit 1
fi
if [[ "$output" != *"vex: "* ]]; then
  printf 'expected a Vex panic diagnostic, got %q\n' "$output" >&2
  exit 1
fi
if [[ -n "$expected" && "$output" != "$expected" ]]; then
  printf 'expected panic diagnostic %q, got %q\n' "$expected" "$output" >&2
  exit 1
fi
echo "observed expected Vex panic (status 101)"
