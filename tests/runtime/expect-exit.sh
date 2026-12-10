#!/usr/bin/env bash
set -u
if [[ $# -lt 2 ]]; then
  echo "usage: expect-exit.sh <expected-status> <program> [arguments...]" >&2
  exit 2
fi
expected=$1
shift
set +e
"$@"
actual=$?
set -e
if [[ "$actual" != "$expected" ]]; then
  echo "expected exit status $expected, got $actual" >&2
  exit 1
fi
echo "observed expected exit status $actual"
