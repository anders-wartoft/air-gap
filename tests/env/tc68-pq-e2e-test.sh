#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TC67_FULL_PQ=1 exec bash "$HERE/tc67-pq-kafka-test.sh" "$@"
