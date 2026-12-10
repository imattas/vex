#!/usr/bin/env bash
set -euo pipefail

go_version="1.27.4"
go_sha256="7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840"
tools_dir="${VEX_TOOLS_DIR:-$PWD/.vex-tools}"
# Go's source tree contains symlinks which DrvFS may not preserve when tar runs
# from a /mnt/<drive> checkout. Keep the default cache on the Linux filesystem
# in that case; callers can still choose a location with VEX_TOOLS_DIR.
filesystem_type="$(stat -f -c %T "$PWD")"
if [[ -z "${VEX_TOOLS_DIR:-}" ]] && [[ "$filesystem_type" == "9p" || "$filesystem_type" == "v9fs" ]]; then
  tools_dir="${HOME}/.cache/vex-tools"
fi
archive_dir="$tools_dir/downloads"
install_dir="$tools_dir/go-$go_version"
go_bin="$install_dir/go/bin/go"
mkdir -p "$archive_dir" "$install_dir"

if [[ ! -x "$go_bin" ]] || ! "$go_bin" version >/dev/null 2>&1 || [[ ! -d "$install_dir/go/src/context" ]]; then
  archive="$archive_dir/go$go_version.linux-amd64.tar.gz"
  if [[ ! -f "$archive" ]]; then
    curl --fail --location --silent --show-error "https://go.dev/dl/go$go_version.linux-amd64.tar.gz" --output "$archive"
  fi
  printf '%s  %s\n' "$go_sha256" "$archive" | sha256sum --check --status
  tar -xzf "$archive" -C "$install_dir"
fi

"$go_bin" version | grep -F "go$go_version" >/dev/null
bash scripts/check-linux-llvm.sh
echo "Vex Linux toolchain ready: Go $go_version"
echo "Use: $go_bin test ./..."
