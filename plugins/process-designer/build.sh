#!/bin/bash
# Build the process-designer WASM plugin
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

if ! command -v tinygo &> /dev/null; then
    echo "Building with Docker..."
    TMP_DIR="$(mktemp -d)"
    trap 'rm -rf "$TMP_DIR"' EXIT
    chmod 777 "$TMP_DIR"
    docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e TMPDIR=/tmp -v "$TMP_DIR:/tmp" -v "$(pwd):/src" -w /src tinygo/tinygo:0.32.0 \
        tinygo build -o process-designer.wasm -target wasi -no-debug -scheduler=none main.go
else
    echo "Building with TinyGo..."
    tinygo build -o process-designer.wasm -target wasi -no-debug -scheduler=none main.go
fi

echo "Built: process-designer.wasm ($(wc -c < process-designer.wasm | tr -d ' ') bytes)"
