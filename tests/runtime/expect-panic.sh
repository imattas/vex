#!/usr/bin/env bash
set -u
if [[ $# -lt 1 ]]; then
  echo "usage: expect-panic.sh <program> [arguments...]" >&2
  exit 2
fi
set +e
output="$("$@" 2>&1)"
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
echo "observed expected Vex panic (status 101)"
