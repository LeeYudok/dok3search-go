#!/usr/bin/env sh
# Runs the shared dok3search-design conformance suite against this Go server.
# Usage: scripts/run-conformance.sh [design-dir] [extra run.py args...]
# The design checkout defaults to ../dok3search-design; CI pins DOK3_CONFORMANCE_REF
# in .github/workflows/ci.yml to the suite commit this repository must pass.
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
DESIGN=${1:-"$ROOT/../dok3search-design"}
[ $# -gt 0 ] && shift
if [ ! -f "$DESIGN/conformance/run.py" ]; then
  echo "error: $DESIGN/conformance/run.py not found (clone LeeYudok/dok3search-design next to this repo)" >&2
  exit 2
fi
(cd "$ROOT" && CGO_ENABLED=0 go build -o bin/dok3search ./cmd/dok3search)
exec python3 "$DESIGN/conformance/run.py" --impl go \
  --impl-version "$(git -C "$ROOT" rev-parse --short HEAD)" \
  --server "$ROOT/bin/dok3search" \
  --report "$ROOT/bin/conformance/go.json" "$@"
