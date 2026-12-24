#!/bin/bash
# Build the calendar WASM plugin
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

if ! command -v tinygo &> /dev/null; then
    echo "🐳 Building with Docker..."
    TMP_DIR="$(mktemp -d)"
    trap 'rm -rf "$TMP_DIR"' EXIT
    chmod 777 "$TMP_DIR"
    docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e TMPDIR=/tmp -e GO111MODULE=off -v "$TMP_DIR:/tmp" -v "$(pwd):/src" -w /src tinygo/tinygo:0.32.0 \
        tinygo build -o calendar.wasm -target wasi -no-debug -scheduler=none .
else
    echo "🔨 Building with TinyGo..."
    GO111MODULE=off tinygo build -o calendar.wasm -target wasi -no-debug -scheduler=none .
fi

echo "✅ Built: calendar.wasm ($(wc -c < calendar.wasm | tr -d ' ') bytes)"
