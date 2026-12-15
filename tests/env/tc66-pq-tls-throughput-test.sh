#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TC52_ACK_COMPARISON=1 TC52_PACING_COMPARISON=0 TC52_PQ_TLS_COMPARISON=1 \
    bash "$HERE/tc52-kafka-transport-stress-test.sh"
