#!/bin/sh
# Reproducible Rust (Tantivy) vs Pure-Go (zero-dependency) benchmark comparison.
# Usage: RUST_REPO=../dok3search-rs sh bench/compare.sh
set -eu

GO_REPO=$(cd "$(dirname "$0")/.." && pwd)
RUST_REPO=${RUST_REPO:-"$GO_REPO/../dok3search-rs"}
TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/dok3-rust-vs-go.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT HUP INT TERM

if [ ! -f "$RUST_REPO/backend/rust/Cargo.toml" ]; then
  echo "error: RUST_REPO not found at $RUST_REPO (set RUST_REPO=/path/to/dok3search-rs)" >&2
  exit 1
fi

echo "=== Environment ==="
uname -srm
go version
rustc --version
cargo --version

# Prepare combined real corpus (read-only copy into temp dir; never mutates RUST_REPO).
CORPUS_DIR="$TMP_ROOT/corpus"
mkdir -p "$CORPUS_DIR/samples" "$CORPUS_DIR/manual"
cp -R "$RUST_REPO/frontend/src/samples/." "$CORPUS_DIR/samples/"
cp -R "$RUST_REPO/docs/manual/." "$CORPUS_DIR/manual/"

# 1. Build timings & binary sizes
echo ""
echo "=== [1] Build Time & Binary Size ==="
GO_BIN="$TMP_ROOT/dok3search-go"
BENCH_BIN="$TMP_ROOT/dok3bench"
RUST_TARGET="${RUST_TARGET:-/tmp/dok3-bench-rust-target}"

GO_COLD_START=$(python3 -c 'import time; print(time.perf_counter())')
(cd "$GO_REPO" && CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go build -a -o "$GO_BIN" ./cmd/dok3search)
GO_COLD_SEC=$(python3 -c "import time; print(f'{time.perf_counter()-float($GO_COLD_START):.2f}')")

GO_INC_START=$(python3 -c 'import time; print(time.perf_counter())')
(cd "$GO_REPO" && CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go build -o "$GO_BIN" ./cmd/dok3search)
GO_INC_SEC=$(python3 -c "import time; print(f'{time.perf_counter()-float($GO_INC_START):.2f}')")

(cd "$GO_REPO" && CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go build -o "$BENCH_BIN" ./cmd/dok3bench)

RUST_BUILD_START=$(python3 -c 'import time; print(time.perf_counter())')
CARGO_TARGET_DIR="$RUST_TARGET" cargo build --release --manifest-path "$RUST_REPO/backend/rust/Cargo.toml" -p dok3-server --quiet
RUST_BUILD_SEC=$(python3 -c "import time; print(f'{time.perf_counter()-float($RUST_BUILD_START):.2f}')")
RUST_BIN="$RUST_TARGET/release/dok3search"

GO_SIZE_MB=$(python3 -c "import os; print(f'{os.path.getsize(\"$GO_BIN\")/(1024*1024):.2f}')")
RUST_SIZE_MB=$(python3 -c "import os; print(f'{os.path.getsize(\"$RUST_BIN\")/(1024*1024):.2f}')")

echo "Go cold rebuild (-a): ${GO_COLD_SEC}s | Go incremental: ${GO_INC_SEC}s | Go binary: ${GO_SIZE_MB} MB"
echo "Rust release build:   ${RUST_BUILD_SEC}s | Rust binary: ${RUST_SIZE_MB} MB"

# 2. Synthetic parity benchmark (Pure-Go)
echo ""
echo "=== [2] Synthetic Parity Suite (Pure-Go) ==="
"$BENCH_BIN" -mode synthetic -suite all -threads 4 -iterations 500 -warmup 50

