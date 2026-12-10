#!/usr/bin/env bash
set -euo pipefail

toolchain_file="${1:-toolchain.json}"
llvm_version="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["llvm"]["version"])' "$toolchain_file")"

for tool in clang llvm-config ld.lld opt; do
  command -v "$tool" >/dev/null || { echo "missing $tool; install LLVM $llvm_version (clang, llvm, lld, opt)" >&2; exit 1; }
done

llvm_actual="$(llvm-config --version)"
[[ "$llvm_actual" == "$llvm_version" ]] || { echo "LLVM $llvm_version required; found $llvm_actual" >&2; exit 1; }
clang_actual="$(clang --version | head -n1)"
[[ "$clang_actual" == *"version $llvm_version"* ]] || { echo "Clang $llvm_version required; found $clang_actual" >&2; exit 1; }
lld_actual="$(ld.lld --version)"
[[ "$lld_actual" == *"LLD $llvm_version"* || "$lld_actual" == *"version $llvm_version"* ]] || { echo "LLD $llvm_version required; found $lld_actual" >&2; exit 1; }
opt_actual="$(opt --version | head -n1)"
[[ "$opt_actual" == *"LLVM version $llvm_version"* ]] || { echo "LLVM opt $llvm_version required; found $opt_actual" >&2; exit 1; }

echo "LLVM toolchain ready: clang/llvm-config/ld.lld/opt $llvm_version"
