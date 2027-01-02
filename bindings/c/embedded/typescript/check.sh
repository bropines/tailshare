#!/bin/sh
# Linux, Node-API 8 or later. Run inside a fresh, private build directory.
set -eu
cd "$(dirname "$0")"
work=$1
: "${NODEINCLUDE:?Set NODEINCLUDE to the folder containing node_api.h}"
cc -std=c11 -Wall -Wextra -Werror -fPIC -shared -I"$NODEINCLUDE" native.c \
   -L"$work" -ltailshare_engine -o "$work/native.node"
"${TSC:-tsc}" --strict --target es2020 --module commonjs --outDir "$work" engine.ts
node check.cjs "$work"