# Helper to benchmark one HTTP server (name, bin, port, data_dir)
bench_server() {
  NAME=$1
  BIN=$2
  PORT=$3
  DATA_DIR=$4
  mkdir -p "$DATA_DIR"

  echo ""
  echo "=== [3] Real Corpus Benchmark: $NAME ==="
  START_T=$(python3 -c 'import time; print(time.perf_counter())')
  DOK3_BIND=127.0.0.1 \
  DOK3_PORT="$PORT" \
  DOK3_SOURCE_DIR="$CORPUS_DIR" \
  DOK3_DATA_DIR="$DATA_DIR" \
  DOK3_FAST_STARTUP=false \
  DOK3_ENABLE_ADMIN=false \
  "$BIN" >"$TMP_ROOT/$NAME.log" 2>&1 &
  PID=$!

  READY=0
  for _ in $(seq 1 600); do
    if curl -fsS "http://127.0.0.1:$PORT/health/ready" >"$TMP_ROOT/$NAME.health.json" 2>/dev/null; then
      DOCS=$(python3 -c "import json; print(json.load(open('$TMP_ROOT/$NAME.health.json')).get('document_count', 0))" 2>/dev/null || echo 0)
      if [ "$DOCS" -gt 0 ]; then
        READY=1
        break
      fi
    fi
    sleep 0.1
  done
  COLD_SEC=$(python3 -c "import time; print(f'{time.perf_counter()-float($START_T):.2f}')")
  if [ "$READY" -ne 1 ]; then
    echo "error: $NAME failed to become ready" >&2
    cat "$TMP_ROOT/$NAME.log" >&2
    kill "$PID" 2>/dev/null || true
    exit 1
  fi

  RSS_KB=$(ps -o rss= -p "$PID" | tr -d ' ')
  RSS_MB=$(python3 -c "print(f'{int($RSS_KB)/1024:.2f}')")
  DISK_KB=$(du -sk "$DATA_DIR" | awk '{print $1}')
  DISK_MB=$(python3 -c "print(f'{int($DISK_KB)/1024:.2f}')")
  DOCS_PER_SEC=$(python3 -c "print(f'{int($DOCS)/max(float($COLD_SEC), 0.001):.1f}')")
  echo "$NAME cold index: docs=$DOCS time=${COLD_SEC}s (${DOCS_PER_SEC} docs/s) disk=${DISK_MB}MB rss=${RSS_MB}MB"

  for CONC in 1 4 16; do
    echo "--- $NAME HTTP search (concurrency=$CONC) ---"
    "$BENCH_BIN" -mode http-load -base-url "http://127.0.0.1:$PORT" -threads "$CONC" -iterations 200 -warmup 30
  done

  kill "$PID" 2>/dev/null || true
  wait "$PID" 2>/dev/null || true

  # Warm restart measurement (reopening existing DATA_DIR)
  WARM_START=$(python3 -c 'import time; print(time.perf_counter())')
  DOK3_BIND=127.0.0.1 \
  DOK3_PORT="$PORT" \
  DOK3_SOURCE_DIR="$CORPUS_DIR" \
  DOK3_DATA_DIR="$DATA_DIR" \
  DOK3_FAST_STARTUP=true \
  DOK3_ENABLE_ADMIN=false \
  "$BIN" >"$TMP_ROOT/$NAME.warm.log" 2>&1 &
  WPID=$!
  for _ in $(seq 1 300); do
    if curl -fsS "http://127.0.0.1:$PORT/health/ready" >/dev/null 2>&1; then
      break
    fi
    sleep 0.05
  done
  WARM_SEC=$(python3 -c "import time; print(f'{time.perf_counter()-float($WARM_START):.2f}')")
  kill "$WPID" 2>/dev/null || true
  wait "$WPID" 2>/dev/null || true
  echo "$NAME warm restart (fast_startup=true): ${WARM_SEC}s"
}

bench_server "go" "$GO_BIN" 18181 "$TMP_ROOT/data-go"
bench_server "rust" "$RUST_BIN" 18182 "$TMP_ROOT/data-rust"
